package privacy

import (
	"regexp"
	"strings"
)

// Keep the lexer local to the right-hand side of an unquoted assignment.
// Unknown syntax uses the original credential rule. No whole code block,
// language or message role ever becomes exempt.
type expression struct {
	text string
	pos  int
}

func (x *expression) rest() string { return x.text[x.pos:] }
func (x *expression) take(s string) bool {
	if !strings.HasPrefix(x.rest(), s) {
		return false
	}
	x.pos += len(s)
	return true
}
func (x *expression) space() {
	for x.pos < len(x.text) && (x.text[x.pos] == ' ' || x.text[x.pos] == '\t') {
		x.pos++
	}
}
func (x *expression) ident() string {
	start := x.pos
	for x.pos < len(x.text) {
		b := x.text[x.pos]
		if !(asciiLetter(b) || b == '_' || x.pos > start && decimal(b)) {
			break
		}
		x.pos++
	}
	return x.text[start:x.pos]
}

// A reference can have a hardcoded fallback even when the lookup
// itself has no sensitive value (Python or, JS ?? and ||).
func (x *expression) reference(ok bool) (int, int, bool) {
	if !ok {
		return 0, 0, false
	}
	x.space()
	if x.take("??") || x.take("||") || x.take("or ") {
		x.space()
		return x.literal()
	}
	return 0, 0, x.pos == len(x.text) || strings.IndexByte("\r\n,;)}", x.text[x.pos]) >= 0 || x.take("//") || x.take("#")
}

// A type must end at a declaration delimiter. For a typed default, inspect
// the initializer instead of masking the type name.
func (x *expression) declaration() bool {
	closing := ""
	if x.take("Option<") {
		closing = ">"
	} else if x.take("Optional[") {
		closing = "]"
	}
	x.take("&")
	switch x.ident() {
	case "String", "string", "str", "SecretString", "SecretStr":
	default:
		return false
	}
	if !x.take(closing) {
		return false
	}
	x.space()
	return x.pos < len(x.text) && strings.IndexByte(",;})=", x.text[x.pos]) >= 0
}

func (x *expression) envName() bool {
	if x.pos == len(x.text) {
		return false
	}
	q := x.text[x.pos]
	if q != '\'' && q != '"' {
		return false
	}
	x.pos++
	return x.ident() != "" && x.take(string(q))
}

var codeLiteral = regexp.MustCompile(`\A` + quotedValue)

// Return the exact source span, preserving escapes and call punctuation.
// An existing redaction marker splits a recheck just after an opening quote.
func (x *expression) literal() (int, int, bool) {
	if x.rest() == `"` || x.rest() == `'` || strings.HasPrefix(x.rest(), `""`) || strings.HasPrefix(x.rest(), `''`) {
		return 0, 0, true
	}
	if pair := codeLiteral.FindStringSubmatchIndex(x.rest()); pair != nil {
		a, b := capturedSpan(pair)
		return x.pos + a, x.pos + b, true
	}
	return 0, 0, false
}

func (x *expression) value() (int, int, bool) {
	// Bound nested constructors and chained calls independently of body size.
	for range 12 {
		x.space()
		if x.pos == len(x.text) {
			break
		}
		if x.text[x.pos] == '"' || x.text[x.pos] == '\'' {
			return x.literal()
		}
		if x.take("$") {
			name := x.ident()
			return x.reference(name != "" && name == strings.ToUpper(name))
		}
		start := x.pos
		first := x.ident()
		if first == "" {
			break
		}
		last := first
		for x.take(".") || x.take("::") {
			last = x.ident()
			if last == "" {
				return 0, 0, false
			}
		}
		name := x.text[start:x.pos]
		if name == "os.environ" && x.take("[") {
			return x.reference(x.envName() && x.take("]"))
		}
		if !x.take("(") {
			if name == first {
				break
			}
			switch first {
			case "env", "process":
				// TypeScript postfix assertion. Still inspect any fallback.
				x.take("!")
				return x.reference((name == "env."+last || name == "process.env."+last) && last == strings.ToUpper(last))
			case "cfg", "config", "settings", "args", "opts", "options", "self", "this", "state":
				return x.reference(secretName.MatchString(last))
			}
			break
		}
		x.space()
		switch name {
		case "getenv", "os.getenv", "os.Getenv", "os.environ.get", "System.getenv", "env::var", "std::env::var":
			if !x.envName() {
				return 0, 0, false
			}
			x.space()
			if x.take(",") {
				continue
			}
		}
		if !x.take(")") {
			continue
		}
		if name == "std::env::var" || name == "env::var" {
			x.take("?")
		}
		if x.take(".") {
			continue
		}
		return x.reference(true)
	}
	return 0, 0, false
}

func codeAssignment(c candidate) (int, int, bool) {
	left := c.text[c.fullStart:c.start]
	prefix := strings.TrimRight(left, " \t")
	if prefix == "" || prefix[0] == '?' || prefix[0] == '&' {
		return 0, 0, false
	}
	x := expression{text: c.text, pos: c.start}
	switch prefix[len(prefix)-1] {
	case ':':
		// RE2 may backtrack to ':' when a Go := value is already masked.
		if c.value() == "=" && len(prefix) == len(left) {
			return 0, 0, true
		}
		if x.declaration() {
			if !x.take("=") {
				return 0, 0, true
			}
			return x.value()
		}
		if len(prefix) == len(left) {
			return 0, 0, false
		}
		x.pos = c.start
	case '=':
		// Compact dotenv values can themselves contain dots and parentheses.
		if len(prefix) == len(left) && !strings.HasSuffix(prefix, " =") && !strings.HasSuffix(prefix, ":=") &&
			!strings.HasPrefix(x.rest(), "os.environ.get(") && !strings.HasPrefix(x.rest(), "os.getenv(") {
			return 0, 0, false
		}
	default:
		return 0, 0, false
	}
	return x.value()
}

// An indexed label followed immediately by a source expression cannot
// match a quoted assignment. For the generic rule reuse the same lexer as
// the full search. Leave ambiguous separators and queries to RE2.
func syntaxOnly(text string, start int, rule anchoredRule) bool {
	i := start
	for i < len(text) && i-start < 24 && (asciiLetter(text[i]) || text[i] == '_' || text[i] == '-') {
		i++
	}
	for i < len(text) && text[i] == ' ' {
		i++
	}
	if i == len(text) || (text[i] != ':' && text[i] != '=') {
		return false
	}
	i++
	if text[i-1] == ':' && i < len(text) && text[i] == '=' {
		i++
	}
	for i < len(text) && text[i] == ' ' {
		i++
	}
	if i == len(text) || !asciiLetter(text[i]) {
		return false
	}
	if rule.full == quotedAssignment {
		return true
	}
	// The indexed API start can also introduce a conversational prefix.
	// A Bearer prefix changes the value start, so defer to the matcher.
	if i+6 <= len(text) && strings.EqualFold(text[i:i+6], "bearer") {
		return false
	}
	a, b, ok := codeAssignment(candidate{text: text, fullStart: start, start: i, end: i})
	return ok && a == b
}
