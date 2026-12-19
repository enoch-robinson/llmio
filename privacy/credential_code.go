package privacy

import (
	"regexp"
	"strings"
)

// Keep the lexer local to the right-hand side of an unquoted assignment.
// Unknown syntax uses the original credential rule. No whole code block,
// language or message role ever becomes exempt.
type expression struct {
	text  string
	pos   int
	steps int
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

func (x *expression) atBoundary() bool {
	return x.pos == len(x.text) || strings.IndexByte("\r\n,;)}", x.text[x.pos]) >= 0
}

// A reference can have a hardcoded fallback even when the lookup
// itself has no sensitive value (Python or, JS ?? and ||).
func (x *expression) reference(ok bool) (int, int, bool) {
	if !ok {
		return 0, 0, false
	}
	x.space()
	if x.take("??") || x.take("||") || x.take("or ") || x.take("or\t") {
		// Chained lookups share the same step limit as nested calls.
		return x.value()
	}
	return 0, 0, x.atBoundary() || x.take("//") || x.take("#")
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
	return x.pos == len(x.text) || strings.IndexByte(",;})=\r\n", x.text[x.pos]) >= 0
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

// Only a complete lookup is syntax. Keep unknown arguments eligible for
// credential detection, including the second argument of a header lookup.
var headerLookup = regexp.MustCompile(`\A(?:"[a-zA-Z0-9_-]{1,80}"|'[a-zA-Z0-9_-]{1,80}')`)
var propertyLookup = regexp.MustCompile(`\A"[a-zA-Z_][a-zA-Z0-9_.-]{0,127}"`)
var workflowLookup = regexp.MustCompile(`\A\$\{\{[ \t]*(?:secrets|env|vars|inputs|github)\.[A-Za-z_][A-Za-z0-9_]*[ \t]*`)

func workflowValue(text string, start int) (int, int, bool) {
	pair := workflowLookup.FindStringIndex(text[start:])
	if pair == nil {
		return 0, 0, false
	}
	x := expression{text: text, pos: start + pair[1]}
	if x.take("||") {
		x.space()
		return x.literal()
	}
	return x.reference(x.take("}}"))
}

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
	for x.steps < 12 {
		x.steps++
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
		if first == "await" && (x.take(" ") || x.take("\t")) {
			continue
		}
		last := first
		for x.take(".") || x.take("::") {
			last = x.ident()
			if last == "" {
				return 0, 0, false
			}
		}
		name := x.text[start:x.pos]
		if (name == "None" || name == "null" || name == "nil") &&
			(x.pos == len(x.text) || strings.IndexByte(" \t\r\n,;)}", x.text[x.pos]) >= 0) {
			return x.reference(true)
		}
		if (name == "os.environ" || name == "process.env") && x.take("[") {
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
		lookup := false
		switch name {
		case "System.getProperty":
			if pair := propertyLookup.FindStringIndex(x.rest()); pair != nil {
				x.pos += pair[1]
				lookup = true
			}
		case "getenv", "os.getenv", "os.Getenv", "os.environ.get", "System.getenv", "env::var", "std::env::var":
			lookup = x.envName()
			if !lookup {
				return 0, 0, false
			}
		case "headers.get", "request.headers.get", "context.request.headers.get", "req.headers.get":
			if pair := headerLookup.FindStringIndex(x.rest()); pair != nil {
				x.pos += pair[1]
				lookup = true
			}
		}
		if lookup {
			x.space()
			if x.take(",") {
				if name == "os.getenv" {
					x.space()
					if x.take("default") {
						x.space()
						if !x.take("=") {
							return 0, 0, false
						}
					}
				}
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

func comparisonSpace(b byte) bool { return b == ' ' || b == '\t' }

// Non-whitespace comparisons need an explicit source boundary so compact
// configuration and URL query values keep their existing handling.
func comparisonBoundary(c candidate, end int) bool {
	left := strings.TrimRight(c.text[:c.fullStart], " \t")
	if left == "" || strings.IndexByte("([{,;!&|?:", left[len(left)-1]) < 0 {
		return false
	}
	rest := strings.TrimLeft(c.text[end:], " \t")
	if rest == "" {
		return strings.IndexByte("([{", left[len(left)-1]) >= 0
	}
	return strings.IndexByte(")]};,?:", rest[0]) >= 0 ||
		strings.HasPrefix(rest, "&&") || strings.HasPrefix(rest, "||")
}

// The assignment regexp consumed the first '='. Recognize only == and ===,
// then reuse the expression lexer so determinable literals stay protected.
func comparisonCandidate(c candidate, x expression) (int, int, bool) {
	if c.start <= 0 || c.start > len(c.text) || c.text[c.start-1] != '=' {
		return 0, 0, false
	}
	if c.fullStart < len(c.text) && (c.text[c.fullStart] == '?' || c.text[c.fullStart] == '&') ||
		c.fullStart > 0 && (c.text[c.fullStart-1] == '?' || c.text[c.fullStart-1] == '&') {
		return 0, 0, false
	}
	if !(x.take("==") || x.take("=")) || x.pos < len(x.text) && x.text[x.pos] == '=' {
		return 0, 0, false
	}
	spaced := c.start >= 2 && comparisonSpace(c.text[c.start-2]) &&
		x.pos < len(x.text) && comparisonSpace(x.text[x.pos])
	accept := func(end int) bool { return spaced || comparisonBoundary(c, end) }
	x.space()
	for spaced && x.pos < len(x.text) && strings.IndexByte("(!", x.text[x.pos]) >= 0 {
		x.pos++
		x.space()
	}
	var a, b, end int
	if x.pos < len(x.text) && decimal(x.text[x.pos]) {
		a = x.pos
		for x.pos < len(x.text) && decimal(x.text[x.pos]) {
			x.pos++
		}
		if x.pos < len(x.text) && (asciiLetter(x.text[x.pos]) || x.text[x.pos] == '_') {
			return 0, 0, false
		}
		b, end = x.pos, x.pos
	} else {
		saved := x
		if la, lb, ok := x.value(); ok {
			a, b, end = la, lb, x.pos
			if a < b {
				end = b + 1
			}
			if a == b && x.pos < len(x.text) && (x.text[x.pos] == '"' || x.text[x.pos] == '\'') {
				return 0, 0, true
			}
		} else {
			x = saved
			if x.ident() != "" {
				for x.take(".") && x.ident() != "" {
				}
			}
			end = x.pos
		}
	}
	if !accept(end) {
		return 0, 0, false
	}
	if a < b {
		return a, b, true
	}
	return 0, 0, true
}

// The indexed label may start in the middle of a camelCase identifier.
// Recover the destination field, including JavaScript private members.
func (x expression) memberCopy(eq int) (int, int, bool) {
	left := strings.TrimRight(x.text[:eq], " \t")
	i := len(left)
	for i > 0 && (asciiLetter(left[i-1]) || decimal(left[i-1]) || left[i-1] == '_') {
		i--
	}
	if i == len(left) || decimal(left[i]) {
		return 0, 0, false
	}
	field := left[i:]
	private := i > 0 && left[i-1] == '#'
	if private {
		i--
	}
	if i < 2 || left[i-1] != '.' || !(asciiLetter(left[i-2]) || left[i-2] == '_' || decimal(left[i-2])) {
		return 0, 0, false
	}
	dot := i - 1
	receiverStart := dot
	for receiverStart > 0 {
		b := left[receiverStart-1]
		if asciiLetter(b) || decimal(b) || b == '_' || b == '$' || b == '#' || b == '.' {
			receiverStart--
			continue
		}
		break
	}
	receiver := left[receiverStart:dot]
	if receiver == "" || receiver[0] == '.' || receiver[len(receiver)-1] == '.' {
		return 0, 0, false
	}
	// Matching field names alone also occur in dotted configuration.
	// Require an expression boundary with independent evidence of code.
	if x.ident() == "" || !x.take(".") {
		return 0, 0, false
	}
	for {
		x.take("#")
		part := x.ident()
		if part == "" {
			return 0, 0, false
		}
		if !x.take(".") {
			if part != field {
				return 0, 0, false
			}
			break
		}
	}
	x.space()
	rest := x.rest()
	semicolon := strings.HasPrefix(rest, ";") || strings.HasPrefix(rest, "??") || strings.HasPrefix(rest, "||")
	if !private && !semicolon {
		if x.pos < len(x.text) && strings.IndexByte("\r\n})//#", x.text[x.pos]) < 0 {
			return 0, 0, false
		}
		// Dotted configuration can also copy the same field name. Without
		// a terminator, require an explicit spaced assignment plus either a
		// multi-segment camelCase sensitive member or local source context.
		if !spacedAssignment(x.text, eq) || !(camelSensitiveMember(field) || memberSourceContext(x.text, eq, receiver)) {
			return 0, 0, false
		}
	}
	return x.reference(true)
}

func spacedAssignment(text string, eq int) bool {
	return eq > 0 && eq+1 < len(text) &&
		(text[eq-1] == ' ' || text[eq-1] == '\t') &&
		(text[eq+1] == ' ' || text[eq+1] == '\t')
}

func camelSensitiveMember(field string) bool {
	transition := false
	for i := 1; i < len(field); i++ {
		if field[i] >= 'A' && field[i] <= 'Z' &&
			(field[i-1] >= 'a' && field[i-1] <= 'z' || decimal(field[i-1])) {
			transition = true
			break
		}
	}
	return transition && assignmentEnd.MatchString(field)
}

func assignmentLineBounds(text string, eq int) (start, end int) {
	start = strings.LastIndexByte(text[:eq], '\n') + 1
	end = len(text)
	if i := strings.IndexByte(text[eq:], '\n'); i >= 0 {
		end = eq + i
	}
	return start, end
}

func leadingIndent(line string) int {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return i
}

var memberFuncHeader = regexp.MustCompile(`\A(?:` +
	`(?:(?:export|default|async)[ \t]+)*function\b[^{}]*\{` +
	`|(?:export[ \t]+)?(?:const|let|var)[ \t]+[A-Za-z_$][A-Za-z0-9_$]*[ \t]*=[ \t]*(?:async[ \t]+)?(?:\([^)]*\)|[A-Za-z_$][A-Za-z0-9_$]*)[ \t]*=>[^{}]*\{` +
	`|(?:(?:public|private|protected|static|async|get|set|override)[ \t]+)*[A-Za-z_$][A-Za-z0-9_$]*[ \t]*\([^)]*\)[ \t]*(?::[^{}]+)?\{` +
	`)\z`)

func functionHeader(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "def ") || strings.HasPrefix(trimmed, "async def ") {
		if i := strings.IndexByte(trimmed, '#'); i >= 0 {
			trimmed = strings.TrimSpace(trimmed[:i])
		}
		return strings.HasSuffix(trimmed, ":")
	}
	for _, kw := range []string{"if", "for", "while", "switch", "catch", "with"} {
		if strings.HasPrefix(trimmed, kw) {
			if rest := strings.TrimLeft(trimmed[len(kw):], " \t"); strings.HasPrefix(rest, "(") {
				return false
			}
		}
	}
	return memberFuncHeader.MatchString(trimmed)
}

func previousLine(text string, lineStart int) (string, int, bool) {
	if lineStart == 0 {
		return "", 0, false
	}
	end := lineStart - 1
	if end > 0 && text[end-1] == '\r' {
		end--
	}
	limit := max(0, end-512)
	j := strings.LastIndexByte(text[limit:end], '\n')
	if j < 0 {
		if limit > 0 {
			return "", 0, false
		}
		line := text[:end]
		return line, leadingIndent(line), true
	}
	line := text[limit+j+1 : end]
	return line, leadingIndent(line), true
}

var constructionCall = regexp.MustCompile(`\A[A-Za-z_$][A-Za-z0-9_$]*(?:\.[A-Za-z_$][A-Za-z0-9_$]*)*[ \t]*\(`)

func declaresReceiver(line, receiver string) bool {
	line = strings.TrimSpace(line)
	if receiver == "" || line == "" {
		return false
	}
	for _, kw := range []string{"export ", "const ", "let ", "var "} {
		if strings.HasPrefix(line, kw) {
			line = strings.TrimSpace(line[len(kw):])
			break
		}
	}
	if !strings.HasPrefix(line, receiver) {
		return false
	}
	rest := line[len(receiver):]
	if rest == "" {
		return false
	}
	switch rest[0] {
	case ' ', '\t', ':', '=':
	default:
		return false
	}
	rest = strings.TrimLeft(rest, " \t")
	switch {
	case strings.HasPrefix(rest, "=="):
		return false
	case strings.HasPrefix(rest, "="):
		rest = rest[1:]
	case strings.HasPrefix(rest, ":"):
		rest = rest[1:]
		eq := strings.IndexByte(rest, '=')
		if eq < 0 || strings.HasPrefix(rest[eq:], "==") {
			return false
		}
		rest = rest[eq+1:]
	default:
		return false
	}
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return false
	}
	if strings.HasPrefix(rest, "{") || strings.HasPrefix(rest, "[") ||
		strings.HasPrefix(rest, "new ") || strings.HasPrefix(rest, "await ") {
		return true
	}
	return constructionCall.MatchString(rest)
}

func memberSourceContext(text string, eq int, receiver string) bool {
	start, end := assignmentLineBounds(text, eq)
	prev, prevIndent, ok := previousLine(text, start)
	if !ok {
		return false
	}
	trimmed := strings.TrimSpace(prev)
	if trimmed == "" {
		return false
	}
	curIndent := leadingIndent(text[start:end])
	if curIndent > 0 && curIndent > prevIndent && functionHeader(trimmed) {
		return true
	}
	return declaresReceiver(trimmed, receiver)
}

var (
	rustTokenType = regexp.MustCompile(`\b[A-Z][A-Za-z0-9]*[a-z]Token:\z`)
	rustBinding   = regexp.MustCompile(`\blet[ \t]+([A-Za-z_][A-Za-z0-9_]*)[ \t]*=\z`)
	localBinding  = regexp.MustCompile(`\b(?:const|let|var)[ \t]+[A-Za-z_][A-Za-z0-9_]*[ \t]*(?::[ \t]*string[ \t]*)?=\z`)
)

// Only the Option receiver and closure opener are syntax. The body remains
// visible to the normal credential rules, including assignments inside it.
func (x expression) rustOption(eqEnd int) bool {
	name := x.ident()
	if name == "" || !x.take(".ok_or_else(") {
		return false
	}
	x.space()
	if !x.take("||") {
		return false
	}
	x.space()
	if !x.take("{") {
		return false
	}
	binding := rustBinding.FindStringSubmatch(x.text[max(0, eqEnd-128):eqEnd])
	return binding != nil && binding[1] == name
}

// A Ref.current read needs a local declaration, not just a dotted value.
// Keep the caller's cursor intact if this isn't a complete reference.
func (x expression) localRef(eqEnd int) (int, int, bool) {
	x.space()
	name := x.ident()
	if len(name) <= 3 || !strings.HasSuffix(name, "Ref") || !(x.take(".current") || x.take("?.current")) {
		return 0, 0, false
	}
	x.take("!") // TypeScript non-null assertion
	return x.reference(localBinding.MatchString(x.text[max(0, eqEnd-128):eqEnd]))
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
		// The label can be the tail of a Rust type, with the first colon
		// of :: consumed as an assignment. Only accept an empty constructor.
		ctor := x
		if ctor.take(":new()") && rustTokenType.MatchString(c.text[max(0, c.start-128):c.start]) {
			ctor.space()
			return 0, 0, ctor.atBoundary()
		}
		// ${TOKEN:-value} is also seen as an inner "TOKEN: -value"
		// assignment. Both matches must refer to the same literal, never
		// the '-' operator left behind when rechecking a masked value.
		if strings.HasPrefix(x.rest(), "-") {
			left := max(0, c.fullStart-96)
			i := strings.LastIndex(c.text[left:c.fullStart], "${")
			if i >= 0 && envDefaultPrefix.MatchString(c.text[left+i:c.start+1]) {
				base := left + i
				if x.rest() == "-" {
					return 0, 0, true
				}
				if pair := envDefault.FindStringSubmatchIndex(c.text[base:]); pair != nil {
					a, b := capturedSpan(pair)
					return base + a, base + b, true
				}
			}
		}
		// RE2 may backtrack to ':' when a Go := value is already masked.
		if c.value() == "=" && len(prefix) == len(left) {
			return 0, 0, true
		}
		if x.declaration() {
			if !x.take("=") {
				return 0, 0, true
			}
			if a, b, ok := x.localRef(x.pos); ok {
				return a, b, true
			}
			return x.value()
		}
		if len(prefix) == len(left) {
			return 0, 0, false
		}
		x.pos = c.start
	case '=':
		if x.rustOption(c.fullStart + len(prefix)) {
			return 0, 0, true
		}
		if a, b, ok := comparisonCandidate(c, x); ok {
			return a, b, true
		}
		if a, b, ok := x.memberCopy(c.fullStart + len(prefix) - 1); ok {
			return a, b, true
		}
		if a, b, ok := x.localRef(c.fullStart + len(prefix)); ok {
			return a, b, true
		}
		// Compact dotenv values can themselves contain dots and parentheses.
		if len(prefix) == len(left) && !strings.HasSuffix(prefix, " =") && !strings.HasSuffix(prefix, ":=") &&
			!strings.HasPrefix(x.rest(), "os.environ.get(") && !strings.HasPrefix(x.rest(), "os.getenv(") &&
			!strings.HasPrefix(x.rest(), "os.environ[") && !strings.HasPrefix(x.rest(), "process.env[") &&
			!strings.HasPrefix(x.rest(), "process.env.") && !strings.HasPrefix(x.rest(), "System.getProperty(") &&
			!strings.HasPrefix(x.rest(), "await ") {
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
	// Let the outer assignment consume Credential:: before the index sees
	// its first colon as a second assignment. value checks the arguments.
	if strings.HasPrefix(text[i:], "Credential::") {
		return false
	}
	// A redaction marker can split a constructor at its opening quote.
	// Let the full assignment consume the nested Token: label on recheck.
	if strings.HasSuffix(text[i:], `::new("`) || strings.HasSuffix(text[i:], `::new('`) {
		return false
	}
	a, b, ok := codeAssignment(candidate{text: text, fullStart: start, start: i, end: i})
	return ok && a == b
}
