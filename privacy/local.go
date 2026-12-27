package privacy

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// The optional detector protocol is local only: no redirects, ambient HTTP
// proxy, uploads to provider APIs or implicit downloads on the gateway.
var (
	imageSlots  = make(chan struct{}, 2)
	healthSlots = make(chan struct{}, 4)
	ocrSlots    = make(chan struct{}, 2)
	localClient = &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", os.Getenv("LLMIO_PRIVACY_SOCKET"))
		}, DisableKeepAlives: true},
	}
)

type box struct {
	X, Y, W, H int
	Text       string
}

func local(ctx context.Context, path string, data []byte, out any) error {
	if os.Getenv("LLMIO_PRIVACY_SOCKET") == "" {
		return Unavailable
	}
	timeout, slots := 2*time.Second, healthSlots
	if path == "ocr" {
		timeout, slots = 5*time.Second, ocrSlots
	} else if path != "health" {
		return Unavailable
	}
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		return Unavailable
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", "http://local/"+path, bytes.NewReader(data))
	if err != nil {
		return Unavailable
	}
	res, err := localClient.Do(req)
	if err != nil {
		return Unavailable
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return Unavailable
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20+1))
	if err != nil || len(b) > 1<<20 || json.Unmarshal(b, out) != nil {
		return Unavailable
	}
	return nil
}

func (s *scanner) image(text string) (string, error) {
	if s.stage == forwardScan && s.plan.safeImages[text] {
		return text, nil
	}
	select {
	case imageSlots <- struct{}{}:
		defer func() { <-imageSlots }()
	default:
		return "", Unavailable
	}
	if !s.plan.OCR {
		return "", Opaque
	}
	prefix, data := "", text
	if strings.HasPrefix(text, "data:") {
		h, v, ok := strings.Cut(text, ",")
		if !ok || (h != "data:image/png;base64" && h != "data:image/jpeg;base64") {
			return "", Opaque
		}
		prefix, data = h+",", v
	}

	b, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return "", Opaque
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 16384 || cfg.Height > 16384 || format != "png" && format != "jpeg" || bytes.Contains(b, []byte("acTL")) {
		return "", Opaque
	}
	s.plan.pixels += cfg.Width * cfg.Height
	if s.plan.pixels > 16_000_000 || len(s.plan.safeImages) >= 16 {
		return "", Limit
	}
	var reply struct {
		Boxes    []box
		Complete bool
	}
	if local(s.ctx, "ocr", b, &reply) != nil {
		return "", Unavailable
	}
	if !reply.Complete || len(reply.Boxes) == 0 || len(reply.Boxes) > 8192 {
		return "", Opaque
	}
	src, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return "", Opaque
	}
	// Most opaque PNG screenshots decode directly to RGBA. The decoder
	// owns this buffer, so it can be blacked out in place.
	dst, ok := src.(*image.RGBA)
	if !ok || !dst.Opaque() {
		dst = image.NewRGBA(src.Bounds())
		draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
		draw.Draw(dst, dst.Bounds(), src, image.Point{}, draw.Over)
	}
	blackout := func(r box) {
		s.plan.Masked += len(s.hits)
		if s.plan.preview != nil {
			for _, hit := range s.hits {
				s.plan.preview.change(s.auditPath, hit.kind, "image")
			}
		}
		s.hits = nil
		draw.Draw(dst, image.Rect(r.X-3, r.Y-3, r.X+r.W+3, r.Y+r.H+3), image.NewUniform(color.Black), image.Point{}, draw.Src)
	}
	// Only actual masks in this image may seed copy protection. Keep
	// unmasked boxes for an order-independent pass over the same OCR result.
	literals := make(map[string]struct{})
	pending := reply.Boxes[:0]
	for _, r := range reply.Boxes {
		if r.W <= 0 || r.H <= 0 || r.X < 0 || r.Y < 0 || r.W > cfg.Width || r.H > cfg.Height || r.X > cfg.Width-r.W || r.Y > cfg.Height-r.H || r.Text == "" {
			return "", Opaque
		}
		if err := s.scanText(r.Text, ""); err != nil {
			return "", err
		}
		if len(s.hits) == 0 {
			pending = append(pending, r)
			continue
		}
		for _, m := range s.hits {
			value := r.Text[m.start:m.end]
			literals[value] = struct{}{}
			s.plan.rememberMixed(value, m.focused)
		}
		blackout(r)
	}
	for _, r := range pending {
		if s.ctx.Err() != nil {
			return "", Unavailable
		}
		for value := range literals {
			if err := s.known(r.Text, value, s.plan.copies[value]); err != nil {
				return "", err
			}
		}
		if len(s.hits) > 0 {
			blackout(r)
		}
	}
	var out bytes.Buffer
	if format == "png" {
		encoder := png.Encoder{CompressionLevel: png.BestSpeed}
		err = encoder.Encode(&out, dst)
	} else {
		err = jpeg.Encode(&out, dst, &jpeg.Options{Quality: 93})
	}
	if err != nil {
		return "", Opaque
	}
	encoded := prefix + base64.StdEncoding.EncodeToString(out.Bytes())
	if s.plan.safeImages == nil {
		s.plan.safeImages = map[string]bool{}
	}
	s.plan.safeImages[encoded] = true
	return encoded, nil
}

// Health never sends a sample. Probe the actual listener rather than
// reporting a leftover socket file as a healthy detector.
func DetectorHealth(ctx context.Context) (ner, ocr bool) {
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	var h struct{ OCR bool }
	if local(ctx, "health", []byte("{}"), &h) != nil {
		return false, false
	}
	return false, h.OCR
}
