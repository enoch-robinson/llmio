package privacy

import "math/bits"

// Scores are additive evidence, not probabilities. Only supplemental
// detectors use the threshold: they never veto an existing match.
type evidence uint8

const (
	formatEvidence evidence = 1 << iota
	labelEvidence
	deliveryEvidence
	unitEvidence
	checksumEvidence
	entropyEvidence
	variationEvidence
	contextEvidence
)
const evidenceThreshold = 4

func (e evidence) score() int {
	// Format, explicit label and checksum each carry two points.
	return bits.OnesCount8(uint8(e)) + bits.OnesCount8(uint8(e&(formatEvidence|labelEvidence|checksumEvidence)))
}

func (e evidence) reasons() []string {
	var result []string
	for i, code := range [...]string{"format", "label", "delivery", "unit", "checksum", "entropy", "variation", "credential_context"} {
		if e&(1<<i) != 0 {
			result = append(result, code)
		}
	}
	return result
}

// Only fixed reason codes and the score are exposed in the masked audit.
func (s *scanner) assess(p *compiled, text, kind, rule string, start, end int, why evidence) {
	if why.score() < evidenceThreshold {
		return
	}
	previous := s.auditRule
	s.auditRule = rule
	s.hitWithEvidence(p, text, kind, start, end, why)
	s.auditRule = previous
}
