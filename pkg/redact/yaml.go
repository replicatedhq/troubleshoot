package redact

import (
	"bytes"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v2"
	"k8s.io/klog/v2"
)

type YamlRedactor struct {
	report     *report
	maskPath   []string
	foundMatch bool
	filePath   string
	redactName string
	isDefault  bool
}

func NewYamlRedactor(yamlPath, filePath, name string) *YamlRedactor {
	pathComponents := strings.Split(yamlPath, ".")
	return &YamlRedactor{maskPath: pathComponents, filePath: filePath, redactName: name, report: allRedactions}
}

func (r *YamlRedactor) Redact(input io.Reader, path string) io.Reader {
	if r.filePath != "" {
		match, err := filepath.Match(r.filePath, path)
		if err != nil {
			klog.Errorf("Failed to match %q and %q: %v", r.filePath, path, err)
			return input
		}
		if !match {
			return input
		}
	}
	// Use the concrete path for tokenization, independently of the glob.
	rule := *r
	rule.filePath = path
	return &yamlReader{input: input, rule: rule, path: path}
}

// YAML needs a whole document. Load it only on the first read so that a
// failed destination cannot leave a producer blocked on an unread pipe.
type yamlReader struct {
	input  io.Reader
	rule   YamlRedactor
	path   string
	output *bytes.Reader
	err    error
}

func (r *yamlReader) Read(p []byte) (int, error) {
	if r.output == nil && r.err == nil {
		r.output, r.err = r.load()
		r.input = nil
	}
	if r.err != nil {
		return 0, r.err
	}
	return r.output.Read(p)
}

func (r *yamlReader) load() (*bytes.Reader, error) {
	doc, err := io.ReadAll(r.input)
	if err != nil {
		return nil, err
	}
	var value interface{}
	if err := yaml.Unmarshal(doc, &value); err != nil {
		// Files selected by a glob need not be YAML.
		return bytes.NewReader(doc), nil
	}
	clean := r.rule.redactYaml(value, r.rule.maskPath)
	if !r.rule.foundMatch {
		return bytes.NewReader(doc), nil
	}
	out, err := yaml.Marshal(clean)
	if err != nil {
		return nil, err
	}
	r.rule.report.addRedaction(Redaction{
		RedactorName:      r.rule.redactName,
		CharactersRemoved: len(doc) - len(out),
		Line:              0, // YAML paths do not identify a source line.
		File:              r.path,
		IsDefaultRedactor: r.rule.isDefault,
	})
	return bytes.NewReader(out), nil
}

func (r *YamlRedactor) redactYaml(in interface{}, path []string) interface{} {
	if len(path) == 0 {
		r.foundMatch = true

		// Use tokenization if enabled
		tokenizer := GetGlobalTokenizer()
		if tokenizer.IsEnabled() {
			// Convert the value to string and tokenize it
			if valueStr, ok := in.(string); ok && valueStr != "" {
				context := r.redactName
				return tokenizer.TokenizeValueWithPath(valueStr, context, r.filePath)
			}
		}

		return MASK_TEXT
	}
	switch typed := in.(type) {
	case []interface{}:
		// check if first path element is * - if it is, run redact on all children
		if path[0] == "*" {
			var newArr []interface{}
			for _, child := range typed {
				newChild := r.redactYaml(child, path[1:])
				newArr = append(newArr, newChild)
			}
			return newArr
		}
		// check if first path element is an integer - if it is, run redact on that child
		pathIdx, err := strconv.Atoi(path[0])
		if err != nil {
			return typed
		}
		if len(typed) > pathIdx {
			child := typed[pathIdx]
			typed[pathIdx] = r.redactYaml(child, path[1:])
			return typed
		}
		return typed
	case map[interface{}]interface{}:
		if path[0] == "*" && len(typed) > 0 {
			newMap := map[interface{}]interface{}{}
			for key, child := range typed {
				newMap[key] = r.redactYaml(child, path[1:])
			}
			return newMap
		}

		child, ok := typed[path[0]]
		if ok {
			newChild := r.redactYaml(child, path[1:])
			typed[path[0]] = newChild
		}
		return typed
	default:
		return typed
	}
}
