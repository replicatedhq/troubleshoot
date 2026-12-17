package redact

import (
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/gobwas/glob"
	"github.com/pkg/errors"
	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
)

const (
	MASK_TEXT = "***HIDDEN***"
)

var (
	allRedactions = newReport()

	// A regex cache to avoid recompiling the same regexes over and over
	regexCache     = map[string]*regexp.Regexp{}
	regexCacheLock sync.Mutex
	maskTextBytes  = []byte(MASK_TEXT)
)

// kurlInstallerRedactors are built-in redactors scoped to the kurl installer
// custom resource. They previously applied only to the YAML copy of custom
// resources; now they target the JSON file (and the YAML symlink that points to it).
// The installer CRD can be either cluster-scoped (installers.cluster.kurl.sh.json)
// or namespaced (installers.cluster.kurl.sh/<namespace>.json), so both patterns are
// included.
var kurlInstallerRedactors = []*troubleshootv1beta2.Redact{
	{
		Name: "Redact kurl installer fields",
		FileSelector: troubleshootv1beta2.FileSelector{
			Files: []string{
				fmt.Sprintf("%s/%s/%s.json", constants.CLUSTER_RESOURCES_DIR, constants.CLUSTER_RESOURCES_CUSTOM_RESOURCES, "installers.cluster.kurl.sh"),
				fmt.Sprintf("%s/%s/%s/*.json", constants.CLUSTER_RESOURCES_DIR, constants.CLUSTER_RESOURCES_CUSTOM_RESOURCES, "installers.cluster.kurl.sh"),
			},
		},
		Removals: troubleshootv1beta2.Removals{
			Regex: []troubleshootv1beta2.Regex{
				{Redactor: `(?i)("bootstrapToken"\s*:\s*")(?P<mask>[^"]*)(")`},
				{Redactor: `(?i)("certKey"\s*:\s*")(?P<mask>[^"]*)(")`},
				{Redactor: `(?i)("kubeadmToken"\s*:\s*")(?P<mask>[^"]*)(")`},
				{Redactor: `(?i)("kubectl\.kubernetes\.io/last-applied-configuration"\s*:\s*")(?P<mask>(?:\\.|[^"\\])*)(")`},
			},
		},
	},
}

// A regex cache to avoid recompiling the same regexes over and over
func compileRegex(pattern string) (*regexp.Regexp, error) {
	regexCacheLock.Lock()
	defer regexCacheLock.Unlock()

	if cached, ok := regexCache[pattern]; ok {
		return cached, nil
	}

	compiled, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}

	regexCache[pattern] = compiled
	return compiled, nil
}

type Redactor interface {
	Redact(input io.Reader, path string) io.Reader
}

// Redactions are indexed both by the file affected and by the name of the redactor
type RedactionList struct {
	// SkippedBuiltinRedactors lists bundle paths where only custom rules ran.
	SkippedBuiltinRedactors []string               `json:"skippedBuiltinRedactors,omitempty" yaml:"skippedBuiltinRedactors,omitempty"`
	ByRedactor              map[string][]Redaction `json:"byRedactor" yaml:"byRedactor"`
	ByFile                  map[string][]Redaction `json:"byFile" yaml:"byFile"`
}

// All file workers in a collection share one report, including nested archives.
type report struct {
	mu   sync.Mutex
	list RedactionList
}

func newReport() *report {
	return &report{list: RedactionList{
		ByRedactor: map[string][]Redaction{},
		ByFile:     map[string][]Redaction{},
	}}
}

type Redaction struct {
	RedactorName      string `json:"redactorName" yaml:"redactorName"`
	CharactersRemoved int    `json:"charactersRemoved" yaml:"charactersRemoved"`
	Line              int    `json:"line" yaml:"line"`
	File              string `json:"file" yaml:"file"`
	IsDefaultRedactor bool   `json:"isDefaultRedactor" yaml:"isDefaultRedactor"`
}

