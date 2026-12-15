package privacy

import "strings"

// A set bit means "run the original rule", never a policy decision.
// Keep all 256 rule positions, including duplicates and suffix matches.
type ruleBits [4]uint64

func (b *ruleBits) add(i int)     { b[i/64] |= 1 << (i % 64) }
func (b ruleBits) has(i int) bool { return b[i/64]&(1<<(i%64)) != 0 }

type dictionary struct {
	classes [256]uint16
	stride  int
	next    []uint16
	outputs []ruleBits
	always  ruleBits
}

// Limit each necessary prefix to 32 bytes. Across the entire configuration
// there are at most 256*32 edges. Unused bytes share the root transition.
func buildDictionary(rules []compiledRule) *dictionary {
	const minRules, maxPrefix = 16, 32
	if len(rules) < minRules {
		return nil
	}
	var d dictionary
	size, indexed := 1, 0
	for i, r := range rules {
		if r.prefix == "" {
			d.always.add(i)
			continue
		}
		indexed++
		size += min(len(r.prefix), maxPrefix)
		for j := range min(len(r.prefix), maxPrefix) {
			c := r.prefix[j]
			if d.classes[c] == 0 {
				d.stride++
				d.classes[c] = uint16(d.stride)
			}
		}
	}
	if indexed < minRules {
		return nil
	}
	d.stride++
	d.next = make([]uint16, d.stride*size)
	d.outputs = make([]ruleBits, 1, size)
	for i, r := range rules {
		if r.prefix == "" {
			continue
		}
		state := 0
		for j := range min(len(r.prefix), maxPrefix) {
			edge := state*d.stride + int(d.classes[r.prefix[j]])
			if d.next[edge] == 0 {
				d.next[edge] = uint16(len(d.outputs))
				d.outputs = append(d.outputs, ruleBits{})
			}
			state = int(d.next[edge])
		}
		d.outputs[state].add(i)
	}
	// Breadth first: complete missing transitions and inherit the outputs
	// of the longest suffix that is also a trie prefix (Aho-Corasick).
	fail := make([]int, len(d.outputs))
	queue := make([]int, 1, len(d.outputs))
	for head := 0; head < len(queue); head++ {
		state := queue[head]
		for c := 1; c < d.stride; c++ {
			edge := state*d.stride + c
			child := int(d.next[edge])
			suffix := d.next[fail[state]*d.stride+c]
			if child == 0 {
				d.next[edge] = suffix
				continue
			}
			queue = append(queue, child)
			if state == 0 {
				continue
			}
			fail[child] = int(suffix)
			for k, v := range d.outputs[suffix] {
				d.outputs[child][k] |= v
			}
		}
	}
	return &d
}

func (d *dictionary) candidates(text string) ruleBits {
	bits := d.always
	state := 0
	for i := 0; i < len(text); i++ {
		state = int(d.next[state*d.stride+int(d.classes[text[i]])])
		if state != 0 {
			for k, v := range d.outputs[state] {
				bits[k] |= v
			}
		}
	}
	return bits
}

// LiteralPrefix only returns exact bytes required at the start of any
// match. Folded patterns without such a prefix always run in full.
func (r compiledRule) possible(text string) bool {
	return r.re == nil || r.prefix == "" || strings.Contains(text, r.prefix)
}
