package privacy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/tidwall/gjson"
)

// Body holds immutable spans. Only the direct, unchanged request can use
// Replay; translators and parameter rewrites must consume Bytes first.
type Body struct {
	raw   []byte
	edits []patch
}

func (p *Plan) Prepare(ctx context.Context, raw []byte) (*Body, error) {
	b := &Body{}
	var err error
	b.raw, err = p.inspect(ctx, raw, b)
	if err != nil {
		return nil, err
	}
	return b, nil
}
func (b *Body) Segmented() bool        { return b != nil && len(b.edits) > 0 }
func (b *Body) Bytes() ([]byte, error) { return apply(b.raw, b.edits) }

type spanReader struct {
	raw   []byte
	edits []patch
	at    int
}

func (r *spanReader) Read(dst []byte) (int, error) {
	n := 0
	for len(dst) > 0 {
		if len(r.edits) == 0 {
			if r.at == len(r.raw) && n == 0 {
				return 0, io.EOF
			}
			m := copy(dst, r.raw[r.at:])
			r.at += m
			return n + m, nil
		}
		e := r.edits[0]
		if r.at < e.start {
			m := copy(dst, r.raw[r.at:e.start])
			r.at += m
			n += m
			dst = dst[m:]
		} else {
			m := copy(dst, e.value[r.at-e.start:])
			r.at += m
			n += m
			dst = dst[m:]
			if r.at == e.start+len(e.value) {
				r.at = e.end
				r.edits = r.edits[1:]
			}
		}
	}
	return n, nil
}

// Replay merges the provider model replacement into the same sorted patch
// list. GetBody creates an independent cursor, even on a transport retry.
func (b *Body) Replay(req *http.Request, model string) error {
	edits := b.edits
	cur := gjson.Get(view(b.raw), "model")
	if cur.Type != gjson.String {
		return Invalid
	}
	if cur.Str != model {
		enc, err := json.Marshal(model)
		if err != nil {
			return Invalid
		}
		edits = append(append(make([]patch, 0, len(edits)+1), edits...), patch{cur.Index, cur.Index + len(cur.Raw), enc})
		if err := sortPatches(edits); err != nil {
			return err
		}
	}
	size := len(b.raw)
	for _, m := range edits {
		size += len(m.value) - (m.end - m.start)
	}
	if size > maxBody {
		return Limit
	}
	raw := b.raw
	req.ContentLength = int64(size)
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(&spanReader{raw: raw, edits: edits}), nil }
	req.Body, _ = req.GetBody()
	return nil
}
func (p *Plan) ActivatePrepared() {
	p.Attempts++
	p.active = p.values
}
