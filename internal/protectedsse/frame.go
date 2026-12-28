package protectedsse

import (
	"bufio"
	"bytes"
)

const MaxFrame = 1 << 20

type Framer struct {
	size      int
	partial   int
	pendingCR bool
}

func (f *Framer) AtBoundary() bool { return f.size == 0 }
func (f *Framer) OverLimit() bool  { return f.size > MaxFrame }

func CutLine(data []byte) (line, rest []byte) {
	i := bytes.IndexAny(data, "\r\n")
	if i < 0 {
		return data, nil
	}
	n := i + 1
	if data[i] == '\r' && n < len(data) && data[n] == '\n' {
		n++
	}
	return data[:n], data[n:]
}

func (f *Framer) Next(data []byte, eof bool) (int, bool) {
	var n int
	var blank bool
	if f.pendingCR {
		if len(data) == 0 && !eof {
			return 0, false
		}
		blank = f.partial == 1
		f.pendingCR = false
		if len(data) > 0 && data[0] == '\n' {
			n = 1
		}
	} else {
		line, rest := CutLine(data)
		n = len(line)
		f.pendingCR = rest != nil && len(rest) == 0 && line[n-1] == '\r' && !eof
		if rest == nil || f.pendingCR {
			f.size += n
			f.partial += n
			return n, false
		}
		blank = f.partial == 0 && (line[0] == '\r' || line[0] == '\n')
	}
	f.size += n
	if blank && !f.OverLimit() {
		f.size = 0
	}
	f.partial = 0
	return n, true
}

func (f *Framer) ScanLine(data []byte, eof bool) (int, []byte, error) {
	offset := f.partial
	n, complete := f.Next(data[offset:], eof)
	if !complete {
		if f.OverLimit() {
			return 0, nil, bufio.ErrTooLong
		}
		if eof {
			return 0, nil, bufio.ErrFinalToken
		}
		return 0, nil, nil
	}
	n += offset
	return n, bytes.TrimRight(data[:n], "\r\n"), nil
}
