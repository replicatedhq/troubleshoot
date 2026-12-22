package redact

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"regexp/syntax"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
	"github.com/stretchr/testify/require"
)

// Check each shortcut against the regex itself. Only literals on a mandatory
// path through the expression can be used to exclude a whole line.
func TestRequiredBytes(t *testing.T) {
	var required func(*syntax.Regexp, rune) bool
	required = func(expr *syntax.Regexp, char rune) bool {
		switch expr.Op {
		case syntax.OpLiteral:
			return slices.Contains(expr.Rune, char)
		case syntax.OpCapture, syntax.OpConcat:
			for _, sub := range expr.Sub {
				if required(sub, char) {
					return true
				}
			}
		}
		return false
	}

	rules, err := getRedactors("app.log")
	require.NoError(t, err)
	for _, rule := range rules {
		var m lineMatcher
		switch r := rule.(type) {
		case *SingleLineRedactor:
			m = r.matcher
		case *MultiLineRedactor:
			m = r.selector
		}
		if m.requiredByte == 0 {
			continue
		}
		expr, err := syntax.Parse(m.pattern.String(), syntax.Perl)
		require.NoError(t, err)
		require.True(t, required(expr.Simplify(), rune(m.requiredByte)), "%q is not required by %s", m.requiredByte, m.pattern)
	}
}

func TestRedactOrderedLineRules(t *testing.T) {
	ResetRedactionList()
	t.Cleanup(ResetRedactionList)
	const path = "app.log"
	rules := []*troubleshootv1beta2.Redact{{
		Name: "custom",
		Removals: troubleshootv1beta2.Removals{
			Values: []string{"select-me"},
			Regex: []troubleshootv1beta2.Regex{
				{Selector: `^\*\*\*HIDDEN\*\*\*$`, Redactor: `(value=)(?P<mask>.+)`},
				{Selector: "^second$", Redactor: `(?P<mask>.+)`},
			},
		},
	}}
	// The first selector sees the literal replacement. Its paired line
	// doesn't match its value rule, but can still select for a different rule.
	input := "select-me\nsecond\nthird\nselect-me\nvalue=one\nselect-me\nvalue=two"
	r, err := Redact(iotest.OneByteReader(strings.NewReader(input)), path, rules)
	require.NoError(t, err)
	want := "***HIDDEN***\nsecond\n***HIDDEN***\n***HIDDEN***\nvalue=***HIDDEN***\n***HIDDEN***\nvalue=***HIDDEN***"
	require.NoError(t, iotest.TestReader(r, []byte(want)))
	report := GetRedactionList()
	require.Len(t, report.ByFile[path], 6)
	require.Equal(t, []Redaction{
		{RedactorName: "custom.multiLine.0", File: path, Line: 5, CharactersRemoved: 3 - len(MASK_TEXT)},
		{RedactorName: "custom.multiLine.0", File: path, Line: 7, CharactersRemoved: 3 - len(MASK_TEXT)},
	}, report.ByRedactor["custom.multiLine.0"])
	require.Equal(t, 3, report.ByRedactor["custom.multiLine.1"][0].Line)
}

func TestMultiLineSelectorConsumesPairPerReader(t *testing.T) {
	ResetRedactionList()
	t.Cleanup(ResetRedactionList)
	rule, err := NewMultiLineRedactor(LineRedactor{regex: "^next$"}, "(?P<mask>.+)", MASK_TEXT, "app.log", "pair", false)
	require.NoError(t, err)
	first := rule.Redact(strings.NewReader("next\nnext\nkeep\nnext\nremove"), "app.log")
	buf := make([]byte, len("next\n"))
	_, err = io.ReadFull(first, buf)
	require.NoError(t, err)
	other, err := io.ReadAll(rule.Redact(strings.NewReader("other"), "app.log"))
	require.NoError(t, err)
	require.Equal(t, "other", string(other))
	rest, err := io.ReadAll(first)
	require.NoError(t, err)
	require.Equal(t, "***HIDDEN***\nkeep\nnext\n***HIDDEN***", string(rest))
}

