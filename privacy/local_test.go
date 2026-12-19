package privacy

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

func localRPCCounter(t *testing.T) *atomic.Int64 {
	t.Helper()
	path := filepath.Join(t.TempDir(), "unix")
	sock, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LLMIO_PRIVACY_SOCKET", path)
	calls := new(atomic.Int64)
	server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		t.Errorf("unexpected detector path %q", r.URL.Path)
		http.NotFound(w, r)
	})}
	go server.Serve(sock)
	t.Cleanup(func() { server.Close() })
	return calls
}

func nerPolicy(name, mode string) Policy {
	cfg := policy()
	cfg.Name = name
	cfg.NER = mode
	return cfg
}

func wantRPCs(t *testing.T, calls *atomic.Int64, want int64, label string) {
	t.Helper()
	if got := calls.Load(); got != want {
		t.Fatalf("%s RPCs=%d, want %d", label, got, want)
	}
}

func TestPrivacyLocalNERPolicyReuse(t *testing.T) {
	t.Run("window-count", func(t *testing.T) {
		calls := localRPCCounter(t)
		raw := `{"text":"` + strings.Repeat("a", 1024+64*928) + `"}`
		p := engineFor(t, nerPolicy("one", "required")).Match(1, "m")
		_ = inspect(t, p, raw)
		wantRPCs(t, calls, 0, "single policy")
		ps := make([]Policy, 0, 4)
		for i := range 4 {
			ps = append(ps, nerPolicy(fmt.Sprintf("p%d", i), "required"))
		}
		p = engineFor(t, ps...).Match(1, "m")
		_ = inspect(t, p, raw)
		wantRPCs(t, calls, 0, "four policies")
	})

	t.Run("threshold-omit", func(t *testing.T) {
		calls := localRPCCounter(t)
		mask := nerPolicy("mask", "required")
		mask.Threshold = .8
		block := nerPolicy("block", "required")
		block.Threshold = .9
		block.Actions = map[string]Action{"PERSON": {Action: "block"}}
		omit := nerPolicy("omit", "required")
		omit.Threshold = .8
		omit.OmitNames = true
		p := engineFor(t, mask, block, omit).Match(1, "m")
		out := inspect(t, p, `{"text":"李明 me@example.org"}`)
		if !bytes.Contains(out, []byte("李明")) || bytes.Contains(out, []byte("@")) || p.Counts["PERSON"] != 0 || p.Counts["EMAIL"] != 3 || p.Partial {
			t.Fatalf("per-policy threshold/omit failed: %s counts=%+v", out, p.Counts)
		}
		wantRPCs(t, calls, 0, "threshold/omit")
	})

	t.Run("action-exception-audit", func(t *testing.T) {
		calls := localRPCCounter(t)
		mask := nerPolicy("mask", "required")
		warn := nerPolicy("warn", "required")
		warn.Actions = map[string]Action{"PERSON": {Action: "warn"}, "EMAIL": {Action: "warn"}}
		allow := nerPolicy("allow", "required")
		allow.Allow = map[string][]string{"PERSON": {"李明"}, "EMAIL": {"me@example.org"}}
		e, err := Compile(Config{Audit: AuditSettings{Level: "details"}, Policies: []Policy{mask, warn, allow}, RetentionDays: 30}, 1)
		if err != nil {
			t.Fatal(err)
		}
		p := e.Match(1, "m")
		out := inspect(t, p, `{"text":"李明 me@example.org"}`)
		if !bytes.Contains(out, []byte("李明")) || bytes.Contains(out, []byte("@")) || p.Counts["PERSON"] != 0 || p.Counts["EMAIL"] != 2 || p.Warned != 1 {
			t.Fatalf("per-policy action/exception failed: %s counts=%+v warned=%d", out, p.Counts, p.Warned)
		}
		wantRPCs(t, calls, 0, "action/exception")
		details, _ := p.AuditDetails(time.Now())
		if !strings.Contains(string(details), `"policy":"mask"`) || !strings.Contains(string(details), `"policy":"warn"`) || strings.Contains(string(details), `"policy":"allow"`) {
			t.Fatalf("per-policy audit failed: %s", details)
		}
	})

	t.Run("optional-and-required-no-retries", func(t *testing.T) {
		calls := localRPCCounter(t)
		p := engineFor(t, nerPolicy("optional", "optional"), nerPolicy("required", "required")).Match(1, "m")
		text := strings.Repeat("a", 1400) + "李明"
		out := inspect(t, p, `{"text":"`+text+`"}`)
		if !bytes.Contains(out, []byte(text)) || p.Partial || len(p.Counts) != 0 {
			t.Fatalf("legacy NER affected parsing: partial=%t counts=%+v", p.Partial, p.Counts)
		}
		wantRPCs(t, calls, 0, "optional failure retry")
	})

	t.Run("message-request-isolation", func(t *testing.T) {
		calls := localRPCCounter(t)
		e := engineFor(t, nerPolicy("a", "required"), nerPolicy("b", "required"))
		raw := `{"messages":[{"role":"user","content":"李明 me@example.org"},{"role":"user","content":"李明 me@example.org"}]}`
		var previous string
		for i := range 2 {
			p := e.Match(1, "m")
			out := inspect(t, p, raw)
			tag := p.known["me@example.org"]
			if bytes.Count(out, []byte("李明")) != 2 || tag == "" || tag == previous || bytes.Count(out, []byte(tag)) != 2 || p.Counts["EMAIL"] != 4 {
				t.Fatal("unexpected message/request mapping", string(out), p.Counts)
			}
			previous = tag
			wantRPCs(t, calls, 0, fmt.Sprintf("request %d", i+1))
		}
	})

	t.Run("parser-budget-no-fallback", func(t *testing.T) {
		calls := localRPCCounter(t)
		var ps []Policy
		for _, name := range []string{"a", "b"} {
			cfg := nerPolicy(name, "required")
			cfg.OmitNames = true
			ps = append(ps, cfg)
		}
		e := engineFor(t, ps...)
		for _, n := range []int{2048, 2049} {
			raw := `{"text":"` + strings.Repeat("a@b.co ", n) + `"}`
			p := e.Match(1, "m")
			out, err := p.Inspect(t.Context(), []byte(raw))
			if n == 2048 {
				if err != nil || p.Counts["EMAIL"] != 4096 || p.Masked != n || bytes.Contains(out, []byte("@")) {
					t.Fatal(err, p.Counts, p.Masked)
				}
			} else if err != Limit {
				t.Fatal("expected parser hit limit", err)
			}
		}
		wantRPCs(t, calls, 0, "budget fallback")
	})
}

