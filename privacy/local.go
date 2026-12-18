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
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// The optional detector protocol is local only: no redirects, ambient HTTP
// proxy, uploads to provider APIs or implicit downloads on the gateway.
var (
	imageSlots  = make(chan struct{}, 2)
	nerSlots    = make(chan struct{}, 4)
	ocrSlots    = make(chan struct{}, 2)
	localClient = &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", os.Getenv("LLMIO_PRIVACY_SOCKET"))
		}, DisableKeepAlives: true},
	}
	entityKind = regexp.MustCompile(`^[A-Z][A-Z_]{0,31}$`)
)

type entity struct {
	Start, End int
	Kind       string
	Score      float64
}
type box struct {
	X, Y, W, H int
	Text       string
}

func local(ctx context.Context, path string, data []byte, out any) error {
	if os.Getenv("LLMIO_PRIVACY_SOCKET") == "" {
		return Unavailable
	}
	timeout, slots := 2*time.Second, nerSlots
	if path == "ocr" {
		timeout, slots = 5*time.Second, ocrSlots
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

// Validated raw NER results may be shared by policies scanning the same scalar.
// Entries live only for one rules call; exceeding the budget disables reuse so
// later policies fall back to independent RPCs.
const (
	nerCacheBudget = 1 << 20
	// A window entry holds a slice header plus slice bookkeeping.
	nerWindowOverhead = 24
	// An entity slot stores Start/End (2 words), the Kind string header
	// (2 words) and Score (1 word): 40 bytes on 64-bit, rounded to 48 for
	// alignment/allocator slack. Kind backing bytes are added separately.
	nerEntityOverhead = 48
)

type nerCache struct {
	windows  [][]entity
	bytes    int
	disabled bool
}

func (c *nerCache) get(i int) ([]entity, bool) {
	if c == nil || c.disabled || i < 0 || i >= len(c.windows) {
		return nil, false
	}
	return c.windows[i], true
}

func (c *nerCache) put(i int, entities []entity) {
	if c == nil || c.disabled || i != len(c.windows) {
		return
	}
	cost := nerWindowOverhead + cap(entities)*nerEntityOverhead
	for _, e := range entities {
		cost += len(e.Kind)
	}
	if c.bytes+cost > nerCacheBudget {
		c.windows = nil
		c.bytes = 0
		c.disabled = true
		return
	}
	c.windows = append(c.windows, entities)
	c.bytes += cost
}

// A complete response always contains a non-nil slice (possibly empty).
// A nil slice without an error means optional detection was unavailable.
func (s *scanner) fetchEntities(p *compiled, text string) ([]entity, error) {
	var result struct {
		Entities []entity
		Complete bool
	}
	// A long input or many tiny JSON fields must not create an
	// unbounded series of individually time-limited RPCs.
	err := error(Unavailable)
	if s.plan.nerWindows < 256 && s.plan.nerTime < 10*time.Second {
		s.plan.nerWindows++
		at := time.Now()
		err = local(s.ctx, "ner", []byte(text), &result)
		s.plan.nerTime += time.Since(at)
	}
	if err != nil || !result.Complete || result.Entities == nil {
		if p.NER == "required" || s.projection {
			return nil, Unavailable
		}
		s.plan.Partial = true
		s.plan.nerDown = true
		return nil, nil
	}
	if len(result.Entities) > 4096 {
		return nil, Limit
	}
	for _, e := range result.Entities {
		if e.Start < 0 || e.End <= e.Start || e.End > len(text) || !entityKind.MatchString(e.Kind) || e.Score < 0 || e.Score > 1 || !utf8.ValidString(text[e.Start:e.End]) {
			return nil, Unavailable
		}
	}
	return result.Entities, nil
}

func (s *scanner) entities(p *compiled, text string, cache *nerCache) error {
	if s.plan.nerDown && p.NER == "optional" {
		if s.projection {
			return Unavailable
		}
		s.plan.Partial = true
		return nil
	}
	for start, window := 0, 0; start < len(text); window++ {
		end := min(start+1024, len(text))
		for end < len(text) && !utf8.RuneStart(text[end]) {
			end--
		}
		if s.ctx.Err() != nil {
			return Unavailable
		}
		entities, cached := cache.get(window)
		if !cached {
			var err error
			entities, err = s.fetchEntities(p, text[start:end])
			if err != nil || entities == nil {
				return err
			}
			cache.put(window, entities)
		}
		for _, e := range entities {
			if e.Score >= p.Threshold && s.includesPersonal(p, e.Kind) {
				s.hit(p, text, e.Kind, start+e.Start, start+e.End)
			}
		}
		if end == len(text) {
			break
		}
		start = end - 96
		for !utf8.RuneStart(text[start]) {
			start++
		}
	}
	return nil
}
func (s *scanner) image(text string) (string, error) {
	if s.recheck && s.plan.safeImages[text] {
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
	for _, r := range reply.Boxes {
		if r.W <= 0 || r.H <= 0 || r.X < 0 || r.Y < 0 || r.W > cfg.Width || r.H > cfg.Height || r.X > cfg.Width-r.W || r.Y > cfg.Height-r.H || r.Text == "" {
			return "", Opaque
		}
		if err := s.detect(r.Text, ""); err != nil {
			return "", err
		}
		if len(s.hits) > 0 {
			s.plan.Masked += len(s.hits)
			s.hits = nil
			draw.Draw(dst, image.Rect(r.X-3, r.Y-3, r.X+r.W+3, r.Y+r.H+3), image.NewUniform(color.Black), image.Point{}, draw.Src)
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
	var h struct{ NER, OCR bool }
	if local(ctx, "health", []byte("{}"), &h) != nil {
		return false, false
	}
	return h.NER, h.OCR
}
