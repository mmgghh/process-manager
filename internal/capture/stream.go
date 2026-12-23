package capture

import (
	"bufio"
	"io"
)

// BoundedLineReader reads LF-delimited lines while enforcing line length,
// total output bytes, and record count limits. It never buffers more than the
// configured line limit and returns a typed sentinel error on overflow.
type BoundedLineReader struct {
	r      *bufio.Reader
	limits Limits
	total  int64
	lines  uint64
	done   error
}

// NewBoundedLineReader wraps r with limits. Zero limit fields use defaults.
func NewBoundedLineReader(r io.Reader, limits Limits) *BoundedLineReader {
	l := limits.Normalize()
	return &BoundedLineReader{
		r:      bufio.NewReaderSize(r, l.MaxLineBytes+1),
		limits: l,
	}
}

// Limits returns the normalized limits in effect.
func (b *BoundedLineReader) Limits() Limits { return b.limits }

// TotalBytes returns the number of raw bytes consumed by ReadLine.
func (b *BoundedLineReader) TotalBytes() int64 { return b.total }

// Lines returns the number of lines returned (including blank lines).
func (b *BoundedLineReader) Lines() uint64 { return b.lines }

// ReadLine returns one line without its trailing LF or CR. It returns io.EOF
// after the final line. Oversized lines, output bytes, or record counts return
// ErrLineTooLong, ErrOutputLimit, or ErrRecordLimit and stop the reader.
func (b *BoundedLineReader) ReadLine() ([]byte, error) {
	if b.done != nil {
		return nil, b.done
	}
	if b.lines >= b.limits.MaxRecords {
		b.done = ErrRecordLimit
		return nil, b.done
	}
	var line []byte
	for {
		frag, err := b.r.ReadSlice('\n')
		if len(frag) > 0 {
			if len(line)+len(frag) > b.limits.MaxLineBytes+1 {
				b.done = ErrLineTooLong
				return nil, b.done
			}
			b.total += int64(len(frag))
			if b.total > b.limits.MaxOutputByte {
				b.done = ErrOutputLimit
				return nil, b.done
			}
			line = append(line, frag...)
		}
		if err == bufio.ErrBufferFull {
			b.done = ErrLineTooLong
			return nil, b.done
		}
		if err != nil {
			if err == io.EOF {
				if len(line) == 0 {
					b.done = io.EOF
					return nil, io.EOF
				}
				b.lines++
				return trimLineEnding(line), nil
			}
			b.done = err
			return nil, err
		}
		// Found '\n'. The byte budget includes the newline; the logical line
		// limit excludes it, so compare after trimming b.total adjustment.
		if len(line) > b.limits.MaxLineBytes+1 {
			b.done = ErrLineTooLong
			return nil, b.done
		}
		if len(line) > 0 && line[len(line)-1] == '\n' {
			if len(line)-1 > b.limits.MaxLineBytes {
				b.done = ErrLineTooLong
				return nil, b.done
			}
		}
		b.lines++
		return trimLineEnding(line), nil
	}
}

func trimLineEnding(line []byte) []byte {
	if len(line) > 0 && line[len(line)-1] == '\n' {
		line = line[:len(line)-1]
	}
	if len(line) > 0 && line[len(line)-1] == '\r' {
		line = line[:len(line)-1]
	}
	out := make([]byte, len(line))
	copy(out, line)
	return out
}
