package privacy

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func checkPreviewChanges(t *testing.T, p *Plan, omitted int, want ...PreviewChange) {
	t.Helper()
	got, n := p.PreviewChanges()
	total := n
	for _, row := range got {
		total += row.Count
	}
	if !slices.Equal(got, want) || n != omitted || total != p.Masked {
		t.Fatalf("changes=%+v omitted=%d masked=%d", got, n, p.Masked)
	}
}

func TestPreviewChangesPaths(t *testing.T) {
	e := engineFor(t, focusedPolicy())
	p := e.Match(1, "m")
	raw := `{"messages":[{"content":"Authorization: Bearer abc"},{"content":"abc abc"}]}`
	if _, err := p.PreviewDocument(t.Context(), []byte(raw)); err != nil {
		t.Fatal(err)
	}
	checkPreviewChanges(t, p, 0,
		PreviewChange{"/messages/0/content", "TOKEN", "parsed", 1},
		PreviewChange{"/messages/1/content", "TOKEN", "copy", 2})
	p = e.Match(1, "m")
	raw = `{"private-field":{"arguments":"{\"password\":\"xyz\"}"},"another-private-field":"xyz","token":"displayOnly"}`
	if _, err := p.PreviewDocument(t.Context(), []byte(raw)); err != nil {
		t.Fatal(err)
	}
	checkPreviewChanges(t, p, 0,
		PreviewChange{"/*/arguments/password", "SECRET", "parsed", 1},
		PreviewChange{"/*", "SECRET", "copy", 1})
	p = e.Match(1, "m")
	inspect(t, p, raw)
	if rows, n := p.PreviewChanges(); rows != nil || n != 0 {
		t.Fatal("ordinary inspection tracked preview changes")
	}
}

func TestPreviewChangesText(t *testing.T) {
	source := focusedPolicy()
	source.Bind.Models, source.RouteTo = []string{"source"}, "target"
	target := policy()
	target.Name, target.Bind.Models = "target", []string{"target"}
	p := engineFor(t, source, target).Match(1, "source")
	if _, err := p.Preview(t.Context(), `{"password":"abc","token":"xyz","note":"abc xyz"}`); err != nil {
		t.Fatal(err)
	}
	checkPreviewChanges(t, p, 0, PreviewChange{"/", "SECRET", "parsed", 2}, PreviewChange{"/", "SECRET", "copy", 2})
	for _, mode := range []string{"enforce", "observe"} {
		cfg := focusedPolicy()
		cfg.Mode = mode
		p = engineFor(t, cfg).Match(1, "m")
		sample := `const token="abc";`
		if mode == "observe" {
			sample = `const password="abc";`
		}
		if _, err := p.Preview(t.Context(), sample); err != nil {
			t.Fatal(err)
		}
		checkPreviewChanges(t, p, 0)
	}
}

func TestPreviewChangesPartial(t *testing.T) {
	cfg := focusedPolicy()
	cfg.AllowUnchecked = []string{"image"}
	p := engineFor(t, cfg).Match(1, "m")
	raw := `{"image_url":"data:image/png;base64,opaque","private-key-name":{"password":"xyz"}}`
	if safe, err := p.PreviewDocument(t.Context(), []byte(raw)); err != nil || len(safe) != 0 || !p.Partial {
		t.Fatalf("partial preview: %v partial=%v", err, p.Partial)
	}
	checkPreviewChanges(t, p, 0, PreviewChange{"/*/password", "SECRET", "parsed", 1})
}

func TestPreviewChangesLimit(t *testing.T) {
	p := engineFor(t, focusedPolicy()).Match(1, "m")
	raw := `{"messages":[` + strings.Repeat(`{"content":"a@example.org b@example.org"},`, 34) + `{}]}`
	if _, err := p.PreviewDocument(t.Context(), []byte(raw)); err != nil {
		t.Fatal(err)
	}
	rows, omitted := p.PreviewChanges()
	if len(rows) != 32 || omitted != 4 || p.Masked != 68 || rows[31].Path != "/messages/31/content" || rows[31].Count != 2 {
		t.Fatalf("changes=%+v omitted=%d masked=%d", rows, omitted, p.Masked)
	}
}

func TestPreviewChangesImage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ocr")
	sock, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LLMIO_PRIVACY_SOCKET", path)
	server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"complete":true,"boxes":[{"text":"Authorization: Bearer if","x":1,"y":1,"w":4,"h":4},{"text":"gift","x":12,"y":1,"w":4,"h":4},{"text":"if","x":24,"y":1,"w":4,"h":4}]}`)
	})}
	go server.Serve(sock)
	defer server.Close()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 32, 8))); err != nil {
		t.Fatal(err)
	}
	cfg := focusedPolicy()
	cfg.OCR = true
	p := engineFor(t, cfg).Match(1, "m")
	raw := `{"image_url":"data:image/png;base64,` + base64.StdEncoding.EncodeToString(buf.Bytes()) + `"}`
	if _, err := p.PreviewDocument(t.Context(), []byte(raw)); err != nil {
		t.Fatal(err)
	}
	checkPreviewChanges(t, p, 0, PreviewChange{"/image_url", "TOKEN", "image", 1}, PreviewChange{"/image_url", "MIXED", "image", 1})
}
