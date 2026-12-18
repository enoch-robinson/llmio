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

func localNERMock(t *testing.T, respond func(raw []byte, call int64) (string, int)) *atomic.Int64 {
	t.Helper()
	path := filepath.Join(t.TempDir(), "unix")
	sock, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LLMIO_PRIVACY_SOCKET", path)
	calls := new(atomic.Int64)
	server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ner" {
			t.Errorf("unexpected detector path %q", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		if len(raw) > 1024 {
			t.Errorf("window too large: %d", len(raw))
		}
		body, status := respond(raw, calls.Add(1))
		if status != 0 {
			w.WriteHeader(status)
		}
		io.WriteString(w, body)
	})}
	go server.Serve(sock)
	t.Cleanup(func() { server.Close() })
	return calls
}

func nerNameResponse(raw []byte, score float64) string {
	i := bytes.Index(raw, []byte("李明"))
	if i < 0 {
		return `{"complete":true,"entities":[]}`
	}
	return fmt.Sprintf(`{"complete":true,"entities":[{"kind":"PERSON","start":%d,"end":%d,"score":%g}]}`, i, i+len("李明"), score)
}

func nerPolicy(name, mode string) Policy {
	cfg := policy()
	cfg.Name = name
	cfg.NER = mode
	return cfg
}

func nerScoreMock(t *testing.T, score float64) *atomic.Int64 {
	t.Helper()
	return localNERMock(t, func(raw []byte, _ int64) (string, int) {
		return nerNameResponse(raw, score), 0
	})
}

func wantRPCs(t *testing.T, calls *atomic.Int64, want int64, label string) {
	t.Helper()
	if got := calls.Load(); got != want {
		t.Fatalf("%s RPCs=%d, want %d", label, got, want)
	}
}

