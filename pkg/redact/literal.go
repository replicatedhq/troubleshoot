package redact

import (
	"bytes"
	"io"
)

type literalRedactor struct {
	match      []byte
	filePath   string
	redactName string
	isDefault  bool
}

func literalString(match []byte, path, name string) Redactor {
	return literalRedactor{
		match:      match,
		filePath:   path,
		redactName: name,
	}
}

func (r literalRedactor) Redact(input io.Reader, path string) io.Reader {
	return newRedactingReader(input, r.newLineRule())
}

func (r literalRedactor) newLineRule() lineRule {
	return func(line *redactionLine) {
		if !bytes.Contains(line.data, r.match) {
			return
		}

		replacement := maskTextBytes
		if tokenizer := GetGlobalTokenizer(); tokenizer.IsEnabled() {
			replacement = []byte(tokenizer.TokenizeValueWithPath(string(r.match), r.redactName, r.filePath))
		}
		line.replace(bytes.ReplaceAll(line.data, r.match, replacement), r.redactName, r.filePath, r.isDefault)
	}
}