func TestLineRulesRefreshScanAfterReplacement(t *testing.T) {
	ResetRedactionList()
	t.Cleanup(ResetRedactionList)
	first, err := NewSingleLineRedactor(LineRedactor{regex: "(?P<mask>KEY)", scan: "key"}, "NEW", "file", "first", false)
	require.NoError(t, err)
	second, err := NewSingleLineRedactor(LineRedactor{regex: "(?P<mask>NEW)", scan: "new"}, MASK_TEXT, "file", "second", false)
	require.NoError(t, err)
	r := newRedactingReader(strings.NewReader("KEY\r\n\nKEY"), first.newLineRule(), second.newLineRule())
	require.NoError(t, iotest.TestReader(r, []byte("***HIDDEN***\r\n\n***HIDDEN***")))
}

func TestRedactRulesAroundYAML(t *testing.T) {
	ResetRedactionList()
	t.Cleanup(ResetRedactionList)
	rules := []*troubleshootv1beta2.Redact{
		{Name: "first", Removals: troubleshootv1beta2.Removals{
			Regex:    []troubleshootv1beta2.Regex{{Redactor: `(?P<drop>prefix-)(secret:)`}},
			YamlPath: []string{"secret"},
		}},
		{Name: "last", Removals: troubleshootv1beta2.Removals{Values: []string{"unchanged"}}},
	}
	r, err := Redact(strings.NewReader("prefix-secret: abc\nvisible: unchanged\n"), "config.yaml", rules)
	require.NoError(t, err)
	got, err := io.ReadAll(r)
	require.NoError(t, err)
	require.Equal(t, "secret: '***HIDDEN***'\nvisible: ***HIDDEN***\n", string(got))
	require.Len(t, GetRedactionList().ByFile["config.yaml"], 3)

	readErr := errors.New("input interrupted")
	r, err = Redact(io.MultiReader(strings.NewReader("secret: partial"), iotest.ErrReader(readErr)), "config.yaml", rules)
	require.NoError(t, err)
	_, err = io.ReadAll(r)
	require.ErrorIs(t, err, readErr)
}

func TestRedactTokenizedLines(t *testing.T) {
	ResetRedactionList()
	ResetGlobalTokenizer()
	EnableTokenization()
	t.Cleanup(ResetGlobalTokenizer)
	t.Cleanup(ResetRedactionList)
	const path = "app.log"
	input := "password=example-password;\n\"name\": \"API_TOKEN\"\n\"value\": \"example-token\"\nexample-literal"
	r, err := Redact(strings.NewReader(input), path, []*troubleshootv1beta2.Redact{{
		Removals: troubleshootv1beta2.Removals{Values: []string{"example-literal"}},
	}})
	require.NoError(t, err)
	got, err := io.ReadAll(r)
	require.NoError(t, err)
	mapping := GetGlobalTokenizer().GetRedactionMap("test")
	require.Len(t, mapping.Tokens, 3)
	for token, original := range mapping.Tokens {
		require.NotContains(t, string(got), original)
		require.Contains(t, string(got), token)
		require.Contains(t, mapping.SecretRefs[token], path)
	}
	require.Len(t, GetRedactionList().ByFile[path], 3)
}

func TestRedactLineBoundaries(t *testing.T) {
	ResetRedactionList()
	t.Cleanup(ResetRedactionList)
	// Split a literal across the read buffer and use small output reads.
	prefix := bytes.Repeat([]byte{'x'}, 64*1024-2)
	input := append(bytes.Clone(prefix), "secret\r\n\n\xfftail"...)
	r, err := Redact(bytes.NewReader(input), "file", []*troubleshootv1beta2.Redact{{
		Removals: troubleshootv1beta2.Removals{Values: []string{"secret"}},
	}})
	require.NoError(t, err)
	require.NoError(t, iotest.TestReader(r, append(prefix, "***HIDDEN***\r\n\n\xfftail"...)))

	// An expanding mask can put an intermediate line over the limit.
	rule := literalRedactor{match: []byte("a"), filePath: "file", redactName: "literal"}
	r = newRedactingReader(strings.NewReader(strings.Repeat("a", constants.SCANNER_MAX_SIZE/len(MASK_TEXT)+1)),
		rule.newLineRule(), rule.newLineRule())
	_, err = io.Copy(io.Discard, r)
	require.ErrorIs(t, err, bufio.ErrTooLong)
}
