package privacy

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

var plainTagRE = regexp.MustCompile(regexp.QuoteMeta(Prefix) + `[^]]*]]`)

func normalizePlainTags(p *Plan, raw []byte) string {
	return plainTagRE.ReplaceAllStringFunc(string(raw), func(tag string) string {
		if v, ok := p.values[tag]; ok {
			return fmt.Sprintf("[%s:%s]", v.Kind, v.Value)
		}
		return tag
	})
}

func plainRead(t *testing.T, r io.Reader) []byte {
	t.Helper()
	b, err := io.ReadAll(r)
	requireNoError(t, err)
	return b
}

func TestPlainOverlappingCopies(t *testing.T) {
	const model = `"model":"alias",`
	cases := []struct {
		name, fields, want string
		concat, kind       string
		exact              credentialSet
		masked             int
		counts, creds      map[string]int
	}{
		{name: "copy_after", fields: `"content":"password='abcdefg'; password='efgijkl'","instructions":"abcdefgijkl"`,
			want: `"content":"password='[SECRET:abcdefg]'; password='[SECRET:efgijkl]'","instructions":"[MIXED:abcdefgijkl]"`, concat: "abcdefgijkl", kind: "MIXED", masked: 3},
		{name: "copy_before", fields: `"content":"abcdefgijkl","instructions":"password='abcdefg'; password='efgijkl'"`,
			want: `"content":"[MIXED:abcdefgijkl]","instructions":"password='[SECRET:abcdefg]'; password='[SECRET:efgijkl]'"`, concat: "abcdefgijkl", kind: "MIXED", masked: 3},
		{name: "reversed_hits", fields: `"content":"password='efgijkl'; password='abcdefg'","instructions":"abcdefgijkl"`,
			want: `"content":"password='[SECRET:efgijkl]'; password='[SECRET:abcdefg]'","instructions":"[MIXED:abcdefgijkl]"`, concat: "abcdefgijkl", kind: "MIXED", masked: 3},
		{name: "contained_copy", fields: `"content":"password='abcdefg'; password='bcdef'","instructions":"abcdefg"`,
			want: `"content":"password='[SECRET:abcdefg]'; password='[SECRET:bcdef]'","instructions":"[SECRET:abcdefg]"`, concat: "abcdefg", exact: credentialClass("SECRET"), masked: 3},
		{name: "adjacent_not_merged", fields: `"content":"password='abcdefg'; password='efgijkl'","instructions":"abcdefgefgijkl"`,
			want: `"content":"password='[SECRET:abcdefg]'; password='[SECRET:efgijkl]'","instructions":"[SECRET:abcdefg][SECRET:efgijkl]"`, concat: "efgijkl", exact: credentialClass("SECRET"), masked: 4},
		{name: "multiple_copies", fields: `"content":"password='abcdefg'; password='efgijkl'","instructions":"abcdefgijkl x abcdefgijkl"`,
			want: `"content":"password='[SECRET:abcdefg]'; password='[SECRET:efgijkl]'","instructions":"[MIXED:abcdefgijkl] x [MIXED:abcdefgijkl]"`, concat: "abcdefgijkl", kind: "MIXED", masked: 4},
		{name: "cross_class_overlap", fields: `"content":"https://u:abcdefg@localhost?secret=efgijkl","instructions":"abcdefgijkl"`,
			want: `"content":"https://u:[PASSWORD:abcdefg]@localhost?secret=[SECRET:efgijkl]","instructions":"[MIXED:abcdefgijkl]"`, concat: "abcdefgijkl", kind: "MIXED", masked: 3, counts: map[string]int{"PASSWORD": 1, "SECRET": 1}, creds: map[string]int{"PASSWORD": 1, "SECRET": 1}},
		{name: "self_overlap", fields: `"content":"password='abcabc'","instructions":"abcabcabc"`,
			want: `"content":"password='[SECRET:abcabc]'","instructions":"[MIXED:abcabcabc]"`, concat: "abcabcabc", kind: "MIXED", masked: 2, counts: map[string]int{"SECRET": 1}, creds: map[string]int{"SECRET": 1}},
		{name: "self_overlap_after_mask", fields: `"content":"password='0#0#'","instructions":"https://test.invalid?password=abc0#0#0#"`,
			want: `"content":"password='[SECRET:0#0#]'","instructions":"https://test.invalid?password=[PASSWORD:abc0]#[SECRET:0#0#]"`, concat: "0#0#", exact: credentialClass("SECRET"), masked: 3, counts: map[string]int{"PASSWORD": 1, "SECRET": 1}, creds: map[string]int{"SECRET": 1, "PASSWORD": 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{` + model + tc.fields + `}`
			want := `{` + model + tc.want + `}`
			wantReplay := strings.Replace(want, `"model":"alias"`, `"model":"provider-model"`, 1)
			kind, counts, creds := tc.kind, tc.counts, tc.creds
			if kind == "" {
				kind = "SECRET"
			}
			if counts == nil {
				counts = map[string]int{"SECRET": 2}
			}
			if creds == nil {
				creds = map[string]int{"SECRET": 2}
			}
			cfg := policy()
			inspect := func(scoped bool) *Plan {
				p := engineFor(t, cfg).Match(1, "m")
				p.scoped = scoped
				out, err := p.Inspect(t.Context(), []byte(raw))
				requireNoError(t, err)
				if got := normalizePlainTags(p, out); got != want {
					t.Fatalf("inspect scoped=%v:\n got %s\nwant %s", scoped, got, want)
				}
				return p
			}
			plain, general := inspect(false), inspect(true)
			if !maps.Equal(plain.Counts, general.Counts) ||
				!maps.Equal(plain.MaskedCredentialCounts(), general.MaskedCredentialCounts()) ||
				plain.Masked != general.Masked {
				t.Fatalf("plain/general metadata differ: %v/%v/%d vs %v/%v/%d",
					plain.Counts, plain.MaskedCredentialCounts(), plain.Masked,
					general.Counts, general.MaskedCredentialCounts(), general.Masked)
			}
			tag := plain.copies[tc.concat].tag
			s := plain.values[tag]
			if tag == "" || s.Kind != kind || s.exact != tc.exact || s.Value != tc.concat ||
				plain.Masked != tc.masked || !maps.Equal(plain.Counts, counts) ||
				!maps.Equal(plain.MaskedCredentialCounts(), creds) {
				t.Fatalf("secret=%+v masked=%d counts=%v creds=%v", s, plain.Masked,
					plain.Counts, plain.MaskedCredentialCounts())
			}
			prepare := func(t *testing.T, scoped bool) {
				p := engineFor(t, cfg).Match(1, "m")
				p.scoped = scoped
				body, err := p.Prepare(t.Context(), []byte(raw))
				requireNoError(t, err)
				prepared, err := body.Bytes()
				requireNoError(t, err)
				if got := normalizePlainTags(p, prepared); got != want {
					t.Fatalf("prepare:\n got %s\nwant %s", got, want)
				}
				req := new(http.Request)
				requireNoError(t, body.Replay(req, "provider-model"))
				got := plainRead(t, req.Body)
				again, err := req.GetBody()
				requireNoError(t, err)
				second := plainRead(t, again)
				if !bytes.Equal(got, second) || int64(len(got)) != req.ContentLength {
					t.Fatalf("replay copy: %q vs %q len=%d", got, second, req.ContentLength)
				}
				if got := normalizePlainTags(p, got); got != wantReplay {
					t.Fatalf("replay:\n got %s\nwant %s", got, wantReplay)
				}
			}
			t.Run("plain", func(t *testing.T) { prepare(t, false) })
			t.Run("general", func(t *testing.T) { prepare(t, true) })
		})
	}
}

func TestKnownOverlapLimits(t *testing.T) {
	text := strings.Repeat("a", 4096)
	v := strings.Repeat("a", 1024)
	newScanner := func() *scanner {
		return &scanner{plan: &Plan{values: map[string]secret{"tag": {Kind: "SECRET"}}}}
	}
	rule := copyRule{tag: "tag"}
	s := newScanner()
	s.plan.work = 256<<20 - len(text) - 100
	if err := s.known(text, v, rule); err != Limit {
		t.Fatalf("rescan budget: %v", err)
	}
	s = newScanner()
	if err := s.known(strings.Repeat("a", 4097), "a", rule); err != Limit {
		t.Fatalf("hit cap: %v", err)
	}
	s = newScanner()
	if err := s.known(strings.Repeat("a", 4096), "a", rule); err != nil || len(s.hits) != 4096 {
		t.Fatalf("boundary: err=%v hits=%d", err, len(s.hits))
	}
}

func TestPropagatedOverlapToolAuthorization(t *testing.T) {
	cfg := policy()
	cfg.Tools = []Permission{{Tool: "send", Path: "/address", Kind: "SECRET"}}
	raw := `{"model":"alias","content":"password='abcdefg'; password='efgijkl'","instructions":"abcdefgijkl"}`
	p := engineFor(t, cfg).Match(1, "m")
	body, err := p.Prepare(t.Context(), []byte(raw))
	requireNoError(t, err)
	if _, err := body.Bytes(); err != nil {
		t.Fatal(err)
	}
	p.ActivatePrepared()
	concat, original := p.copies["abcdefgijkl"].tag, p.copies["abcdefg"].tag
	if concat == "" || original == "" || p.values[concat].Kind != "MIXED" ||
		!p.AllowsTool("send", "/address", "SECRET") || p.AllowsTool("send", "/address", "MIXED") {
		t.Fatalf("authorization setup: concat=%q original=%q values=%v", concat, original, p.values)
	}
	resp := fmt.Sprintf(`{"choices":[{"message":{"tool_calls":[`+
		`{"index":0,"id":"call-0","function":{"name":"send","arguments":%q}},`+
		`{"index":1,"id":"call-1","function":{"name":"send","arguments":%q}}]}}]}`,
		`{"address":"`+concat+`"}`, `{"address":"`+original+`"}`)
	restored, err := p.Restore([]byte(resp))
	requireNoError(t, err)
	first := gjson.GetBytes(restored, "choices.0.message.tool_calls.0.function.arguments").Str
	second := gjson.GetBytes(restored, "choices.0.message.tool_calls.1.function.arguments").Str
	if first != `{"address":"`+concat+`"}` || second != `{"address":"abcdefg"}` {
		t.Fatalf("restored args: concat=%q original=%q", first, second)
	}
}