type LineRedactor struct {
	regex string
	scan  string
	// Optional ASCII punctuation present in every match of regex. This can
	// rule out a line before lowercasing it or running either expression.
	requiredByte byte
}

func Redact(input io.Reader, path string, additionalRedactors []*troubleshootv1beta2.Redact) (io.Reader, error) {
	return RedactWithAliases(input, path, nil, additionalRedactors)
}

// RedactWithAliases applies each matching rule once, using the original path
// for reporting even when a file selector matches one of its aliases.
func RedactWithAliases(input io.Reader, path string, aliases []string, additionalRedactors []*troubleshootv1beta2.Redact) (io.Reader, error) {
	policy := Policy{Custom: additionalRedactors}
	file, err := policy.ForFile(path, aliases)
	if err != nil {
		return nil, err
	}
	return file.Redact(input), nil
}

// Policy combines the custom redactors and compiled built-in exclusions for a bundle.
type Policy struct {
	Custom     []*troubleshootv1beta2.Redact
	exclusions []glob.Glob
	report     *report
}

// StartReport isolates this collection from other concurrent SDK calls.
func (p *Policy) StartReport() {
	p.report = newReport()
}

// FinishReport returns this collection's report after all workers have
// finished. Preserve the last result for legacy GetRedactionList callers.
func (p Policy) FinishReport() RedactionList {
	if p.report == nil {
		return GetRedactionList()
	}
	// Transfer ownership so reusing this policy cannot write to indexes
	// protected by the legacy report's mutex.
	p.report.mu.Lock()
	result := p.report.list
	p.report.list = newReport().list
	p.report.mu.Unlock()

	allRedactions.mu.Lock()
	allRedactions.list = result.snapshot()
	allRedactions.mu.Unlock()
	result.sortSkipped()
	return result
}

// WithoutExclusions retains custom rules and the report for files that
// always require built-in redaction.
func (p Policy) WithoutExclusions() Policy {
	p.exclusions = nil
	return p
}

// NewPolicy validates all exclusions before collection begins.
func NewPolicy(spec troubleshootv1beta2.RedactorSpec) (Policy, error) {
	p := Policy{Custom: spec.Redactors}
	if spec.BuiltinRedactors != nil {
		for i, pattern := range spec.BuiltinRedactors.ExcludeFiles {
			g, err := glob.Compile(pattern, '/')
			if err != nil {
				return Policy{}, errors.Wrapf(err, "invalid builtinRedactors.excludeFiles[%d] glob %q", i, pattern)
			}
			p.exclusions = append(p.exclusions, g)
		}
	}
	return p, nil
}

// HasCustomFileSelectors indicates whether unknown aliases could hide a custom match.
func (p Policy) HasCustomFileSelectors() bool {
	return slices.ContainsFunc(p.Custom, func(r *troubleshootv1beta2.Redact) bool {
		return r != nil && (r.FileSelector.File != "" || len(r.FileSelector.Files) > 0)
	})
}

func (p Policy) excluded(path string) bool {
	if len(p.exclusions) == 0 || !filepath.IsLocal(path) {
		return false
	}
	// Match the same path as custom selectors. Do not broaden an exclusion
	// by cleaning a path whose components the selector would not recognize.
	name := filepath.ToSlash(path)
	if name != filepath.ToSlash(filepath.Clean(path)) {
		return false
	}
	return slices.ContainsFunc(p.exclusions, func(g glob.Glob) bool { return g.Match(name) })
}

// FileRedactor holds the ordered rules selected for one file.
type FileRedactor struct {
	path   string
	rules  []Redactor
	report *report
}

