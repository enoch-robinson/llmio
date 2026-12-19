// Offline probe. Only return byte spans and metrics, never text or tag values.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"

	"github.com/atopos31/llmio/privacy"
	"github.com/tidwall/gjson"
)

type result struct {
	Rejected string
	Spans    [][2]int
	Rebuilt  bool
	Restored bool
	Bytes    int
	LCP      int
}

var tag = regexp.MustCompile(`\[\[lp1:[^]]+\]\]`)

func check(err error, stage string) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "probe failed:", stage)
		os.Exit(1)
	}
}

func echo(p *privacy.Plan, text []byte) string {
	q, err := json.Marshal(string(text))
	check(err, "marshal")
	body, err := p.Restore([]byte(`{"choices":[{"message":{"content":` + string(q) + `}}]}`))
	check(err, "Restore")
	return gjson.GetBytes(body, "choices.0.message.content").Str
}

func inspect(p *privacy.Plan, raw string, previous []byte) (result, []byte) {
	ctx := context.Background()
	out, err := p.Inspect(ctx, []byte(raw))
	if err != nil {
		return result{Rejected: "Inspect"}, nil
	}
	out, err = p.Recheck(ctx, out, "", 1, "m")
	if err != nil {
		return result{Rejected: "Recheck"}, nil
	}
	if !json.Valid(out) {
		return result{Rejected: "invalid JSON"}, nil
	}
	p.Activate(out)
	r := result{Bytes: len(out), Restored: echo(p, out) == raw}
	for r.LCP < min(len(previous), len(out)) && previous[r.LCP] == out[r.LCP] {
		r.LCP++
	}
	// Restore each tag independently to locate it in the original UTF-8 request.
	var rebuilt bytes.Buffer
	last := 0
	for _, m := range tag.FindAllIndex(out, -1) {
		rebuilt.Write(out[last:m[0]])
		start := rebuilt.Len()
		rebuilt.WriteString(echo(p, out[m[0]:m[1]]))
		r.Spans = append(r.Spans, [2]int{start, rebuilt.Len()})
		last = m[1]
	}
	rebuilt.Write(out[last:])
	r.Rebuilt = rebuilt.String() == raw
	return r, out
}

func main() {
	var input struct {
		Config privacy.Config
		Cases  []string
	}
	d := json.NewDecoder(os.Stdin)
	d.DisallowUnknownFields()
	check(d.Decode(&input), "decode")
	e, err := privacy.Compile(input.Config, 1)
	check(err, "Compile")
	enc := json.NewEncoder(os.Stdout)
	var previous []byte
	for _, raw := range input.Cases {
		row, out := inspect(e.Match(1, "m"), raw, previous)
		check(enc.Encode(row), "encode")
		previous = out
	}
}
