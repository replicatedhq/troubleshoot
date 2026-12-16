package redact

import (
	"io"
	"regexp"
)

type MultiLineRedactor struct {
	selector   lineMatcher
	re         *regexp.Regexp
	maskText   string
	filePath   string
	redactName string
	isDefault  bool
}

func NewMultiLineRedactor(re1 LineRedactor, re2 string, maskText, path, name string, isDefault bool) (*MultiLineRedactor, error) {
	selector, err := re1.compile()
	if err != nil {
		return nil, err
	}
	re, err := compileRegex(re2)
	if err != nil {
		return nil, err
	}
	return &MultiLineRedactor{selector: selector, re: re, maskText: maskText, filePath: path, redactName: name, isDefault: isDefault}, nil
}

func (r *MultiLineRedactor) Redact(input io.Reader, path string) io.Reader {
	return newRedactingReader(input, r.newLineRule())
}

func (r *MultiLineRedactor) newLineRule() lineRule {
	// A matched selector consumes the next line, even if the replacement
	// doesn't match it. Keep this state private to each rule and input.
	pending := false
	return func(line *redactionLine) {
		if !pending {
			pending = r.selector.matches(line)
			return
		}
		pending = false
		line.replaceRegex(r.re, r.maskText, r.redactName, r.filePath, r.isDefault)
	}
}