// ForFile applies custom selectors to any name, but skips built-ins only when
// every name of the shared file is excluded.
func (p Policy) ForFile(path string, aliases []string) (FileRedactor, error) {
	if p.report == nil {
		p.report = allRedactions
	}
	// Unnamed log collectors keep a leading slash in analyzer keys, but
	// their symlinks are bundle-relative. Use the real names for exclusions
	// and reports, and accept either spelling in existing custom selectors.
	selectors := aliases
	const podLogs = constants.CLUSTER_RESOURCES_DIR + "/" + constants.CLUSTER_RESOURCES_PODS_LOGS + "/"
	if len(aliases) > 0 && strings.HasPrefix(filepath.ToSlash(path), podLogs) {
		aliases = slices.Clone(aliases)
		selectors = make([]string, 0, 2*len(aliases))
		for i, alias := range aliases {
			relative := strings.TrimPrefix(alias, "/")
			aliases[i] = relative
			selectors = append(selectors, relative, "/"+relative)
		}
	}
	skip := p.excluded(path)
	for _, alias := range aliases {
		skip = skip && p.excluded(alias)
	}

	var rules []Redactor
	var err error
	if !skip {
		rules, err = getRedactors(path, selectors...)
		if err != nil {
			return FileRedactor{}, err
		}
	}
	custom, err := buildAdditionalRedactors(path, p.Custom, p.report, selectors...)
	if err != nil {
		return FileRedactor{}, errors.Wrap(err, "build custom redactors")
	}
	if skip {
		p.report.mu.Lock()
		skipped := append(p.report.list.SkippedBuiltinRedactors, filepath.ToSlash(path))
		for _, alias := range aliases {
			skipped = append(skipped, filepath.ToSlash(alias))
		}
		p.report.list.SkippedBuiltinRedactors = skipped
		p.report.mu.Unlock()
	}
	return FileRedactor{path: path, rules: append(rules, custom...), report: p.report}, nil
}

// Empty reports whether a file can be left in place without reading it.
func (f FileRedactor) Empty() bool {
	return len(f.rules) == 0
}

func (f FileRedactor) Redact(input io.Reader) io.Reader {
	// Only document-level rules (e.g. YAML) break a run of line rules.
	// Preserve their position relative to all built-in and custom rules.
	var rules []lineRule
	for _, r := range f.rules {
		if lr, ok := r.(lineRuleFactory); ok {
			rules = append(rules, lr.newLineRule())
			continue
		}
		input = r.Redact(f.report.newRedactingReader(input, rules...), f.path)
		rules = nil
	}
	return f.report.newRedactingReader(input, rules...)
}

func GetRedactionList() RedactionList {
	allRedactions.mu.Lock()
	defer allRedactions.mu.Unlock()
	report := allRedactions.list.snapshot()
	report.sortSkipped()
	return report
}

func (report RedactionList) snapshot() RedactionList {
	// Existing matches are immutable. Clone the indexes so later appends
	// cannot change the slice lengths observed while marshaling a report.
	report.ByFile = maps.Clone(report.ByFile)
	report.ByRedactor = maps.Clone(report.ByRedactor)
	report.SkippedBuiltinRedactors = slices.Clone(report.SkippedBuiltinRedactors)
	return report
}

func (report *RedactionList) sortSkipped() {
	slices.Sort(report.SkippedBuiltinRedactors)
	report.SkippedBuiltinRedactors = slices.Compact(report.SkippedBuiltinRedactors)
}

func ResetRedactionList() {
	allRedactions.mu.Lock()
	allRedactions.list = newReport().list
	allRedactions.mu.Unlock()

	// Clear the regex cache as well. We do not want
	// to keep this around in long running processes
	// that continually redact files
	regexCacheLock.Lock()
	defer regexCacheLock.Unlock()

	regexCache = map[string]*regexp.Regexp{}
}

