package privacy

import (
	"math/bits"
	"strings"
)

// Only fold U+FF01..U+FF5E. Each changed character is exactly 3 UTF-8
// bytes in the original and 1 in the auxiliary view. A bitmap per 64
// output bytes maps both endpoints without retaining a per-byte int.
type widthBlock struct {
	mask  uint64
	extra int
}
type widthView struct {
	raw, text string
	blocks    []widthBlock
}

func foldWidth(text string) *widthView {
	if strings.IndexByte(text, 0xef) < 0 {
		return nil
	}
	var out strings.Builder
	var blocks []widthBlock
	start := 0
	for i, c := range text {
		if c < 0xff01 || c > 0xff5e {
			continue
		}
		if start == 0 {
			out.Grow(len(text))
			blocks = make([]widthBlock, 0, (len(text)+63)/64)
		}
		out.WriteString(text[start:i])
		pos := out.Len()
		for len(blocks) <= pos/64 {
			blocks = append(blocks, widthBlock{extra: i - pos})
		}
		blocks[pos/64].mask |= 1 << (pos % 64)
		out.WriteByte(byte(c - 0xfee0))
		start = i + 3
	}
	if start == 0 {
		return nil
	}
	out.WriteString(text[start:])
	return &widthView{raw: text, text: out.String(), blocks: blocks}
}

func (v *widthView) offset(i int) int {
	if i/64 >= len(v.blocks) {
		return i + len(v.raw) - len(v.text)
	}
	b := v.blocks[i/64]
	return i + b.extra + 2*bits.OnesCount64(b.mask&((uint64(1)<<(i%64))-1))
}

// Keep all original matches, including their rule multiplicity. Additional
// evidence from the width view cannot replace an earlier policy decision.
type widthMatches struct {
	view *widthView
	seen map[match]bool
}
