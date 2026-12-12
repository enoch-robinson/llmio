package privacy

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

// The regular suite uses a deterministic fake. This opt-in check exercises
// the deployed worker, including its real weights, UTF-8 spans and image I/O.
// It only accepts the synthetic fixture documented in docs/gateway-privacy.md.
func TestPrivacyInstalledWorker(t *testing.T) {
	socket := os.Getenv("LLMIO_TEST_PRIVACY_SOCKET")
	if socket == "" {
		t.Skip("requires a local worker with English NER and OCR")
	}
	t.Setenv("LLMIO_PRIVACY_SOCKET", socket)
	if ner, ocr := DetectorHealth(t.Context()); !ner || !ocr {
		t.Fatalf("detector health: ner=%t ocr=%t", ner, ocr)
	}
	t.Run("NER", func(t *testing.T) {
		cfg := policy()
		cfg.NER = "required"
		text := strings.Repeat("Alice Johnson moved from London to New York City in September. ", 16)
		raw := []byte(`{"text":"` + text + strings.Repeat(" ", 1024-len(text)) + `"}`)
		exerciseWorker(t, cfg, raw, 100, func(p *Plan, out []byte) {
			if p.Counts["PERSON"] < 16 || bytes.Contains(out, []byte("Alice Johnson")) {
				t.Fatal("unmasked name")
			}
		})
	})
	t.Run("OCR", func(t *testing.T) {
		cfg := policy()
		cfg.OCR = true
		// A fixed fixture name prevents forwarding an arbitrary file to the worker.
		src, err := os.ReadFile("testdata/worker-fixture.png")
		if err != nil {
			t.Fatal(err)
		}
		before, err := png.Decode(bytes.NewReader(src))
		if err != nil || before.Bounds() != image.Rect(0, 0, 1920, 1080) {
			t.Fatal("expected 1080p synthetic fixture")
		}
		raw := []byte(`{"image_url":{"url":"data:image/png;base64,` + base64.StdEncoding.EncodeToString(src) + `"}}`)
		exerciseWorker(t, cfg, raw, 30, func(p *Plan, out []byte) {
			if p.Counts["EMAIL"] == 0 {
				t.Fatal("email not detected")
			}
			_, data, ok := strings.Cut(gjson.GetBytes(out, "image_url.url").Str, ",")
			if !ok {
				t.Fatal("invalid image URI")
			}
			b, err := base64.StdEncoding.DecodeString(data)
			if err != nil {
				t.Fatal(err)
			}
			after, err := png.Decode(bytes.NewReader(b))
			if err != nil || after.Bounds() != before.Bounds() {
				t.Fatal("incorrect output dimensions")
			}
			// Text lies in the upper-left of a white canvas. The entire bounding
			// rectangle must be opaque, including the white spaces between glyphs.
			ink := image.Rectangle{}
			for y := range 100 {
				for x := range 600 {
					r, _, _, _ := before.At(x, y).RGBA()
					if r < 0x8000 {
						ink = ink.Union(image.Rect(x, y, x+1, y+1))
					}
				}
			}
			if ink.Empty() {
				t.Fatal("missing fixture text")
			}
			for y := ink.Min.Y; y < ink.Max.Y; y++ {
				for x := ink.Min.X; x < ink.Max.X; x++ {
					r, g, b, a := after.At(x, y).RGBA()
					if r+g+b != 0 || a != 65535 {
						t.Fatal("incomplete blackout")
					}
				}
			}
			if r, _, _, _ := after.At(1919, 1079).RGBA(); r != 65535 {
				t.Fatal("unrelated pixels modified")
			}
		})
	})
}

func exerciseWorker(t *testing.T, cfg Policy, raw []byte, runs int, verify func(*Plan, []byte)) {
	t.Helper()
	e := engineFor(t, cfg)
	times := make([]time.Duration, 0, runs)
	var total time.Duration
	for i := 0; i <= runs; i++ {
		at := time.Now()
		p := e.Match(1, "test")
		out, err := p.Inspect(t.Context(), raw)
		elapsed := time.Since(at)
		if err != nil {
			t.Fatal(err)
		}
		verify(p, out)
		if i == 0 {
			t.Log("first", elapsed, "counts", p.Counts)
			continue
		}
		times = append(times, elapsed)
		total += elapsed
	}
	slices.Sort(times)
	t.Logf("n=%d median=%v p95=%v serial=%.2f/s", runs, times[runs/2], times[(runs*95-1)/100], float64(runs)/total.Seconds())
}