func buildAdditionalRedactors(path string, redacts []*troubleshootv1beta2.Redact, report *report, aliases ...string) ([]Redactor, error) {
	additionalRedactors := []Redactor{}

	for i, redact := range redacts {
		if redact == nil {
			continue
		}

		// check if redact matches path
		matches, err := redactMatchesPath(path, redact, aliases...)
		if err != nil {
			return nil, err
		}
		if !matches {
			continue
		}

		for j, literal := range redact.Removals.Values {
			additionalRedactors = append(additionalRedactors, literalString([]byte(literal), path, redactorName(i, j, redact.Name, "literal")))
		}

		for j, re := range redact.Removals.Regex {
			var newRedactor Redactor
			if re.Selector != "" {
				newRedactor, err = NewMultiLineRedactor(LineRedactor{
					regex: re.Selector,
				}, re.Redactor, MASK_TEXT, path, redactorName(i, j, redact.Name, "multiLine"), false)
				if err != nil {
					return nil, errors.Wrapf(err, "multiline redactor %+v", re)
				}
			} else {
				newRedactor, err = NewSingleLineRedactor(LineRedactor{
					regex: re.Redactor,
				}, MASK_TEXT, path, redactorName(i, j, redact.Name, "regex"), false)
				if err != nil {
					return nil, errors.Wrapf(err, "redactor %q", re)
				}
			}
			additionalRedactors = append(additionalRedactors, newRedactor)
		}

		for j, yaml := range redact.Removals.YamlPath {
			// The selector already matched. The concrete filename may itself
			// contain glob metacharacters, so do not use it as another pattern.
			r := NewYamlRedactor(yaml, "", redactorName(i, j, redact.Name, "yaml"))
			r.report = report
			additionalRedactors = append(additionalRedactors, r)
		}
	}
	return additionalRedactors, nil
}

func redactMatchesPath(path string, redact *troubleshootv1beta2.Redact, aliases ...string) (bool, error) {
	if redact.FileSelector.File == "" && len(redact.FileSelector.Files) == 0 {
		return true, nil
	}

	globs := []glob.Glob{}

	if redact.FileSelector.File != "" {
		newGlob, err := glob.Compile(redact.FileSelector.File, '/')
		if err != nil {
			return false, errors.Wrapf(err, "invalid file glob string %q", redact.FileSelector.File)
		}
		globs = append(globs, newGlob)
	}

	for i, fileGlobString := range redact.FileSelector.Files {
		newGlob, err := glob.Compile(fileGlobString, '/')
		if err != nil {
			return false, errors.Wrapf(err, "invalid file glob string %d %q", i, fileGlobString)
		}
		globs = append(globs, newGlob)
	}

	for _, thisGlob := range globs {
		if thisGlob.Match(filepath.ToSlash(path)) {
			return true, nil
		}
		for _, alias := range aliases {
			if thisGlob.Match(filepath.ToSlash(alias)) {
				return true, nil
			}
		}
	}

	return false, nil
}

// credentialEnvNamePatterns are regex fragments matched case-insensitively
// against environment variable names. Any env var whose name contains one of
// these has its value redacted, so names like OPENAI_API_KEY, SMTP_PASSWORD or
// GITHUB_CLIENT_SECRET never reach a support bundle in cleartext.
var credentialEnvNamePatterns = []struct {
	// pattern must be lowercase: it doubles as the `scan` prefilter, which is
	// matched against a lowercased copy of the line.
	pattern string
	// desc completes the "...names that look like %s" redactor name
	desc string
}{
	{pattern: `api[-_]?key`, desc: "API keys"},
	{pattern: `secret`, desc: "secrets"},
	{pattern: `auth`, desc: "authorization credentials"},
	{pattern: `private[-_]?key`, desc: "private keys"},
	{pattern: `(?:credential|creds)`, desc: "credentials"},
}

