package privacy

import (
	"context"

	"github.com/atopos31/llmio/consts"
)

type Finding struct {
	Kind       string `json:"kind"`
	Rule       string `json:"rule"`
	Path       string `json:"path"`
	FieldIndex int    `json:"field_index"`
	Offset     int    `json:"offset"`
	Count      int    `json:"count"`
}

type Analysis struct {
	DetectorVersion string    `json:"detector_version"`
	Partial         bool      `json:"partial"`
	Omitted         int       `json:"omitted"`
	Findings        []Finding `json:"findings"`
}

const maxAnalysisFindings = 100

type analysisCollector struct {
	Analysis
	values []string
}

func Analyze(ctx context.Context, input []byte) (Analysis, error) {
	if ctx.Err() != nil {
		return Analysis{}, Unavailable
	}
	result := analysisCollector{Analysis: Analysis{DetectorVersion: consts.Version, Findings: []Finding{}}}
	s := scanner{ctx: ctx, plan: &Plan{focused: true, personal: true}, analysis: &result}
	if _, err := s.documentEdits(view(input), 0); err != nil {
		return Analysis{}, err
	}
	result.Partial = s.plan.Partial
	return result.Analysis, nil
}

func (s *scanner) collectFinding(text, kind, rule string, start, end int) error {
	if err := s.countHit(); err != nil {
		return err
	}
	a := s.analysis
	path, offset := s.matchLocation(start, end)
	value := text[start:end]
	for i := len(a.Findings) - 1; i >= 0 && a.Findings[i].FieldIndex == s.auditField; i-- {
		f := &a.Findings[i]
		if f.Kind == kind && f.Rule == rule && f.Path == path && a.values[i] == value {
			f.Count++
			return nil
		}
	}
	if len(a.Findings) == maxAnalysisFindings {
		a.Omitted++
		return nil
	}
	a.Findings = append(a.Findings, Finding{kind, rule, path, s.auditField, offset, 1})
	a.values = append(a.values, value)
	return nil
}
