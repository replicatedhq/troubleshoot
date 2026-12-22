package collect

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/replicatedhq/troubleshoot/pkg/redact"
	"github.com/stretchr/testify/require"
)

// Run each case in a fresh process to measure peak RSS independently, e.g.
//
//	go test -c -o /tmp/collect.test ./pkg/collect
//	/usr/bin/time -l /tmp/collect.test -test.run '^$' -test.bench '^BenchmarkRedactResult$/^1GB-1file$' -test.benchtime 1x -test.cpuprofile /tmp/redact.cpu
//
// Use time -v on Linux. The single-file cases need up to twice the input size
// on disk. Only redaction is timed, including replacement of the source files.
func BenchmarkRedactResult(b *testing.B) {
	for _, tc := range []struct {
		name   string
		blocks int
		files  int
	}{
		{"1GB-1file", 1000, 1},
		{"1GB-100files", 1000, 100},
		{"5GB-1file", 5000, 1},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.StopTimer()
			dir := b.TempDir()
			input, expected := benchmarkLogBlock()
			require.Len(b, input, 1_000_000)
			blocksPerFile := tc.blocks / tc.files
			want := sha256.New()
			for range blocksPerFile {
				want.Write(expected)
			}
			b.SetBytes(int64(len(input)) * int64(tc.blocks))
			b.ReportAllocs()
			b.Cleanup(redact.ResetRedactionList)
			for range b.N {
				redact.ResetRedactionList()
				result := NewResult()
				for i := range tc.files {
					name := fmt.Sprintf("app-%03d.log", i)
					f, err := os.Create(filepath.Join(dir, name))
					require.NoError(b, err)
					for range blocksPerFile {
						_, err = f.Write(input)
						require.NoError(b, err)
					}
					require.NoError(b, f.Close())
					result[name] = nil
				}

				b.StartTimer()
				err := RedactResult(dir, result, nil)
				b.StopTimer()
				require.NoError(b, err)

				report := redact.GetRedactionList()
				for name := range result {
					f, err := result.GetReader(dir, name)
					require.NoError(b, err)
					got := sha256.New()
					_, err = io.Copy(got, f)
					require.NoError(b, err)
					require.NoError(b, f.Close())
					require.Equal(b, want.Sum(nil), got.Sum(nil), name)
					require.Len(b, report.ByFile[name], 2*blocksPerFile, name)
				}
			}
		})
	}
}

// Repeat a deterministic 1 MB block with two redactions among plain text,
// JSON and connection logs. Include near misses that exercise the regexes.
func benchmarkLogBlock() ([]byte, []byte) {
	var block bytes.Buffer
	for i := range 4000 {
		line := fmt.Sprintf("2026-01-01T12:00:00Z INFO worker=%d request=%d GET /v1/items/%d status=200 duration=45ms service=web trace_id=%032x region=us-east-1 cluster=prod namespace=default", i%8, i, i%207, i)
		switch i % 8 {
		case 0, 1:
			line = fmt.Sprintf(`{"time":"2026-01-01T12:00:00Z","level":"INFO","name":"worker-%d","msg":"request complete","status":200,"url":"https://example.org/v1/items/%d","duration_ms":45,"trace_id":"%032x"}`, i%8, i, i)
		case 2:
			line += " client=ops@example.org; upstream=https://example.org"
		}
		switch i {
		case 100:
			line += " password=sample-password;"
		case 200:
			line = `  "name": "API_TOKEN",`
		case 201:
			line = `  "value": "sample-token"`
		}
		fmt.Fprintf(&block, "%-249s\n", line)
	}
	expected := bytes.ReplaceAll(block.Bytes(), []byte("sample-password"), []byte(redact.MASK_TEXT))
	expected = bytes.ReplaceAll(expected, []byte("sample-token"), []byte(redact.MASK_TEXT))
	return block.Bytes(), expected
}