func getRedactors(path string, aliases ...string) ([]Redactor, error) {
	// (?i) makes it case insensitive
	// groups named with `?P<mask>` will be masked
	// groups named with `?P<drop>` will be removed (replaced with empty strings)
	singleLines := []struct {
		regex LineRedactor
		name  string
	}{
		// aws secrets
		{
			regex: LineRedactor{
				regex:        `(?i)(\\\"name\\\":\\\"[^\"]*SECRET_?ACCESS_?KEY\\\",\\\"value\\\":\\\")(?P<mask>(?:\\\\\\"|[^\"])*)(\\\")`,
				scan:         `secret_?access_?key`,
				requiredByte: '\\',
			},
			name: "Redact values for environment variables that look like AWS Secret Access Keys",
		},
		{
			regex: LineRedactor{
				regex:        `(?i)(\\\"name\\\":\\\"[^\"]*ACCESS_?KEY_?ID\\\",\\\"value\\\":\\\")(?P<mask>(?:\\\\\\"|[^\"])*)(\\\")`,
				scan:         `access_?key_?id`,
				requiredByte: '\\',
			},
			name: "Redact values for environment variables that look like AWS Access Keys",
		},
		{
			regex: LineRedactor{
				regex:        `(?i)(\\\"name\\\":\\\"[^\"]*OWNER_?ACCOUNT\\\",\\\"value\\\":\\\")(?P<mask>(?:\\\\\\"|[^\"])*)(\\\")`,
				scan:         `owner_?account`,
				requiredByte: '\\',
			},
			name: "Redact values for environment variables that look like AWS Owner or Account numbers",
		},
		// passwords in general
		{
			regex: LineRedactor{
				regex:        `(?i)(\\\"name\\\":\\\"[^\"]*password[^\"]*\\\",\\\"value\\\":\\\")(?P<mask>(?:\\\\\\"|[^\"])*)(\\\")`,
				scan:         `password`,
				requiredByte: '\\',
			},
			name: "Redact values for environment variables with names beginning with 'password'",
		},
		// tokens in general
		{

			regex: LineRedactor{
				regex:        `(?i)(\\\"name\\\":\\\"[^\"]*token[^\"]*\\\",\\\"value\\\":\\\")(?P<mask>(?:\\\\\\"|[^\"])*)(\\\")`,
				scan:         `token`,
				requiredByte: '\\',
			},
			name: "Redact values for environment variables with names beginning with 'token'",
		},
		{
			regex: LineRedactor{
				regex:        `(?i)(\\\"name\\\":\\\"[^\"]*database[^\"]*\\\",\\\"value\\\":\\\")(?P<mask>(?:\\\\\\"|[^\"])*)(\\\")`,
				scan:         `database`,
				requiredByte: '\\',
			},
			name: "Redact values for environment variables with names beginning with 'database'",
		},
		{
			regex: LineRedactor{
				regex:        `(?i)(\\\"name\\\":\\\"[^\"]*user[^\"]*\\\",\\\"value\\\":\\\")(?P<mask>(?:\\\\\\"|[^\"])*)(\\\")`,
				scan:         `user`,
				requiredByte: '\\',
			},
			name: "Redact values for environment variables with names beginning with 'user'",
		},
		// credentials in a URI of any scheme, with or without a trailing path.
		// the fuller redactors below mask the host and database name as well,
		// but only match when a database name is present.
		// http://user:password@host:8888
		// postgres://user:password@host:5432
		{
			regex: LineRedactor{
				regex:        `(?i)([a-z][a-z\d+.\-]*)(:\/\/)(?P<mask>[^:\"\/]+){1}(:)(?P<mask>[^@\"\/]+){1}(?P<host>@[^:\/\s\"]+){1}(?P<port>:[\d]+)?`,
				scan:         `:\/\/[^:\"\/]+:[^@\"\/]+@`,
				requiredByte: '@',
			},
			name: "Redact connection strings with username and password",
		},
		// user:password@tcp(host:3309)/db-name
		{
			regex: LineRedactor{
				regex:        `\b(?P<mask>[^:\"\/]*){1}(:)(?P<mask>[^:\"\/]*){1}(@(?:tcp[46]?|unix)\()(?P<mask>[^:\"\/]*){1}(?P<port>:[\d]*)?(\)\/)(?P<mask>[\w\d\S-_]+){1}\b`,
				scan:         `@(?:tcp|unix)`,
				requiredByte: '@',
			},
			name: "Redact database connection strings that contain username and password",
		},
		// user:password@tcp(host:3309), with no trailing /db-name. tcp4, tcp6 and
		// unix sockets are the other network types the mysql driver accepts.
		// the password runs to the @, so that slashes and colons in it are masked too.
		{
			regex: LineRedactor{
				regex:        `(?P<mask>[^:\"\/\s]*){1}(:)(?P<mask>[^@\"\s]*){1}(@(?:tcp[46]?|unix)\()`,
				scan:         `@(?:tcp|unix)`,
				requiredByte: '@',
			},
			name: "Redact database connection strings that contain username and password",
		},
		// standard postgres and mysql connection strings
		// protocol://user:password@host:5432/db
		{
			regex: LineRedactor{
				regex:        `\b(\w*:\/\/)(?P<mask>[^:\"\/]*){1}(:)(?P<mask>[^:\"\/]*){1}(@)(?P<mask>[^:\"\/]*){1}(?P<port>:[\d]*)?(\/)(?P<mask>[\w\d\S-_]+){1}\b`,
				scan:         `\b(\w*:\/\/)([^:\"\/]*)(:)([^@\"\/]*)(@)([^:\"\/]*)(:[\d]*)?(\/)([\w\d\S-_]+)\b`,
				requiredByte: '@',
			},
			name: "Redact database connection strings that contain username and password",
		},
		{
			regex: LineRedactor{
				regex:        `(?i)(Data Source *= *)(?P<mask>[^\;]+)(;)`,
				scan:         `data source`,
				requiredByte: ';',
			},
			name: "Redact 'Data Source' values commonly found in database connection strings",
		},
		{
			regex: LineRedactor{
				regex:        `(?i)(location *= *)(?P<mask>[^\;]+)(;)`,
				scan:         `location`,
				requiredByte: ';',
			},
			name: "Redact 'location' values commonly found in database connection strings",
		},
		{
			regex: LineRedactor{
				regex:        `(?i)(User ID *= *)(?P<mask>[^\;]+)(;)`,
				scan:         `user id`,
				requiredByte: ';',
			},
			name: "Redact 'User ID' values commonly found in database connection strings",
		},
		{
			regex: LineRedactor{
				regex:        `(?i)(password *= *)(?P<mask>[^\;]+)(;)`,
				scan:         `password`,
				requiredByte: ';',
			},
			name: "Redact 'password' values commonly found in database connection strings",
		},
		{
			regex: LineRedactor{
				regex:        `(?i)(Server *= *)(?P<mask>[^\;]+)(;)`,
				scan:         `server`,
				requiredByte: ';',
			},
			name: "Redact 'Server' values commonly found in database connection strings",
		},
		{
			regex: LineRedactor{
				regex:        `(?i)(Database *= *)(?P<mask>[^\;]+)(;)`,
				scan:         `database`,
				requiredByte: ';',
			},
			name: "Redact 'Database' values commonly found in database connection strings",
		},
		{
			regex: LineRedactor{
				regex:        `(?i)(Uid *= *)(?P<mask>[^\;]+)(;)`,
				scan:         `uid`,
				requiredByte: ';',
			},
			name: "Redact 'UID' values commonly found in database connection strings",
		},
		{
			regex: LineRedactor{
				regex:        `(?i)(Pwd *= *)(?P<mask>[^\;]+)(;)`,
				scan:         `pwd`,
				requiredByte: ';',
			},
			name: "Redact 'Pwd' values commonly found in database connection strings",
		},
	}

	redactors := make([]Redactor, 0)
	for _, re := range singleLines {
		r, err := NewSingleLineRedactor(re.regex, MASK_TEXT, path, re.name, true)
		if err != nil {
			return nil, err // maybe skip broken ones?
		}
		redactors = append(redactors, r)
	}

	doubleLines := []struct {
		selector LineRedactor
		redactor string
		name     string
	}{
		{
			selector: LineRedactor{
				regex:        `(?i)"name": *"[^\"]*SECRET_?ACCESS_?KEY[^\"]*"`,
				scan:         `secret_?access_?key`,
				requiredByte: '"',
			},
			redactor: `(?i)("value": *")(?P<mask>.*[^\"]*)(")`,
			name:     "Redact AWS Secret Access Key values in multiline JSON",
		},
		{
			selector: LineRedactor{
				regex:        `(?i)"name": *"[^\"]*ACCESS_?KEY_?ID[^\"]*"`,
				scan:         `access_?key_?id`,
				requiredByte: '"',
			},
			redactor: `(?i)("value": *")(?P<mask>.*[^\"]*)(")`,
			name:     "Redact AWS Access Key ID values in multiline JSON",
		},
		{
			selector: LineRedactor{
				regex:        `(?i)"name": *"[^\"]*OWNER_?ACCOUNT[^\"]*"`,
				scan:         `owner_?account`,
				requiredByte: '"',
			},
			redactor: `(?i)("value": *")(?P<mask>.*[^\"]*)(")`,
			name:     "Redact AWS Owner and Account Numbers in multiline JSON",
		},
		{
			selector: LineRedactor{
				regex:        `(?i)"name": *".*password[^\"]*"`,
				scan:         `password`,
				requiredByte: '"',
			},
			redactor: `(?i)("value": *")(?P<mask>.*[^\"]*)(")`,
			name:     "Redact password environment variables in multiline JSON",
		},
		{
			selector: LineRedactor{
				regex:        `(?i)"name": *".*token[^\"]*"`,
				scan:         `token`,
				requiredByte: '"',
			},
			redactor: `(?i)("value": *")(?P<mask>.*[^\"]*)(")`,
			name:     "Redact values that look like API tokens in multiline JSON",
		},
		{
			selector: LineRedactor{
				regex:        `(?i)"name": *".*database[^\"]*"`,
				scan:         `database`,
				requiredByte: '"',
			},
			redactor: `(?i)("value": *")(?P<mask>.*[^\"]*)(")`,
			name:     "Redact database connection strings in multiline JSON",
		},
		{
			selector: LineRedactor{
				regex:        `(?i)"name": *".*user[^\"]*"`,
				scan:         `user`,
				requiredByte: '"',
			},
			redactor: `(?i)("value": *")(?P<mask>.*[^\"]*)(")`,
			name:     "Redact usernames in multiline JSON",
		},
		{
			selector: LineRedactor{
				regex:        `(?i)"entity": *"(osd|client|mgr)\..*[^\"]*"`,
				scan:         `(osd|client|mgr)`,
				requiredByte: '"',
			},
			redactor: `(?i)("key": *")(?P<mask>.{38}==[^\"]*)(")`,
			name:     "Redact 'key' values found in Ceph auth lists",
		},
	}

	for _, l := range doubleLines {
		r, err := NewMultiLineRedactor(l.selector, l.redactor, MASK_TEXT, path, l.name, true)
		if err != nil {
			return nil, err // maybe skip broken ones?
		}
		redactors = append(redactors, r)
	}

	// Each credential env-name pattern gets both a single-line redactor (escaped
	// JSON, e.g. `\\"name\\":\\"FOO\\",\\"value\\":\\"bar\\"`) and a multi-line one
	// (indented JSON, where "name" and "value" land on separate lines).
	for _, p := range credentialEnvNamePatterns {
		single, err := NewSingleLineRedactor(LineRedactor{
			regex:        fmt.Sprintf(`(?i)(\\\"name\\\":\\\"[^\"]*%s[^\"]*\\\",\\\"value\\\":\\\")(?P<mask>(?:\\\\\\"|[^\"])*)(\\\")`, p.pattern),
			scan:         p.pattern,
			requiredByte: '\\',
		}, MASK_TEXT, path, fmt.Sprintf("Redact values for environment variables with names that look like %s", p.desc), true)
		if err != nil {
			return nil, err
		}
		redactors = append(redactors, single)

		multi, err := NewMultiLineRedactor(LineRedactor{
			regex:        fmt.Sprintf(`(?i)"name": *"[^\"]*%s[^\"]*"`, p.pattern),
			scan:         p.pattern,
			requiredByte: '"',
		}, `(?i)("value": *")(?P<mask>.*[^\"]*)(")`, MASK_TEXT, path, fmt.Sprintf("Redact environment variables that look like %s in multiline JSON", p.desc), true)
		if err != nil {
			return nil, err
		}
		redactors = append(redactors, multi)
	}

	// Add built-in redactors that are scoped to specific custom resource files.
	scopedRedactors, err := buildAdditionalRedactors(path, kurlInstallerRedactors, allRedactions, aliases...)
	if err != nil {
		return nil, err
	}
	redactors = append(redactors, scopedRedactors...)

	return redactors, nil
}

