package util

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/user"
	"regexp"
	"strings"
	"text/template"

	"github.com/Masterminds/sprig/v3"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

const HOST_COLLECTORS_RUN_AS_ROOT_PROMPT = "Some host collectors need to be run as root.\nDo you want to exit and rerun the command using sudo?"

func HomeDir() string {
	if h := os.Getenv("HOME"); h != "" {
		return h
	}
	return ""
}

func IsURL(str string) bool {
	parsed, err := url.ParseRequestURI(str)
	if err != nil {
		return false
	}

	return parsed.Scheme != ""
}

func AppName(name string) string {
	words := strings.Split(cases.Title(language.English).String(strings.ReplaceAll(name, "-", " ")), " ")
	casedWords := []string{}
	for i, word := range words {
		if strings.ToLower(word) == "ai" {
			casedWords = append(casedWords, "AI")
		} else if strings.ToLower(word) == "io" && i > 0 {
			casedWords[i-1] += ".io"
		} else {
			casedWords = append(casedWords, word)
		}
	}

	return strings.Join(casedWords, " ")
}

// Match candidate marker lines without normalizing line breaks in the
// document itself. JSON strings can contain literal Unicode separators.
const yamlBreaks = "\r\n\u0085\u2028\u2029"

var yamlSeparator = regexp.MustCompile("(?:^|\r\n|[" + yamlBreaks + "])(---[^" + yamlBreaks + "]*)")

// CountYAMLLineBreaks counts the same line endings as the document splitter.
func CountYAMLLineBreaks(text string) int {
	n := 0
	for _, br := range yamlBreaks {
		n += strings.Count(text, string(br))
	}
	return n - strings.Count(text, "\r\n") // CRLF is a single line break.
}

func SplitYAML(doc string) []string {
	parts := YAMLDocuments(doc)
	docs := make([]string, len(parts))
	for i, part := range parts {
		docs[i] = part.Text
	}
	return docs
}

// YAMLDocument keeps the original separator and leading blank lines in
// Prefix so callers can locate and edit Text without reformatting the file.
type YAMLDocument struct {
	Prefix string
	Text   string
}

func YAMLDocuments(doc string) []YAMLDocument {
	if !strings.Contains(doc, "---") || json.Valid([]byte(doc)) {
		return []YAMLDocument{{Text: doc}}
	}
	var docs []YAMLDocument
	prefixStart, start := 0, 0
	for _, marker := range yamlSeparator.FindAllStringSubmatchIndex(doc, -1) {
		line := doc[marker[2]:marker[3]]
		if len(line) > 3 && line[3] != ' ' && line[3] != '\t' {
			continue // e.g. "---value" is a scalar, not a document start.
		}
		if marker[0] > start && strings.TrimSpace(doc[start:marker[0]]) != "" {
			docs = append(docs, YAMLDocument{Prefix: doc[prefixStart:start], Text: doc[start:marker[0]]})
			prefixStart = marker[0]
		}
		// Preserve the marker for inline YAML. Kubernetes otherwise
		// interprets a flow mapping beginning with "{" as strict JSON.
		start = marker[2]
		if rest := strings.TrimLeft(line[3:], " \t"); rest == "" || rest[0] == '#' {
			start = len(doc) - len(strings.TrimLeft(doc[marker[1]:], yamlBreaks))
		}
	}
	return append(docs, YAMLDocument{Prefix: doc[prefixStart:start], Text: doc[start:]})
}

func EstimateNumberOfLines(text string) int {
	n := strings.Count(text, "\n")
	if len(text) > 0 && !strings.HasSuffix(text, "\n") {
		n++
	}
	return n
}

// Append appends elements in src to target.
// We have this function because of how the
// builtin append() function works. It treats
// target nil slices the same as empty slices.
func Append[T any](target []T, src []T) []T {
	// Do nothing only if src is nil
	if src == nil {
		return target
	}

	// In case target is nil, we need to initialize it
	// since append() will not do it for us when len(src) == 0
	if target == nil {
		target = []T{}
	}
	return append(target, src...)
}

// IsInCluster returns true if the code is running within a process
// inside a kubernetes pod
func IsInCluster() bool {
	// This is a best effort check, it's not guaranteed to be accurate
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if len(host) == 0 || len(port) == 0 {
		return false
	}

	return true
}

// RenderTemplate renders a template and returns the result as a string
func RenderTemplate(tpl string, data interface{}) (string, error) {
	// Create a new template and parse the letter into it
	t, err := template.New("data").Funcs(sprig.FuncMap()).Parse(tpl)
	if err != nil {
		return "", err
	}

	// Create a new buffer
	buf := new(bytes.Buffer)

	// Execute the template and write the bytes to the buffer
	err = t.Execute(buf, data)
	if err != nil {
		return "", err
	}

	// Return the string representation of the buffer
	return buf.String(), nil
}

func IsRunningAsRoot() bool {
	currentUser, err := user.Current()
	if err != nil {
		return false
	}

	// Check if the user ID is 0 (root's UID)
	return currentUser.Uid == "0"
}

func PromptYesNo(question string) bool {
	reader := bufio.NewReader(os.Stdin)

	for {
		fmt.Printf("%s (yes/no): ", question)

		response, err := reader.ReadString('\n')
		if err != nil {
			fmt.Println("Error reading response:", err)
			continue
		}

		response = strings.TrimSpace(response)
		response = strings.ToLower(response)

		if response == "yes" || response == "y" {
			return true
		} else if response == "no" || response == "n" {
			return false
		} else {
			fmt.Println("Please type 'yes' or 'no'.")
		}
	}
}

func Dedup[T any](objs []T) []T {
	seen := make(map[string]bool)
	out := []T{}

	if len(objs) == 0 {
		return objs
	}

	for _, o := range objs {
		data, err := json.Marshal(o)
		if err != nil {
			out = append(out, o)
			continue
		}
		key := string(data)
		if _, ok := seen[key]; !ok {
			out = append(out, o)
			seen[key] = true
		}
	}
	return out
}
