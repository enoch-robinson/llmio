package privacy

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func BenchmarkBulkBindings(b *testing.B) {
	ps := make([]Policy, 64)
	for i := range ps {
		ps[i] = Policy{Name: fmt.Sprint(i), Mode: "enforce", Secrets: true}
		for j := range 1024 {
			ps[i].Bind.Keys = append(ps[i].Bind.Keys, uint(1+i*1024+j))
		}
	}
	e := engineFor(b, ps...)
	b.ReportAllocs()
	for b.Loop() {
		p := e.MatchRequest(65536, "m")
		if p == nil || len(p.policies) != 1 {
			b.Fatal("match")
		}
	}
}

func BenchmarkDenseCopies(b *testing.B) {
	e := engineFor(b, policy())
	for _, n := range []int{16, 2048, 4096} {
		raw := []byte(`{"model":"m","content":"` + strings.Repeat("me@example.org ", n) + `"}`)
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				p := e.Match(1, "m")
				_, err := p.Prepare(context.Background(), raw)
				if err != nil || p.Masked != n {
					b.Fatal(p.Masked, err)
				}
			}
		})
	}
}

func TestPolicyMaskOrderAndIsolation(t *testing.T) {
	ps := make([]Policy, 64)
	for i := range ps {
		p := policy()
		p.Name = fmt.Sprint(i)
		if i%2 == 0 {
			p.Bind.Keys = []uint{uint(i + 1), 17, 17}
		}
		if i%3 == 0 {
			p.Bind.Models = []string{"m"}
		}
		if i%5 == 0 {
			p.Bind.Providers = []uint{1}
		}
		if i%7 == 0 {
			p.Bind.Associations = []uint{2}
		}
		ps[i] = p
	}
	e := engineFor(t, ps...)
	for _, key := range []uint{1, 17, 23, 101} {
		for _, model := range []string{"m", "n"} {
			for _, provider := range []uint{1, 3} {
				for _, link := range []uint{2, 7} {
					var base, conditional []string
					for _, p := range ps {
						b := p.Bind
						if len(b.Keys) > 0 && !slices.Contains(b.Keys, key) || len(b.Models) > 0 && !slices.Contains(b.Models, model) {
							continue
						}
						if !b.routeScoped() {
							base = append(base, p.Name)
						} else if b.matchesRoute(provider, link) {
							conditional = append(conditional, p.Name)
						}
					}
					if !slices.Equal(e.Match(key, model).Sources(), base) {
						t.Fatal("base mismatch")
					}
					got := e.MatchRequest(key, model).ForRoute(provider, link).Sources()
					if !slices.Equal(got, append(base, conditional...)) {
						t.Fatal(key, model, provider, link, got)
					}
					var c Coverage
					e.AddRoute(&c, "auth_key_ids", key, model, provider, link)
					if c.Enforce != 1 || !c.Shared {
						t.Fatal(c)
					}
				}
			}
		}
	}
}

func TestDenseCopiesKeepContextAndBoundaries(t *testing.T) {
	e := engineFor(t, policy())
	for _, n := range []int{2, 127, 4096} {
		p := e.Match(1, "m")
		raw := []byte(`{"model":"m","content":"` + strings.Repeat("x@example.org ", n) + `"}`)
		body, err := p.Prepare(context.Background(), raw)
		if err != nil {
			t.Fatal(err)
		}
		masked, err := body.Bytes()
		if err != nil || p.Counts["EMAIL"] != n || strings.Count(string(masked), Prefix) != n || strings.Contains(string(masked), "x@example.org") {
			t.Fatal(n, err)
		}
	}
	p := e.Match(1, "m")
	raw := `{"model":"m","messages":[{"content":"Alpha7!xyz me@internal me@example.org"},{"密码":"Alpha7!xyz","content":"me@example.org me@internal"}]}`
	out := string(inspect(t, p, raw))
	if strings.Contains(out, "Alpha7!xyz") || strings.Contains(out, "me@example.org") || strings.Count(out, "me@internal") != 2 || p.Masked != 4 {
		t.Fatal("context or propagation changed")
	}
}
