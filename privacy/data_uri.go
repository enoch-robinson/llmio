package privacy

import (
	"mime"
	"strings"
)

func parseDataURI(text string) (image, ok bool) {
	text = strings.TrimLeft(text, " \r\n\t")
	const scheme = "data:"
	if len(text) < len(scheme) || !strings.EqualFold(text[:len(scheme)], scheme) {
		return false, false
	}
	header, _, found := strings.Cut(text[len(scheme):], ",")
	if !found {
		return false, false
	}
	const flag = ";base64"
	if n := len(header) - len(flag); n >= 0 && strings.EqualFold(header[n:], flag) {
		header = header[:n]
	}
	if header == "" {
		return false, true
	}
	// ParseMediaType also accepts bare dispositions and trailing semicolons.
	media, _, _ := strings.Cut(header, ";")
	if strings.HasSuffix(strings.TrimSpace(header), ";") {
		return false, false
	}
	if media == "" {
		header = "text/plain" + header
	} else if !strings.Contains(media, "/") || strings.TrimSpace(media) != media {
		return false, false
	}
	kind, _, err := mime.ParseMediaType(header)
	if err != nil {
		return false, false
	}
	return strings.HasPrefix(kind, "image/"), true
}