func TestPrivacyLocalNERPolicyReuse(t *testing.T) {
	t.Run("window-count", func(t *testing.T) {
		calls := localNERMock(t, func([]byte, int64) (string, int) {
			return `{"complete":true,"entities":[]}`, 0
		})
		raw := `{"text":"` + strings.Repeat("a", 1024+64*928) + `"}`
		p := engineFor(t, nerPolicy("one", "required")).Match(1, "m")
		_ = inspect(t, p, raw)
		wantRPCs(t, calls, 65, "single policy")
		calls.Store(0)
		ps := make([]Policy, 0, 4)
		for i := range 4 {
			ps = append(ps, nerPolicy(fmt.Sprintf("p%d", i), "required"))
		}
		p = engineFor(t, ps...).Match(1, "m")
		_ = inspect(t, p, raw)
		wantRPCs(t, calls, 65, "four policies")
	})

	t.Run("threshold-omit", func(t *testing.T) {
		calls := nerScoreMock(t, .85)
		mask := nerPolicy("mask", "required")
		mask.Threshold = .8
		block := nerPolicy("block", "required")
		block.Threshold = .9
		block.Actions = map[string]Action{"PERSON": {Action: "block"}}
		omit := nerPolicy("omit", "required")
		omit.Threshold = .8
		omit.OmitNames = true
		p := engineFor(t, mask, block, omit).Match(1, "m")
		out := inspect(t, p, `{"text":"李明"}`)
		if bytes.Contains(out, []byte("李明")) || p.Counts["PERSON"] != 1 {
			t.Fatalf("per-policy threshold/omit failed: %s counts=%+v", out, p.Counts)
		}
		wantRPCs(t, calls, 1, "threshold/omit")
	})

	t.Run("action-exception-audit", func(t *testing.T) {
		calls := nerScoreMock(t, .85)
		mask := nerPolicy("mask", "required")
		warn := nerPolicy("warn", "required")
		warn.Actions = map[string]Action{"PERSON": {Action: "warn"}}
		allow := nerPolicy("allow", "required")
		allow.Allow = map[string][]string{"PERSON": {"李明"}}
		e, err := Compile(Config{Audit: AuditSettings{Level: "details"}, Policies: []Policy{mask, warn, allow}, RetentionDays: 30}, 1)
		if err != nil {
			t.Fatal(err)
		}
		p := e.Match(1, "m")
		out := inspect(t, p, `{"text":"李明"}`)
		if bytes.Contains(out, []byte("李明")) || p.Counts["PERSON"] != 2 || p.Warned != 1 {
			t.Fatalf("per-policy action/exception failed: %s counts=%+v warned=%d", out, p.Counts, p.Warned)
		}
		wantRPCs(t, calls, 1, "action/exception")
		details, _ := p.AuditDetails(time.Now())
		if !strings.Contains(string(details), `"policy":"mask"`) || !strings.Contains(string(details), `"policy":"warn"`) || strings.Contains(string(details), `"policy":"allow"`) {
			t.Fatalf("per-policy audit failed: %s", details)
		}
	})

	t.Run("failure-optional-retries-required", func(t *testing.T) {
		calls := localNERMock(t, func(raw []byte, call int64) (string, int) {
			if call == 2 {
				return `{"complete":false,"entities":[]}`, 0
			}
			return nerNameResponse(raw, .85), 0
		})
		p := engineFor(t, nerPolicy("optional", "optional"), nerPolicy("required", "required")).Match(1, "m")
		text := strings.Repeat("a", 1400) + "李明"
		out := inspect(t, p, `{"text":"`+text+`"}`)
		if bytes.Contains(out, []byte("李明")) || !p.Partial || p.Counts["PERSON"] != 1 {
			t.Fatalf("required retry failed: partial=%t counts=%+v", p.Partial, p.Counts)
		}
		wantRPCs(t, calls, 3, "optional failure retry")
	})

	t.Run("message-request-isolation", func(t *testing.T) {
		calls := nerScoreMock(t, .85)
		e := engineFor(t, nerPolicy("a", "required"), nerPolicy("b", "required"))
		raw := `{"messages":[{"role":"user","content":"李明"},{"role":"user","content":"李明"}]}`
		for i := range 2 {
			p := e.Match(1, "m")
			out := inspect(t, p, raw)
			if bytes.Contains(out, []byte("李明")) {
				t.Fatal("not masked")
			}
			// Two roles and two contents are separate scalar scans: one RPC each.
			wantRPCs(t, calls, int64(4*(i+1)), fmt.Sprintf("request %d", i+1))
		}
	})

	t.Run("memory-budget-fallback", func(t *testing.T) {
		var burst strings.Builder
		burst.WriteString(`{"complete":true,"entities":[`)
		for i := range 4096 {
			if i > 0 {
				burst.WriteByte(',')
			}
			burst.WriteString(`{"kind":"PERSON","start":0,"end":1,"score":0.5}`)
		}
		burst.WriteString(`]}`)
		response := burst.String()
		calls := localNERMock(t, func([]byte, int64) (string, int) {
			return response, 0
		})
		var ps []Policy
		for _, name := range []string{"a", "b"} {
			cfg := nerPolicy(name, "required")
			cfg.OmitNames = true
			ps = append(ps, cfg)
		}
		raw := `{"text":"` + strings.Repeat("a", 1024+4*928) + `"}`
		_ = inspect(t, engineFor(t, ps...).Match(1, "m"), raw)
		wantRPCs(t, calls, 10, "budget fallback")
	})
}

func TestPrivacyLocalFailClosed(t *testing.T) {
	t.Setenv("LLMIO_PRIVACY_SOCKET", "")
	cfg := policy()
	cfg.NER = "required"
	if _, err := engineFor(t, cfg).Match(1, "m").Inspect(t.Context(), []byte(`{"text":"name"}`)); err != Unavailable {
		t.Fatal(err)
	}
	cfg.NER = "optional"
	p := engineFor(t, cfg).Match(1, "m")
	b := inspect(t, p, `{"text":"me@company.cn"}`)
	if !p.Partial || bytes.Contains(b, []byte("@")) {
		t.Fatal("missing degradation")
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
		raw, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/ner":
			if len(raw) > 1024 {
				t.Error("window too large")
			}
			i := bytes.Index(raw, []byte("李明"))
			if i < 0 {
				io.WriteString(w, `{"complete":true,"entities":[]}`)
				return
			}
			fmt.Fprintf(w, `{"complete":true,"entities":[{"kind":"PERSON","start":%d,"end":%d,"score":0.95}]}`, i, i+6)
		case "/ocr":
			io.WriteString(w, `{"complete":true,"boxes":[{"text":"demo@test.cn","x":8,"y":8,"w":5,"h":5}]}`)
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
	if strings.Contains(string(out), "李明") || p.Counts["PERSON"] != 1 {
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
	if color.GrayModel.Convert(result.At(10, 10)) != (color.Gray{}) || color.GrayModel.Convert(result.At(0, 0)) != (color.Gray{Y: 255}) {
		t.Fatal("OCR region not redacted")
	}
}
