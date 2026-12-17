package analyzer

import (
	"cmp"
	"fmt"
	"path"
	"reflect"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"text/template"

	"github.com/pkg/errors"
	"github.com/replicatedhq/troubleshoot/internal/clusterresources"
	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
	iutils "github.com/replicatedhq/troubleshoot/pkg/interfaceutils"
	"gopkg.in/yaml.v2"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/klog/v2"
)

// Filemap maps each lowercased kind to its file or directory under cluster-resources.
var Filemap = clusterresources.Paths

const clusterResourceIcon = "https://troubleshoot.sh/images/analyzer-icons/text-analyze.svg"

type AnalyzeClusterResource struct {
	analyzer *troubleshootv1beta2.ClusterResource
}

func (a *AnalyzeClusterResource) Title() string {
	title := a.analyzer.CheckName
	if title == "" {
		title = a.analyzer.CollectorName
	}

	return title
}

func (a *AnalyzeClusterResource) IsExcluded() (bool, error) {
	return isExcluded(a.analyzer.Exclude)
}

func (a *AnalyzeClusterResource) Analyze(getFile getCollectedFileContents, findFiles getChildCollectedFileContents) ([]*AnalyzeResult, error) {
	result, err := a.analyzeResource(a.analyzer, getFile)
	if err != nil {
		// AnalyzeLocal skips analyzer errors. Keep unevaluable checks visible
		// to the CLI and preflight, including their strict flag.
		message := fmt.Sprintf("Cannot evaluate field %q on %s %q: %v", a.analyzer.YamlPath, a.analyzer.Kind, a.analyzer.Name, err)
		result = clusterResourceFailure(a.Title(), message)
	} else if a.missingRequiredOutcome(result) {
		result = clusterResourceFailure(a.Title(), "Invalid analyzer")
	} else if !result.IsWarn && !result.IsFail {
		// A healthy check with only warn/fail rules has no explicit pass.
		// Give it a severity so structured preflight output includes it.
		result.IsPass = true
	}
	return []*AnalyzeResult{result}, nil
}

// An explicit pass condition requires a matching outcome.
func (a *AnalyzeClusterResource) missingRequiredOutcome(result *AnalyzeResult) bool {
	if result == nil {
		return true
	}
	if result.IsPass || result.IsWarn || result.IsFail {
		return false
	}
	return slices.ContainsFunc(a.analyzer.Outcomes, func(o *troubleshootv1beta2.Outcome) bool {
		return o != nil && o.Pass != nil
	})
}

// FindResource looks up a Kubernetes resource by name in a support bundle.
// Namespaced resources use the default namespace if none is provided.
func FindResource(kind string, clusterScoped bool, namespace string, name string, getFileContents getCollectedFileContents) (interface{}, error) {
	kind = strings.ToLower(kind)
	resourceLocation, ok := Filemap[kind]
	if !ok {
		return nil, errors.New("failed to find resource")
	}

	datapath := path.Join(constants.CLUSTER_RESOURCES_DIR, resourceLocation)
	if !clusterScoped {
		if namespace == "" {
			namespace = "default"
		}
		datapath = path.Join(datapath, namespace+".json")
	}

	file, err := getFileContents(datapath)
	if err != nil {
		return nil, errors.Wrap(err, "failed to read collected resources")
	}

	var resource interface{}
	err = yaml.Unmarshal(file, &resource)
	if err != nil {
		return nil, errors.Wrap(err, "failed to parse data as yaml doc")
	}

	items, err := resourceItems(kind, resource)
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		resourceName, err := iutils.GetAtPath(item, "metadata.name")
		if err != nil {
			return nil, errors.Wrapf(err, "Failed to find resource with name: %s", name)
		}
		if resourceName == name {
			return item, nil
		}
	}

	return nil, nil
}

