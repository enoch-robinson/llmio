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
	"testing"

	"github.com/tidwall/gjson"
)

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
