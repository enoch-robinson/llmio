package privacy

import (
	"regexp"
	"strings"
)

var (
	auditCode       = regexp.MustCompile(`^(?:(?:const|let|var|final|static|val|def|func)\s+\w+|[\w.]+\s*:=|(?:print|console\.log|fmt\.Println)\()`)
	auditPathPrefix = regexp.MustCompile(`(?:^|[\s"'])(?:[A-Za-z]:\\|/|~/|\.\.?/)(?:[^\s/\\]+[/\\])+$`)
	auditObject     = regexp.MustCompile(`(?:^|[{,])\s*"[^"]+"\s*:\s*"?$`)
)

// Only classify the immediate line. Neither the window nor any captures leave here.
func auditContextType(rule, role, text string, start int) string {
	switch rule {
	case "structured_field", "card_field", "phone_field", "identity_field":
		return "structured"
	case "http_auth", "url_credential":
		return "http"
	case "code_literal":
		return "code"
	}
	left := text[max(0, start-80):start]
	left = left[strings.LastIndexAny(left, "\r\n")+1:]
	line := strings.TrimLeft(left, " \t")
	lower := strings.ToLower(line)
	switch {
	case strings.HasPrefix(line, "$ "), strings.HasPrefix(line, "PS> "), strings.HasPrefix(line, "export "), strings.HasPrefix(line, "curl "):
		return "terminal"
	case strings.HasPrefix(lower, "authorization:"), strings.HasPrefix(lower, "cookie:"), strings.HasPrefix(lower, "set-cookie:"),
		strings.Contains(lower, "https://"), strings.Contains(lower, "http://"):
		return "http"
	case auditPathPrefix.MatchString(line), strings.HasPrefix(text[start:], "/home/"), strings.HasPrefix(text[start:], "/Users/"):
		return "file_path"
	case auditCode.MatchString(line):
		return "code"
	case auditObject.MatchString(line):
		return "structured"
	case strings.HasPrefix(lower, "please "), strings.HasPrefix(lower, "my "), strings.HasPrefix(line, "请"), strings.HasPrefix(line, "我的"):
		return "prose"
	case role == "tool":
		return "tool_output"
	}
	return ""
}
