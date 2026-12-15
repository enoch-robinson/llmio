package privacy

import (
	"regexp"
	"strings"
	"time"
)

// Negative evidence applies to a candidate, never a whole line or role.
// Look at complete version hosts, not prefixes of domains or IPv4 addresses.
const pseudoVersion = `v\d+\.\d+\.\d+-(?:0\.)?\d{14}-[0-9a-f]{12}`

var (
	versionHost = regexp.MustCompile(`(?i)^(?:` + pseudoVersion + `|v?\d+\.(?:x|\d+(?:\.(?:\d+|x))?)(?:-(?:\d+|(?:alpha|beta|rc|next|dev|preview|snapshot|canary)(?:\.?\d+)?))?)$`)
	actionUse   = regexp.MustCompile(`(?:^|[ \t-])uses:[ \t]*["']?[a-zA-Z0-9_.-]+/[a-zA-Z0-9_./-]+$`)
	actionRef   = regexp.MustCompile(`^(?:v\d+|stable|latest|main|[0-9a-f]{40})$`)
	connection  = regexp.MustCompile(`(?i)(?:\b(?:ssh|scp|sftp|rsync)\s+(?:[^@\r\n]{0,64}\s+)?|://|(?:email|e-mail|host|hostname)[ \t]*[:=][ \t]*["']?)$`)
)

func (r *ruleScan) versionReference(start, at, end int) bool {
	host := strings.TrimSuffix(r.text[at+1:end], ".")
	if len(host) == 0 || len(host) > 128 {
		return false
	}
	path := r.text[max(0, at-128):at]
	if strings.Contains(path, "/") && actionRef.MatchString(host) && (r.key == "uses" || actionUse.MatchString(path)) {
		return true
	}
	if !decimal(host[0]) && host[0] != 'v' && host[0] != 'V' || !versionHost.MatchString(host) {
		return false
	}
	switch strings.ToLower(r.key) {
	case "email", "e-mail", "host", "hostname":
		return false
	}
	return !connection.MatchString(r.text[max(0, start-96):start])
}

// A unit or field must belong directly to the number. Do not infer a
// timestamp from length alone, or from a label elsewhere in a log line.
func (c candidate) numericField(key string) string {
	if c.start == 0 && c.end == len(c.text) {
		return strings.ToLower(key)
	}
	left := strings.TrimRight(c.text[max(0, c.start-64):c.start], " \t\"'")
	if !strings.HasSuffix(left, ":") && !strings.HasSuffix(left, "=") {
		return ""
	}
	return adjacentLabel(c.text, "", c.start)
}

func (c candidate) numericMetadata(key string) bool {
	v := c.value()
	n := len(v)
	if !hasDigits(v, n) {
		return c.metricTimestamp()
	}
	if n != 13 && n != 14 && n != 16 && n != 19 {
		return false
	}
	field := c.numericField(key)
	switch field {
	case "build_id", "buildid":
		if n != 14 || !strings.HasPrefix(v, "20") {
			return false
		}
		_, err := time.Parse("20060102150405", v)
		return err == nil
	case "request_id", "requestid", "snowflake_id", "snowflakeid":
		// Narrow heuristic for 19-digit distributed request IDs. Their
		// epoch is application-specific; never generalize to arbitrary IDs.
		return n == 19 && v[0] == '1'
	}
	if n == 14 || !plausibleEpoch(v) {
		return false
	}
	switch field {
	case "timestamp_ms", "timestampms", "unix_ms", "unixmilli":
		return n == 13
	case "timestamp_us", "timestampus", "unix_us", "unixmicro":
		return n == 16
	case "timestamp_ns", "timestampns", "unix_ns", "unixnano":
		return n == 19
	case "timestamp", "created_at", "updated_at":
		return true
	}
	return n == 13 && c.metricTimestamp()
}

func plausibleEpoch(digits string) bool {
	return digits[:10] >= "1000000000" && digits[:10] < "4102444800"
}

// Prometheus text format: a sample and its timestamp can form a single
// Luhn-valid match. Require the entire line and a conventional metric suffix.
var metricSample = regexp.MustCompile(`^[ \t]*[a-zA-Z_:][a-zA-Z0-9_:]*_(?:total|count|sum|bucket|bytes|seconds)(?:\{[^{}\r\n]*\})?[ \t]+[-+]?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?[ \t]+$`)

func (c candidate) metricTimestamp() bool {
	start := c.end - 13
	if start <= 0 || c.text[start-1] != ' ' && c.text[start-1] != '\t' ||
		!hasDigits(c.text[start:c.end], 13) || !plausibleEpoch(c.text[start:c.end]) {
		return false
	}
	if c.end < len(c.text) && c.text[c.end] != '\n' && c.text[c.end] != '\r' {
		return false
	}
	left := max(0, start-512)
	line := strings.LastIndexByte(c.text[left:start], '\n')
	return (left == 0 || line >= 0) && metricSample.MatchString(c.text[left+line+1:start])
}

var moduleVersion = regexp.MustCompile(`(?:^|[@/ \t\r\n])` + pseudoVersion + `(?:$|[/+ \t\r\n"'])`)

func (c candidate) moduleTimestamp() bool {
	// The final patch digit(s) and timestamp may look like a grouped card.
	if c.start == 0 || c.text[c.start-1] != '.' || c.end >= len(c.text) || c.text[c.end] != '-' {
		return false
	}
	left := max(0, c.start-40)
	pair := moduleVersion.FindStringIndex(c.text[left:min(len(c.text), c.end+14)])
	return pair != nil && left+pair[0] < c.start && left+pair[1] > c.end
}

// ps aux: %MEM's fractional digit and VSZ/RSS can pass Luhn together.
// For a truncated row require the terminal, process state and start time.
var (
	processColumns = regexp.MustCompile(`(?:^|[ \t])\d+[ \t]+\d+\.\d+[ \t]+\d+\.$`)
	memoryColumns  = regexp.MustCompile(`^\d \d+ \d+$`)
	processTail    = regexp.MustCompile(`^[ \t]+(?:\?|pts/\d+|tty\d+)[ \t]+[RSDTIZ][+<NsLl]*[ \t]+\d\d:\d\d\b`)
)

func (c candidate) processMemory() bool {
	if c.start < 2 || c.text[c.start-1] != '.' || !decimal(c.text[c.start-2]) || !memoryColumns.MatchString(c.value()) {
		return false
	}
	return processColumns.MatchString(c.text[max(0, c.start-64):c.start]) ||
		processTail.MatchString(c.text[c.end:min(len(c.text), c.end+48)])
}

var hexOctet = regexp.MustCompile(`^[a-fA-F0-9]{2}$`)

func macCandidate(c candidate) (int, int) {
	// A longer octet chain is not a six-octet MAC address.
	sep := c.text[c.start+2]
	if c.end+3 <= len(c.text) && c.text[c.end] == sep && hexOctet.MatchString(c.text[c.end+1:c.end+3]) ||
		c.start >= 3 && (c.start == 3 || c.text[c.start-4] == sep) && c.text[c.start-1] == sep && hexOctet.MatchString(c.text[c.start-3:c.start-1]) {
		return 0, 0
	}
	return c.start, c.end
}
