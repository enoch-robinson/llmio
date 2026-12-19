package privacy

import (
	"regexp"
	"strings"
)

var (
	pidLoopStart   = regexp.MustCompile(`\bfor[ \t]+(?i:p|pid|process_id)[ \t]+in[ \t]+$`)
	pidLoopList    = regexp.MustCompile(`^[1-9]\d{5} [1-9]\d{5} [1-9]\d{5}$`)
	pidLoopEnd     = regexp.MustCompile(`^[ \t]*(?:;|\r?\n)\s*do\s`)
	e2eLabel       = regexp.MustCompile(`(?i)\be2e[- ]([a-z]{2,20})-$`)
	e2eSuffix      = regexp.MustCompile(`^(?:[ \t]|-[a-zA-Z0-9]{3,16}\b)`)
	cardAction     = regexp.MustCompile(`(?i)^(?:pan|cc|credit|debit|account|number|[a-z]*card(?:no|number)?)$`)
	shortCardLabel = regexp.MustCompile(`(?i)\b(?:card|pan)[ \t:="'：]+$`)
)

func (c candidate) developmentNumber() bool {
	left := c.text[max(0, c.start-64):c.start]
	right := c.text[c.end:min(len(c.text), c.end+64)]
	v := c.value()
	switch len(v) {
	case 20:
		return pidLoopList.MatchString(v) && pidLoopStart.MatchString(left) && pidLoopEnd.MatchString(right)
	case 13:
		if !plausibleEpoch(v) || !e2eSuffix.MatchString(right) {
			return false
		}
		label := e2eLabel.FindStringSubmatch(left)
		return label != nil && !cardAction.MatchString(label[1])
	case 16:
		return hasDigits(v, 16) && c.procSignalMask()
	}
	return false
}

const signalField = `(?:SigPnd|ShdPnd|SigBlk|SigIgn|SigCgt):[ \t]+`

var (
	signalLabel = regexp.MustCompile(`^` + signalField + `$`)
	signalLine  = regexp.MustCompile(`^` + signalField + `[0-9a-fA-F]{16}[ \t\r]*$`)
	procStatus  = regexp.MustCompile(`(?:^|[ \t])/proc/(?:self|thread-self|[0-9]+)/status[ \t\r]*$`)
)

// Require a complete status line and corroboration from the immediately
// neighboring line. A signal-like label in arbitrary prose is not enough.
func (c candidate) procSignalMask() bool {
	left := c.text[max(0, c.start-256):c.start]
	line := strings.LastIndexByte(left, '\n') + 1
	if (line == 0 && len(left) != c.start) || !signalLabel.MatchString(left[line:]) {
		return false
	}
	right := c.text[c.end:min(len(c.text), c.end+128)]
	tail, next, more := strings.Cut(right, "\n")
	atEnd := c.end+len(right) == len(c.text)
	if (!more && !atEnd) || strings.Trim(tail, " \t\r") != "" {
		return false
	}
	if line > 0 {
		before := left[:line-1]
		start := strings.LastIndexByte(before, '\n') + 1
		prev := before[start:]
		if (start > 0 || len(left) == c.start) && (signalLine.MatchString(prev) || procStatus.MatchString(prev)) {
			return true
		}
	}
	after, _, complete := strings.Cut(next, "\n")
	return (complete || atEnd) && signalLine.MatchString(after)
}

func zeroCard(v string) bool { return strings.Trim(v, "0 -") == "" }

// All-zero masks pass Luhn, but need an explicit card field. Longer
// textual labels are handled independently by the labeled card rules.
func (c candidate) unmarkedZeroCard() bool {
	return zeroCard(c.value()) && !shortCardLabel.MatchString(c.text[max(0, c.start-64):c.start])
}