// The namespace collector writes an array for a namespace filter and a single
// object for a single namespace. All other resources use Kubernetes lists.
func resourceItems(kind string, resource any) ([]any, error) {
	if kind == "namespace" {
		if namespaces, ok := resource.([]any); ok {
			return namespaces, nil
		}
		if ns, ok := resource.(map[any]any); ok && ns["items"] == nil && ns["metadata"] != nil {
			return []any{ns}, nil
		}
	}
	items, err := iutils.GetAtPath(resource, "items")
	if err != nil {
		return nil, errors.Wrap(err, "failed to get items from file")
	}
	if items == nil {
		return nil, nil
	}
	list, ok := items.([]any)
	if !ok {
		return nil, errors.Errorf("expected a list of %s items", kind)
	}
	return list, nil
}

var resourceWhen = regexp.MustCompile(`^([!<>=]+)\s*(\S+)$`)

func compareWhentoResource(when string, actual any) (bool, error) {
	parts := resourceWhen.FindStringSubmatch(strings.TrimSpace(when))
	if parts == nil {
		return false, errors.New("expected a comparison operator and a value")
	}
	op, err := ParseComparisonOperator(parts[1])
	if err != nil {
		return false, err
	}

	var order int
	switch value := actual.(type) {
	case int:
		expected, err := strconv.Atoi(parts[2])
		if err != nil {
			return false, fmt.Errorf("expected an integer: %w", err)
		}
		order = cmp.Compare(value, expected)
	case string:
		if strings.HasSuffix(value, "%") {
			return false, errors.New("cannot compare a percentage to a count or quantity")
		}
		quantity, err := resource.ParseQuantity(value)
		if err != nil {
			return false, fmt.Errorf("invalid resource quantity: %w", err)
		}
		expected, err := resource.ParseQuantity(parts[2])
		if err != nil {
			return false, fmt.Errorf("invalid comparison quantity: %w", err)
		}
		// Value rounds fractional quantities such as CPU millicores to whole units.
		order = quantity.Cmp(expected)
	default:
		return false, fmt.Errorf("expected an integer or a quantity, got %T", actual)
	}

	switch op {
	case Equal:
		return order == 0, nil
	case NotEqual:
		return order != 0, nil
	case LessThan:
		return order < 0, nil
	case LessThanOrEqual:
		return order <= 0, nil
	case GreaterThan:
		return order > 0, nil
	case GreaterThanOrEqual:
		return order >= 0, nil
	default:
		return false, fmt.Errorf("unsupported comparison operator %q", parts[1])
	}
}

func analyzeWhenField(actual interface{}, outcomes []*troubleshootv1beta2.Outcome, checkName string) (*AnalyzeResult, error) {

	result := &AnalyzeResult{
		Title:   checkName,
		IconKey: "kubernetes_text_analyze",
		IconURI: clusterResourceIcon + "?w=13&h=16",
	}

	for _, outcome := range outcomes {
		if outcome.Fail != nil {
			if outcome.Fail.When != "" {
				compareResult, err := compareWhentoResource(outcome.Fail.When, actual)
				if err != nil {
					return nil, errors.Wrapf(err, "failed to process when statement: %s", outcome.Fail.When)
				}
				if compareResult {
					result.IsFail = true
					result.Message = outcome.Fail.Message
					result.URI = outcome.Fail.URI
					return result, nil
				}
			} else {
				result.IsFail = true
				result.Message = outcome.Fail.Message
				result.URI = outcome.Fail.URI

				return result, nil
			}
		}
		if outcome.Warn != nil {

			if outcome.Warn.When != "" {
				compareResult, err := compareWhentoResource(outcome.Warn.When, actual)
				if err != nil {
					return nil, errors.Wrapf(err, "failed to process when statement: %s", outcome.Warn.When)
				}
				if compareResult {
					result.IsWarn = true
					result.Message = outcome.Warn.Message
					result.URI = outcome.Warn.URI
					return result, nil
				}
			} else {
				result.IsWarn = true
				result.Message = outcome.Warn.Message
				result.URI = outcome.Warn.URI

				return result, nil
			}

		}
		if outcome.Pass != nil {

			if outcome.Pass.When != "" {
				compareResult, err := compareWhentoResource(outcome.Pass.When, actual)
				if err != nil {
					return nil, errors.Wrapf(err, "failed to process when statement: %s", outcome.Pass.When)
				}
				if compareResult {
					result.IsPass = true
					result.Message = outcome.Pass.Message
					result.URI = outcome.Pass.URI
					return result, nil
				}
			} else {
				result.IsPass = true
				result.Message = outcome.Pass.Message
				result.URI = outcome.Pass.URI

				return result, nil
			}
		}
	}

	return result, nil
}