func TestPrivacyLocalFailClosed(t *testing.T) {
	t.Setenv("LLMIO_PRIVACY_SOCKET", "")
	cfg := policy()
	cfg.NER = "required"
	if out := inspect(t, engineFor(t, cfg).Match(1, "m"), `{"text":"name"}`); string(out) != `{"text":"name"}` {
		t.Fatal(string(out))
	}
	cfg.NER = "optional"
	p := engineFor(t, cfg).Match(1, "m")
	b := inspect(t, p, `{"text":"me@company.cn"}`)
	if p.Partial || bytes.Contains(b, []byte("@")) || p.Counts["EMAIL"] != 1 {
		t.Fatal("local parsing affected by unavailable NER")
	}
	cfg.OCR = true
	if _, err := engineFor(t, cfg).Match(1, "m").Inspect(t.Context(), []byte(`{"image_url":"data:image/png;base64,xxx"}`)); err != Opaque {
		t.Fatal(err)
	}
}
func TestPrivacyLocalDetectors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unix")
	sock, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LLMIO_PRIVACY_SOCKET", path)
	server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ner":
			t.Error("unexpected NER RPC")
		case "/ocr":
			io.WriteString(w, `{"complete":true,"boxes":[{"text":"demo@test.cn","x":8,"y":8,"w":5,"h":5},{"text":"姓名：李明 sk-test-1234567890","x":18,"y":18,"w":5,"h":5}]}`)
		default:
			t.Error(r.URL.Path)
		}
	})}
	go server.Serve(sock)
	defer server.Close()
	cfg := policy()
	cfg.NER = "required"
	cfg.Threshold = .8
	cfg.OmitNames = true
	if out := inspect(t, engineFor(t, cfg).Match(1, "m"), `{"text":"李明"}`); !bytes.Contains(out, []byte("李明")) {
		t.Fatal("optional NER result masked")
	}
	cfg.OmitNames = false
	cfg.OCR = true
	p := engineFor(t, cfg).Match(1, "m")
	img := image.NewRGBA(image.Rect(0, 0, 24, 24))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	raw := `{"text":"` + strings.Repeat("a", 1021) + `李明","image_url":{"url":"data:image/png;base64,` + base64.StdEncoding.EncodeToString(buf.Bytes()) + `"}}`
	out := inspect(t, p, raw)
	if !strings.Contains(string(out), "李明") || len(p.Counts) != 1 || p.Counts["EMAIL"] != 1 {
		t.Errorf("window boundary: %+v", p.Counts)
	}
	data, err := base64.StdEncoding.DecodeString(strings.Split(gjson.GetBytes(out, "image_url.url").Str, ",")[1])
	if err != nil {
		t.Fatal(err)
	}
	result, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if color.GrayModel.Convert(result.At(10, 10)) != (color.Gray{}) || color.GrayModel.Convert(result.At(20, 20)) != (color.Gray{Y: 255}) || color.GrayModel.Convert(result.At(0, 0)) != (color.Gray{Y: 255}) {
		t.Fatal("OCR region not redacted")
	}
}
