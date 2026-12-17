package redact

import (
	"bufio"
	"bytes"
	"io"
	"regexp"

	"github.com/replicatedhq/troubleshoot/pkg/constants"
)

// Rules run in spec order on the same line. A rule can keep state across
// lines, so build a new one for each reader.
type lineRule func(*redactionLine)

type lineRuleFactory interface {
	newLineRule() lineRule
}

type redactionLine struct {
	report *report
	number int
	data   []byte
	lower  []byte
}

type lineMatcher struct {
	pattern      *regexp.Regexp
	scan         *regexp.Regexp
	requiredByte byte
}

func (r LineRedactor) compile() (lineMatcher, error) {
	pattern, err := compileRegex(r.regex)
	if err != nil {
		return lineMatcher{}, err
	}
	m := lineMatcher{pattern: pattern, requiredByte: r.requiredByte}
	if r.scan != "" {
		m.scan, err = compileRegex(r.scan)
	}
	return m, err
}

func (m *lineMatcher) matches(l *redactionLine) bool {
	if m.requiredByte != 0 && bytes.IndexByte(l.data, m.requiredByte) < 0 {
		return false
	}
	if m.scan != nil {
		if l.lower == nil {
			l.lower = bytes.ToLower(l.data)
		}
		if !m.scan.Match(l.lower) {
			return false
		}
	}
	return m.pattern.Match(l.data)
}

func (l *redactionLine) replaceRegex(re *regexp.Regexp, mask, name, file string, isDefault bool) {
	var out []byte
	if GetGlobalTokenizer().IsEnabled() {
		out = getTokenizedReplacementPatternWithPath(re, l.data, name, file)
	} else {
		out = re.ReplaceAll(l.data, []byte(getReplacementPattern(re, mask)))
	}
	l.replace(out, name, file, isDefault)
}

func (l *redactionLine) replace(out []byte, name, file string, isDefault bool) {
	if bytes.Equal(l.data, out) {
		return
	}
	l.report.addRedaction(Redaction{
		RedactorName:      name,
		CharactersRemoved: len(l.data) - len(out),
		Line:              l.number,
		File:              file,
		IsDefaultRedactor: isDefault,
	})
	l.data = out
	l.lower = nil // Later prefilters must see the replacement.
}

// Read on demand so an interrupted copy cannot strand a goroutine writing
// to a pipe. Only the current line and its unread output need to be retained.
type redactingReader struct {
	input   *LineReader
	rules   []lineRule
	line    redactionLine
	pending []byte
	err     error
}

func newRedactingReader(input io.Reader, rules ...lineRule) io.Reader {
	return allRedactions.newRedactingReader(input, rules...)
}

func (r *report) newRedactingReader(input io.Reader, rules ...lineRule) io.Reader {
	if len(rules) == 0 {
		return input
	}
	return &redactingReader{input: NewLineReader(input), rules: rules, line: redactionLine{report: r}}
}

func (r *redactingReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(r.pending) == 0 && r.err == nil {
		line, newline, err := r.input.readLine(r.line.data[:0])
		r.err = err
		r.line = redactionLine{number: r.line.number + 1, data: line, report: r.line.report}
		for _, rule := range r.rules {
			if !newline && len(r.line.data) == 0 {
				break // EOF, or an unterminated last line removed by an earlier rule.
			}
			// The old pipeline checked this limit at the input of every rule.
			if len(r.line.data) > constants.SCANNER_MAX_SIZE {
				r.err = bufio.ErrTooLong
				return 0, r.err
			}
			rule(&r.line)
		}
		r.pending = r.line.data
		if newline {
			r.pending = append(r.pending, '\n')
		}
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	if len(r.pending) != 0 {
		return n, nil
	}
	return n, r.err
}
