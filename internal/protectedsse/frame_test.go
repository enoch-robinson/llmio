package protectedsse

import (
	"bufio"
	"bytes"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

func TestFrameBoundaries(t *testing.T) {
	const input = "x\n:y\r\n\rdata:a\r\r\n\nevent:b\r\ndata:c\n\r"
	want := []string{"x\n:y\r\n\r", "data:a\r\r\n", "\n", "event:b\r\ndata:c\n\r"}
	for width := 1; width <= len(input); width++ {
		var f Framer
		var frames []string
		start, pos := 0, 0
		for chunk := range slices.Chunk([]byte(input), width) {
			for len(chunk) > 0 {
				n, complete := f.Next(chunk, false)
				if n == 0 && !complete {
					t.Fatal("no progress")
				}
				pos += n
				chunk = chunk[n:]
				if f.AtBoundary() {
					frames = append(frames, input[start:pos])
					start = pos
				}
			}
		}
		if _, complete := f.Next(nil, true); complete && f.AtBoundary() {
			frames = append(frames, input[start:])
		}
		if !slices.Equal(frames, want) {
			t.Fatalf("width %d: %q", width, frames)
		}
	}

	var f Framer
	s := bufio.NewScanner(iotest.OneByteReader(strings.NewReader(input)))
	s.Split(f.ScanLine)
	var lines []string
	for s.Scan() {
		if f.AtBoundary() != (len(s.Bytes()) == 0) {
			t.Fatalf("wrong boundary at %q", s.Bytes())
		}
		lines = append(lines, s.Text())
	}
	if s.Err() != nil || !slices.Equal(lines, []string{"x", ":y", "", "data:a", "", "", "event:b", "data:c", ""}) {
		t.Fatalf("lines %q: %v", lines, s.Err())
	}
}

func TestFrameBudgetIncludesBlankLine(t *testing.T) {
	for _, extra := range []int{0, 1} {
		var f Framer
		line := bytes.Repeat([]byte{'x'}, MaxFrame-4+extra)
		for _, chunk := range [][]byte{line, {'\r'}, {'\n'}, {'\r'}} {
			f.Next(chunk, false)
			if f.OverLimit() || f.AtBoundary() {
				t.Fatal("premature limit or boundary")
			}
		}
		f.Next([]byte{'\n'}, false)
		if f.OverLimit() != (extra == 1) || f.AtBoundary() != (extra == 0) {
			t.Fatalf("extra %d: %+v", extra, f)
		}
	}
}