func clusterResourceFailure(title, message string) *AnalyzeResult {
	return &AnalyzeResult{
		Title:   title,
		IconKey: "kubernetes_text_analyze",
		IconURI: clusterResourceIcon,
		IsFail:  true,
		Message: message,
	}
}

func (a *AnalyzeClusterResource) analyzeResource(analyzer *troubleshootv1beta2.ClusterResource, getFileContents getCollectedFileContents) (*AnalyzeResult, error) {
	selected, err := FindResource(analyzer.Kind, analyzer.ClusterScoped, analyzer.Namespace, analyzer.Name, getFileContents)
	if err != nil {
		klog.Errorf("failed to find resource: %v", err)
	}
	if err != nil || selected == nil {
		var message string
		if analyzer.ClusterScoped {
			message = fmt.Sprintf("%s %s does not exist", analyzer.Kind, analyzer.Name)
		} else {
			message = fmt.Sprintf("%s %s in namespace %s does not exist", analyzer.Kind, analyzer.Name, analyzer.Namespace)
		}
		return clusterResourceFailure(a.Title(), message), nil
	}

	actual, err := iutils.GetAtPath(selected, analyzer.YamlPath)
	if err != nil {
		klog.Errorf("invalid yaml path: %s for kind: %s: %v", analyzer.YamlPath, analyzer.Kind, err)
		return clusterResourceFailure(a.Title(), "YAML path provided is invalid"), nil
	}

	// Conditional templates can leave blank list items. Preserve the caller's
	// slice and skip these entries in every comparison mode.
	blank := func(o *troubleshootv1beta2.Outcome) bool {
		return o == nil || (o.Fail == nil && o.Warn == nil && o.Pass == nil)
	}
	outcomes := analyzer.Outcomes
	if slices.ContainsFunc(outcomes, blank) {
		outcomes = slices.DeleteFunc(slices.Clone(outcomes), blank)
	}
	if len(outcomes) == 0 {
		return clusterResourceFailure(a.Title(), "clusterResource requires at least one non-empty outcome"), nil
	}

	title := a.Title()
	if analyzer.ExpectedValue != "" {
		matched, err := resourceValueMatches(analyzer.ExpectedValue, actual)
		if err != nil {
			return nil, err
		}
		return analyzeResourceMatch(matched, outcomes, title, clusterResourceIcon+"?w=13&h=16")
	}

	missingField := func() *AnalyzeResult {
		message := fmt.Sprintf("Field %q is missing or null on %s %q", analyzer.YamlPath, analyzer.Kind, analyzer.Name)
		return clusterResourceFailure(title, message)
	}
	if analyzer.RegexPattern != "" || analyzer.RegexGroups != "" {
		pattern := cmp.Or(analyzer.RegexPattern, analyzer.RegexGroups)
		actualYAML, err := yaml.Marshal(actual)
		if err != nil {
			return nil, errors.Wrap(err, "failed to marshal actual value")
		}
		if actual == nil {
			pattern, err = resourceNullPattern(pattern)
			if err != nil {
				if analyzer.RegexPattern == "" {
					return a.regexGroupsFailure(err), nil
				}
				return nil, errors.Wrap(err, "failed to compile regex")
			}
		}
		var result *AnalyzeResult
		if analyzer.RegexPattern != "" {
			matched, err := regexp.Match(pattern, actualYAML)
			if err != nil {
				return nil, errors.Wrap(err, "failed to compile regex")
			}
			result, err = analyzeResourceMatch(matched, outcomes, title, clusterResourceIcon)
			if err != nil {
				return nil, err
			}
		} else {
			result, err = analyzeRegexGroups(pattern, actualYAML, outcomes, title)
			if err != nil {
				return a.regexGroupsFailure(err), nil
			}
		}
		if actual == nil && a.missingRequiredOutcome(result) {
			return missingField(), nil
		}
		return result, nil
	}

	result, err := analyzeWhenField(actual, outcomes, title)
	// A missing leaf and an explicit null both resolve to nil. Report a
	// failed check only if an outcome actually tried to compare the value.
	if err != nil && actual == nil {
		return missingField(), nil
	}
	return result, err
}

