package redact

import (
	"bufio"
	"errors"
	"io"

	"github.com/replicatedhq/troubleshoot/pkg/constants"
)

// LineReader reads lines from an io.Reader while tracking whether each line
// ended with a newline character. This is essential for preserving the exact
// structure of input files during redaction - binary files and text files
// without trailing newlines should not have newlines added to them.
//
// Unlike bufio.Scanner which strips newlines and requires the caller to add
// them back, LineReader explicitly tracks the presence of newlines so callers
// can conditionally restore them only when they were originally present.
type LineReader struct {
	reader *bufio.Reader
}

// ReadSlice uses ErrBufferFull for long lines and also forwards errors from
// its source. Keep the two distinct even when a failing read fills the buffer.
var errSourceBufferFull = errors.New("line reader source buffer full")

type lineSource struct{ io.Reader }

func (s lineSource) Read(p []byte) (int, error) {
	n, err := s.Reader.Read(p)
	if err == bufio.ErrBufferFull {
		return n, errSourceBufferFull
	}
	return n, err
}

// NewLineReader creates a new LineReader that reads from the given io.Reader.
// Reads are buffered, including lines longer than the underlying buffer.
func NewLineReader(r io.Reader) *LineReader {
	return &LineReader{
		reader: bufio.NewReaderSize(lineSource{r}, 64*1024),
	}
}

// ReadLine reads the next line from the reader and returns:
//   - line content (without the newline character if present)
//   - whether the line ended with a newline (\n)
//   - any error encountered
//
// Return values:
//   - (content, true, nil)      - line ended with \n, more content may follow
//   - (content, false, io.EOF)  - last line without \n (file doesn't end with newline)
//   - (nil, false, io.EOF)      - reached EOF with no content (empty file or end of file)
//   - (content, false, error)   - encountered a non-EOF error
//
// The function respects constants.SCANNER_MAX_SIZE and returns an error if a single
// line exceeds this limit. This prevents memory exhaustion on files with extremely
// long lines or binary files without newlines that are larger than the limit.
//
// Example usage:
//
//	lr := NewLineReader(input)
//	for {
//	    line, hadNewline, err := lr.ReadLine()
//	    if err == io.EOF && len(line) == 0 {
//	        break // End of file, no more content
//	    }
//
//	    // Process line...
//	    fmt.Print(string(line))
//	    if hadNewline {
//	        fmt.Print("\n")
//	    }
//
//	    if err == io.EOF {
//	        break // Last line processed
//	    }
//	    if err != nil {
//	        return err
//	    }
//	}
func (lr *LineReader) ReadLine() ([]byte, bool, error) {
	return lr.readLine([]byte{})
}

// readLine allows the pipeline to reuse its previous line. ReadLine callers
// still own the returned bytes, even after the next call.
func (lr *LineReader) readLine(line []byte) ([]byte, bool, error) {
	for {
		part, err := lr.reader.ReadSlice('\n')
		if err == nil {
			part = part[:len(part)-1] // Retain any preceding carriage return.
		}
		if len(line)+len(part) > constants.SCANNER_MAX_SIZE {
			return nil, false, bufio.ErrTooLong
		}
		line = append(line, part...)
		if err == bufio.ErrBufferFull {
			continue
		}
		if err == errSourceBufferFull {
			return line, false, bufio.ErrBufferFull
		}
		if err == io.EOF && len(line) == 0 {
			return nil, false, io.EOF
		}
		return line, err == nil, err
	}
}
