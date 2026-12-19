package privacy

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"
)

func TestParsedOCRBoxCopies(t *testing.T) {
	const value = "ocrPrivate823"
	const header = "Authorization: Bearer " + value
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 48, 12))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	raw := `{"image_url":"data:image/png;base64,` + base64.StdEncoding.EncodeToString(buf.Bytes()) + `"}`
	for _, tc := range []struct {
		name, first, second, action string
		wantErr                     error
	}{
		{"before", value, header, "mask", nil},
		{"after", header, value, "mask", nil},
		{"inside", "copy: " + value + " here", header, "mask", nil},
		{"warn", header, value, "warn", nil},
		{"observe", value, header, "observe", nil},
		{"observe_with_ocr", value, header, "observe_with_ocr", nil},
		{"allow", value, header, "allow", nil},
		{"block", value, header, "block", Blocked},
		{"limit", strings.Repeat(value, 4096), header, "mask", Limit},
		{"work", value, header, "mask", Limit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ocr")
			sock, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("LLMIO_PRIVACY_SOCKET", path)
			var calls atomic.Int32
			server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path != "/ocr" {
					t.Error(r.URL.Path)
				}
				boxes := []box{{4, 4, 4, 4, tc.first}, {16, 4, 4, 4, tc.second}, {28, 4, 4, 4, "ocrPrivate82"}, {40, 4, 4, 4, "OCRPRIVATE823"}}
				if err := json.NewEncoder(w).Encode(map[string]any{"complete": true, "boxes": boxes}); err != nil {
					t.Error(err)
				}
			})}
			go server.Serve(sock)
			defer server.Close()
			cfg := policy()
			cfg.OCR = true
			cfg.Tools = []Permission{{"send", "/value", "TOKEN"}}
			var extra []Policy
			switch tc.action {
			case "observe", "observe_with_ocr":
				cfg.Mode = "observe"
				if tc.action == "observe_with_ocr" {
					extra = append(extra, Policy{Name: "image", Mode: "enforce", OCR: true, Personal: true})
				}
			case "allow":
				cfg.Allow = map[string][]string{"TOKEN": {value}}
			default:
				cfg.Actions = map[string]Action{"TOKEN": {Action: tc.action}}
			}
			p := engineFor(t, append([]Policy{cfg}, extra...)...).Match(1, "m")
			if tc.name == "work" {
				p.work = (256 << 20) - len(value) + 1
			}
			out, err := p.Inspect(t.Context(), []byte(raw))
			if tc.action == "observe" {
				if err != nil || calls.Load() != 0 || string(out) != raw || p.Masked != 0 || len(p.propagate) != 0 {
					t.Fatal("observe-only request changed", err, calls.Load(), p.Masked)
				}
				return
			}
			if err != tc.wantErr || calls.Load() != 1 {
				t.Fatalf("inspect: %v, RPCs=%d", err, calls.Load())
			}
			if err != nil {
				return
			}
			_, data, ok := strings.Cut(gjson.GetBytes(out, "image_url").Str, ",")
			if !ok {
				t.Fatal("missing image")
			}
			result, err := png.Decode(base64.NewDecoder(base64.StdEncoding, strings.NewReader(data)))
			if err != nil {
				t.Fatal(err)
			}
			for _, x := range []int{5, 17, 29, 41} {
				want := color.Gray{Y: 255}
				if x < 24 && tc.action == "mask" {
					want.Y = 0
				}
				if got := color.GrayModel.Convert(result.At(x, 5)); got != want {
					t.Errorf("x=%d: got %v want %v", x, got, want)
				}
			}
			if tc.action == "mask" {
				if p.Masked != 2 || p.Counts["TOKEN"] != 1 || p.propagate[value] != "MIXED" || len(p.values) != 0 {
					t.Fatal(p.Masked, p.Counts, p.propagate, p.values)
				}
				checked, err := p.Recheck(t.Context(), out, "", 1, "m")
				if err != nil || !bytes.Equal(checked, out) || calls.Load() != 1 {
					t.Fatal("recheck changed image or repeated OCR", err, calls.Load())
				}
			} else if p.Masked != 0 || len(p.propagate) != 0 || len(p.values) != 0 {
				t.Fatal("non-mask propagated", p.Masked, p.propagate, p.values)
			} else if tc.action == "allow" {
				if p.Warned != 0 || len(p.Counts) != 0 {
					t.Fatal("exception ignored", p.Warned, p.Counts)
				}
			} else if p.Warned != 1 || p.Counts["TOKEN"] != 1 {
				t.Fatal("unexpected warning count", p.Warned, p.Counts)
			}
		})
	}
}