func getReplacementPattern(re *regexp.Regexp, maskText string) string {
	substStr := ""
	for i, name := range re.SubexpNames() {
		if i == 0 { // index 0 is the entire string
			continue
		}
		if name == "" {
			substStr = fmt.Sprintf("%s$%d", substStr, i)
		} else if name == "mask" {
			substStr = fmt.Sprintf("%s%s", substStr, maskText)
		} else if name == "drop" {
			// no-op, string is just dropped from result
		} else {
			substStr = fmt.Sprintf("%s${%s}", substStr, name)
		}
	}
	return substStr
}

// getTokenizedReplacementPattern creates a replacement pattern that tokenizes matched groups
func getTokenizedReplacementPattern(re *regexp.Regexp, line []byte, context string) []byte {
	return getTokenizedReplacementPatternWithPath(re, line, context, "")
}

// getTokenizedReplacementPatternWithPath creates a replacement pattern that tokenizes matched groups with file path tracking
func getTokenizedReplacementPatternWithPath(re *regexp.Regexp, line []byte, context, filePath string) []byte {
	tokenizer := GetGlobalTokenizer()
	if !tokenizer.IsEnabled() {
		// Fallback to original behavior
		return []byte(getReplacementPattern(re, MASK_TEXT))
	}

	// Find all matches and their submatches
	matches := re.FindSubmatch(line)
	if matches == nil {
		return line // No match found
	}

	substStr := ""
	for i, name := range re.SubexpNames() {
		if i == 0 { // index 0 is the entire string
			continue
		}
		if i >= len(matches) {
			continue
		}

		if name == "" {
			// Unnamed group - preserve as is
			substStr = fmt.Sprintf("%s$%d", substStr, i)
		} else if name == "mask" {
			// This is the group to be tokenized
			secretValue := string(matches[i])
			if secretValue != "" {
				// Use the path-aware tokenization method
				token := tokenizer.TokenizeValueWithPath(secretValue, context, filePath)
				substStr = fmt.Sprintf("%s%s", substStr, token)
			} else {
				substStr = fmt.Sprintf("%s%s", substStr, MASK_TEXT)
			}
		} else if name == "drop" {
			// no-op, string is just dropped from result
		} else {
			// Named group - preserve as is
			substStr = fmt.Sprintf("%s${%s}", substStr, name)
		}
	}
	return re.ReplaceAll(line, []byte(substStr))
}

func (r *report) addRedaction(redaction Redaction) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list.ByRedactor[redaction.RedactorName] = append(r.list.ByRedactor[redaction.RedactorName], redaction)
	r.list.ByFile[redaction.File] = append(r.list.ByFile[redaction.File], redaction)
}

func redactorName(redactorNum, withinRedactorNum int, redactorName, redactorType string) string {
	if redactorName != "" {
		return fmt.Sprintf("%s.%s.%d", redactorName, redactorType, withinRedactorNum)
	}
	return fmt.Sprintf("unnamed-%d.%s.%d", redactorNum, redactorType, withinRedactorNum)
}
