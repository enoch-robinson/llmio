package privacy

import "testing"

func TestParseDataURI(t *testing.T) {
	for _, tc := range []struct {
		text      string
		image, ok bool
	}{
		{"data:,", false, true},
		{"data:;charset=UTF-8,hello", false, true},
		{"data:;BASE64,QQ==", false, true},
		{"data:application/octet-stream;name=a%20b;base64,QQ==", false, true},
		{"\r\nDaTa:ImAgE/svg+xml;charset=utf-8;BaSe64,xxx", true, true},
		{"data:image/png,", true, true},
		{"data:image/png;base64", false, false},
		{"data:image/,example", false, false},
		{"data:example,notes", false, false},
		{"data: text/plain,notes", false, false},
		{"data:text/plain;,notes", false, false},
		{"data:text/plain;broken,notes", false, false},
		{"data:;charset=,notes", false, false},
		{"data:;base64;name=file,notes", false, false},
		{"data:;base64;base64,notes", false, false},
	} {
		image, ok := parseDataURI(tc.text)
		if image != tc.image || ok != tc.ok || imageDataURI(tc.text) != tc.image {
			t.Errorf("%q: got (%v, %v), want (%v, %v)", tc.text, image, ok, tc.image, tc.ok)
		}
	}
}

func TestDataURIOrdinaryText(t *testing.T) {
	for _, raw := range []string{
		`{"text":"data: {\"id\":1,\"done\":false}\n\ndata: [DONE]"}`,
		`{"text":"data: 示例资料, 仅供参考"}`,
		`{"text":"data: Record<string, number> = {}"}`,
		`{"text":"data:image/ 是图片媒体类型的前缀"}`,
		`{"content":[{"text":"da"},{"text":"ta: [DONE]"}]}`,
	} {
		p := engineFor(t, policy()).Match(1, "m")
		out, err := p.Inspect(t.Context(), []byte(raw))
		if err != nil || string(out) != raw || p.Partial || len(p.Issues) != 0 {
			t.Errorf("%s: %v, %s, %v", raw, err, out, p.Issues)
		}
	}
}

func TestDataURIInspection(t *testing.T) {
	for _, tc := range []struct{ reason, raw string }{
		{"attachment", `{"text":"data:,hello"}`},
		{"attachment", `{"text":"DaTa:text/plain;charset=UTF-8;BASE64,QQ=="}`},
		{"image", `{"text":" \tDATA:IMAGE/png;BASE64,QQ=="}`},
		{"image", `{"image_url":{"url":"data:image/png;base64,QQ=="}}`},
		{"image", `{"image_url":"data:image/ not a URI"}`},
		{"image", `{"type":"input_image","url":"data: [DONE]"}`},
		{"image", `{"inlineData":{"mimeType":"image/png","data":"data:image/"}}`},
		{"attachment", `{"file_data":"data: 示例资料"}`},
	} {
		cfg := policy()
		p := engineFor(t, cfg).Match(1, "m")
		if _, err := p.Inspect(t.Context(), []byte(tc.raw)); err != Opaque || len(p.Issues) != 1 || p.Issues[0].Reason != tc.reason {
			t.Errorf("%s: %v, %v", tc.raw, err, p.Issues)
		}
		cfg.AllowUnchecked = []string{tc.reason}
		p = engineFor(t, cfg).Match(1, "m")
		out, err := p.Inspect(t.Context(), []byte(tc.raw))
		if err != nil || string(out) != tc.raw || !p.Partial || p.Store {
			t.Errorf("%s: %v, %s, %v", tc.raw, err, out, p.Issues)
		}
	}
	for _, raw := range []string{
		`{"content":[{"text":"da"},{"text":"ta:;base64,QQ=="}]}`,
		`{"parts":[{"text":"DATA:ima"},{"text":"ge/png;base64,QQ=="}]}`,
	} {
		p := engineFor(t, policy()).Match(1, "m")
		if _, err := p.Inspect(t.Context(), []byte(raw)); err != Opaque {
			t.Errorf("%s: %v", raw, err)
		}
	}
}