func (a *AnalyzeClusterResource) regexGroupsFailure(err error) *AnalyzeResult {
	// A template can include captured resource data in its execution error.
	// Keep those values out of both preflight results and logs.
	var execErr template.ExecError
	if errors.As(err, &execErr) {
		err = errors.New("failed to execute outcome message template")
	}
	check := a.analyzer
	message := fmt.Sprintf("Cannot evaluate regexGroups for field %q on %s %q: %v", check.YamlPath, check.Kind, check.Name, err)
	klog.Error(message)
	return clusterResourceFailure(a.Title(), message)
}

// Missing fields can match an explicit null alternative, such as ^(null|false).
// Only literals may match the letters in "null". A wildcard or character class
// may consume the YAML newline, so both ^null$ and ^null\s+$ work while broad
// presence checks like \S+ or .* cannot match a missing field.
func resourceNullPattern(pattern string) (string, error) {
	expr, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return "", err
	}
	var restrict func(*syntax.Regexp)
	restrict = func(r *syntax.Regexp) {
		switch r.Op {
		case syntax.OpAnyChar, syntax.OpAnyCharNotNL, syntax.OpCharClass:
			class := syntax.Inst{Op: syntax.InstRune, Rune: r.Rune}
			if r.Op == syntax.OpAnyChar || (r.Op == syntax.OpCharClass && class.MatchRune('\n')) {
				*r = syntax.Regexp{Op: syntax.OpLiteral, Rune: []rune{'\n'}}
			} else {
				*r = syntax.Regexp{Op: syntax.OpNoMatch}
			}
		case syntax.OpEndText:
			r.Op = syntax.OpEndLine
		default:
			for _, sub := range r.Sub {
				restrict(sub)
			}
		}
	}
	restrict(expr)
	return `\A(?:` + expr.String() + `)\n?\z`, nil
}

func resourceValueMatches(raw string, actual any) (bool, error) {
	var expected any
	err := yaml.Unmarshal([]byte(raw), &expected)
	if value, ok := actual.(string); ok {
		// Decode explicit YAML strings before comparing their contents.
		// Fall back to the literal for schedules like "*/5 * * * *" and
		// strings that YAML would coerce to another type, such as "001".
		if decoded, ok := expected.(string); err == nil && ok {
			return value == decoded, nil
		}
		return value == raw, nil
	}
	if err != nil {
		return false, errors.Wrap(err, "failed to parse expected value as YAML")
	}
	return reflect.DeepEqual(actual, expected), nil
}

func analyzeResourceMatch(matched bool, outcomes []*troubleshootv1beta2.Outcome, title, iconURI string) (*AnalyzeResult, error) {
	noMatch := AnalyzeResult{Title: title, IconKey: "kubernetes_text_analyze", IconURI: iconURI}
	seenCondition := false
	for _, outcome := range outcomes {
		var rule *troubleshootv1beta2.SingleOutcome
		result := noMatch
		switch {
		case outcome.Fail != nil:
			rule = outcome.Fail
			result.IsFail = true
		case outcome.Warn != nil:
			rule = outcome.Warn
			result.IsWarn = true
		case outcome.Pass != nil:
			rule = outcome.Pass
			result.IsPass = true
		default:
			continue
		}

		// Without explicit conditions, pass on a match and fail or warn
		// on a mismatch. After a condition, a blank when is the fallback.
		if rule.When != "" {
			seenCondition = true
			when, err := strconv.ParseBool(rule.When)
			if err != nil {
				return nil, errors.Wrapf(err, "failed to process when statement: %s", rule.When)
			}
			if when != matched {
				continue
			}
		} else if !seenCondition && matched != result.IsPass {
			continue
		}

		result.Message = rule.Message
		result.URI = rule.URI
		return &result, nil
	}

	return &noMatch, nil
}
