package privacy

import (
	"bytes"
	"encoding/base64"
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

func serveDetector(t *testing.T, name string, handler http.HandlerFunc) {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	sock, err := net.Listen("unix", path)
	requireNoError(t, err)
	t.Setenv("LLMIO_PRIVACY_SOCKET", path)
	server := http.Server{Handler: handler}
	go server.Serve(sock)
	t.Cleanup(func() { server.Close() })
}

func pngURI(t *testing.T, width, height int, background image.Image) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	if background != nil {
		draw.Draw(img, img.Bounds(), background, image.Point{}, draw.Src)
	}
	var buf bytes.Buffer
	requireNoError(t, png.Encode(&buf, img))
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestPrivacyLocalFailClosed(t *testing.T) {
	t.Setenv("LLMIO_PRIVACY_SOCKET", "")
	cfg := policy()
	cfg.OCR = true
	if _, err := engineFor(t, cfg).Match(1, "m").Inspect(t.Context(), []byte(`{"image_url":"data:image/png;base64,xxx"}`)); err != Opaque {
		t.Fatal(err)
	}
}
func TestPrivacyLocalDetectors(t *testing.T) {
	serveDetector(t, "unix", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ocr":
			io.WriteString(w, `{"complete":true,"boxes":[{"text":"demo@test.cn","x":8,"y":8,"w":5,"h":5},{"text":"姓名：李明 sk-test-1234567890","x":18,"y":18,"w":5,"h":5}]}`)
		default:
			t.Error(r.URL.Path)
		}
	})
	cfg := policy()
	cfg.OCR = true
	p := engineFor(t, cfg).Match(1, "m")
	raw := `{"text":"` + strings.Repeat("a", 1021) + `李明","image_url":{"url":"` + pngURI(t, 24, 24, image.White) + `"}}`
	out := inspect(t, p, raw)
	if !strings.Contains(string(out), "李明") || len(p.Counts) != 1 || p.Counts["EMAIL"] != 1 {
		t.Errorf("window boundary: %+v", p.Counts)
	}
	data, err := base64.StdEncoding.DecodeString(strings.Split(gjson.GetBytes(out, "image_url.url").Str, ",")[1])
	requireNoError(t, err)
	result, err := png.Decode(bytes.NewReader(data))
	requireNoError(t, err)
	if color.GrayModel.Convert(result.At(10, 10)) != (color.Gray{}) || color.GrayModel.Convert(result.At(20, 20)) != (color.Gray{Y: 255}) || color.GrayModel.Convert(result.At(0, 0)) != (color.Gray{Y: 255}) {
		t.Fatal("OCR region not redacted")
	}
}
