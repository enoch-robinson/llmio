package privacy

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/atopos31/llmio/consts"
	"github.com/tidwall/gjson"
)

type Failure struct {
	Status int
	Code   string
}

func (e *Failure) Error() string { return e.Code }

var (
	Invalid     = &Failure{400, "privacy_invalid"}
	Opaque      = &Failure{422, "privacy_uninspectable"}
	Limit       = &Failure{413, "privacy_limit"}
	Unavailable = &Failure{503, "privacy_unavailable"}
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

const (
	MaxBodyBytes        = 32 << 20
	maxAnalysisFindings = 100
	maxScanHits         = 4096
)

type analyzer struct {
	ctx         context.Context
	result      Analysis
	field, hits int
}

func Analyze(ctx context.Context, input []byte) (Analysis, error) {
	if ctx.Err() != nil {
		return Analysis{}, Unavailable
	}
	if len(input) > MaxBodyBytes {
		return Analysis{}, Limit
	}
	if !utf8.Valid(input) || !gjson.ValidBytes(input) {
		return Analysis{}, Invalid
	}
	root := gjson.ParseBytes(input)
	if !root.IsObject() {
		return Analysis{}, Invalid
	}
	a := analyzer{ctx: ctx, result: Analysis{DetectorVersion: consts.Version, Findings: []Finding{}}}
	d := document{analyzer: &a}
	if err := d.walk(root, "", "", 0, false); err != nil {
		return Analysis{}, err
	}
	if ctx.Err() != nil {
		return Analysis{}, Unavailable
	}
	return a.result, nil
}

type textBlock struct{ start, end, index int }

func (a *analyzer) scan(text, key, path string, blocks []textBlock) error {
	if a.ctx.Err() != nil {
		return Unavailable
	}
	a.field++
	type span struct {
		kind       string
		start, end int
	}
	var seen map[span]bool
	type group struct{ kind, rule, path, value string }
	var groups map[group]int
	emit := func(kind, rule string, start, end int) {
		m := span{kind, start, end}
		if a.hits > maxScanHits || seen[m] {
			return
		}
		if seen == nil {
			seen = make(map[span]bool)
		}
		seen[m] = true
		a.hits++
		if a.hits > maxScanHits {
			return
		}
		location, offset := path, start
		if len(blocks) > 0 {
			i := sort.Search(len(blocks), func(i int) bool { return blocks[i].end > start })
			block := blocks[i]
			location += "/" + strconv.Itoa(block.index) + "/text"
			offset -= block.start
			if end > block.end {
				location += "…"
			}
		}
		g := group{kind, rule, location, text[start:end]}
		if i, ok := groups[g]; ok {
			a.result.Findings[i].Count++
			return
		}
		if len(a.result.Findings) == maxAnalysisFindings {
			a.result.Omitted++
			return
		}
		if groups == nil {
			groups = make(map[group]int)
		}
		groups[g] = len(a.result.Findings)
		a.result.Findings = append(a.result.Findings, Finding{kind, rule, location, a.field, offset, 1})
	}
	p := credentialParser{emit: emit}
	p.credentials(text, key)
	if strings.Contains(text, "=") && strings.ContainsAny(text, "\"'`") {
		p.code(text)
	}
	parseMailboxes(text, emit)
	if a.hits > maxScanHits {
		return Limit
	}
	return nil
}
