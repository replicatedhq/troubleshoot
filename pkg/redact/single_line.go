package redact

import "io"

type SingleLineRedactor struct {
	matcher    lineMatcher
	maskText   string
	filePath   string
	redactName string
	isDefault  bool
}

var NEW_LINE = []byte{'\n'}

func NewSingleLineRedactor(re LineRedactor, maskText, path, name string, isDefault bool) (*SingleLineRedactor, error) {
	matcher, err := re.compile()
	if err != nil {
		return nil, err
	}
	return &SingleLineRedactor{matcher: matcher, maskText: maskText, filePath: path, redactName: name, isDefault: isDefault}, nil
}

func (r *SingleLineRedactor) Redact(input io.Reader, path string) io.Reader {
	return newRedactingReader(input, r.newLineRule())
}

func (r *SingleLineRedactor) newLineRule() lineRule {
	return func(line *redactionLine) {
		if r.matcher.matches(line) {
			line.replaceRegex(r.matcher.pattern, r.maskText, r.redactName, r.filePath, r.isDefault)
		}
	}
}
