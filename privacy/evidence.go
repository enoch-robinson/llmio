package privacy

// These bits describe coextensive detections only. Authorization and the
// emitted tag always use Kind, never the set of contributing detectors.
type credentialSet uint8

var credentialClasses = [...]string{"API_KEY", "SECRET", "TOKEN", "PRIVATE_KEY", "DB_PASSWORD", "PASSWORD"}

func credentialClass(kind string) credentialSet {
	for i, name := range credentialClasses {
		if kind == name {
			return 1 << i
		}
	}
	return 0
}

// A conflicting category permanently removes single-kind tool authority.
// Exact credential counts are tracked separately from this decision.
func mergeKind(a, b string) string {
	if a != b {
		return "MIXED"
	}
	return a
}

// Zero is sticky: an unrelated detector or non-identical boundary cannot
// become an exact credential by merging another hit later.
func (a credentialSet) combine(b credentialSet) credentialSet {
	if a == 0 || b == 0 {
		return 0
	}
	return a | b
}

// MaskedCredentialCounts counts distinct masked values per exact category
// for preview. A single value can contribute to more than one category.
func (p *Plan) MaskedCredentialCounts() map[string]int {
	counts := map[string]int{}
	for _, value := range p.values {
		for i, name := range credentialClasses {
			if value.exact&(1<<i) != 0 {
				counts[name]++
			}
		}
	}
	return counts
}
