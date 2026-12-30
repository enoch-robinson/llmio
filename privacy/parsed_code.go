package privacy

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	lex "text/scanner"
)

// Only consult this schema after parsing the binding and its initializer.
func codeBindingKind(name string) string {
	switch name {
	case "token", "TOKEN":
		return "TOKEN"
	case "dbPassword":
		name = "db_password"
	}
	return credentialSchema(name)
}

func (p credentialParser) code(text string) {
	// Never truncate into a comment, literal or unfinished expression.
	if len(text) == 0 || len(text) > 64<<10 || p.emit == nil {
		return
	}
	focused, emit := p.focused, p.emit
	literal := p.literalSink(literalCode)
	bind := func(name string, start, end int, envFallback bool) {
		if end-start <= 2 {
			return
		}
		kind := codeBindingKind(name)
		send := emit
		if focused && text[start] != '`' {
			send = literal
		}
		if kind != "" && (!focused || !ambiguousCredential(name) || kind == "TOKEN" && envFallback) {
			send(kind, "code_literal", start+1, end-1)
		} else if focused {
			raw := text[start+1 : end-1]
			decoded := raw
			if text[start] != '`' && strings.Contains(raw, `\`) {
				if v, err := strconv.Unquote(text[start:end]); err == nil {
					decoded = v
				}
			}
			if raw == decoded {
				send = emit
			}
			parseLiteralRecords(raw, decoded, start+1, send)
		}
	}
	// Parse files and statement lists without accepting Go's error-recovery AST.
	const header = "package p\n"
	const wrapper = header + "func _(){\n"
	src, offset := wrapper+text+"\n}", len(wrapper)
	var first lex.Scanner
	first.Init(strings.NewReader(text))
	invalid := false
	first.Error = func(*lex.Scanner, string) { invalid = true }
	if first.Scan() == lex.Ident {
		switch first.TokenText() {
		case "package":
			src, offset = text, 0
		case "func":
			if first.Scan() == lex.Ident {
				src, offset = header+text, len(header)
			}
		}
	}
	if invalid {
		return
	}
	fs := token.NewFileSet()
	file, err := parser.ParseFile(fs, "", src, parser.SkipObjectResolution)
	if err != nil {
		parseCodeStatements(text, bind)
		return
	}
	visit := func(id *ast.Ident, expr ast.Expr) {
		// JS || with double quotes can also be a syntactically valid Go
		// expression. Require every earlier operand to be a reference.
		binary, fallback := expr.(*ast.BinaryExpr)
		envFallback := false
		if fallback {
			if binary.Op != token.LOR || !codeReferences(binary.X, codeReference) {
				return
			}
			envFallback = focused && codeReferences(binary.X, environmentReference)
			expr = binary.Y
		}
		lit, ok := expr.(*ast.BasicLit)
		if id == nil || !ok || (lit.Kind != token.STRING && !(fallback && lit.Kind == token.CHAR)) {
			return
		}
		start := fs.PositionFor(lit.Pos(), false).Offset - offset
		end := start + len(lit.Value)
		// Go removes CR bytes from raw literal values, not source positions.
		if lit.Value[0] == '`' {
			if fallback || len(lit.Value) == 2 {
				return
			}
			end = start + 2 + strings.IndexByte(text[start+1:], '`')
		}
		bind(id.Name, start, end, envFallback)
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch stmt := n.(type) {
		case *ast.LabeledStmt:
			// A prose or log label followed by an assignment is ambiguous.
			return false
		case *ast.ValueSpec:
			if len(stmt.Names) == len(stmt.Values) {
				for i, name := range stmt.Names {
					visit(name, stmt.Values[i])
				}
			}
		case *ast.AssignStmt:
			if (stmt.Tok == token.ASSIGN || stmt.Tok == token.DEFINE) && len(stmt.Lhs) == len(stmt.Rhs) {
				for i, lhs := range stmt.Lhs {
					id, _ := lhs.(*ast.Ident)
					visit(id, stmt.Rhs[i])
				}
			}
		}
		return true
	})
}

func codeReferences(expr ast.Expr, valid func(ast.Expr) bool) bool {
	for {
		switch n := expr.(type) {
		case *ast.BinaryExpr:
			if n.Op != token.LOR || !valid(n.Y) {
				return false
			}
			expr = n.X
		default:
			return valid(expr)
		}
	}
}

func environmentReference(expr ast.Expr) bool {
	member, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	env, ok := member.X.(*ast.SelectorExpr)
	if !ok || env.Sel.Name != "env" {
		return false
	}
	root, ok := env.X.(*ast.Ident)
	return ok && root.Name == "process"
}

func codeReference(expr ast.Expr) bool {
	for {
		switch n := expr.(type) {
		case *ast.Ident:
			return true
		case *ast.SelectorExpr:
			expr = n.X
		default:
			return false
		}
	}
}

type codeToken struct {
	kind rune
	text string
	pos  int
}

type codeBinding struct {
	name, value codeToken
	envFallback bool
}

// Narrow Rust/JS statement grammar. Parentheses and brackets suppress bindings
// in argument lists; a nested closure body starts its own statement list.
func parseCodeStatements(text string, bind func(string, int, int, bool)) {
	var s lex.Scanner
	s.Init(strings.NewReader(text))
	s.Mode = lex.ScanIdents | lex.ScanStrings | lex.ScanRawStrings | lex.ScanComments | lex.SkipComments
	invalid := false
	s.Error = func(*lex.Scanner, string) { invalid = true }
	var stack []rune
	var stmt []codeToken
	var bindings []codeBinding
	finishStatement := func() {
		if binding, ok := codeStatement(stmt); ok {
			bindings = append(bindings, binding)
		}
		stmt = stmt[:0]
	}
	for {
		k := s.Scan()
		if invalid || len(stack) > 128 {
			return
		}
		t := codeToken{k, s.TokenText(), s.Offset}
		if k == '\'' {
			// JS single-quoted strings are not Go character literals.
			for {
				switch s.Next() {
				case lex.EOF, '\n', '\r':
					return
				case '\\':
					s.Next()
					continue
				case '\'':
				default:
					continue
				}
				break
			}
			t.kind, t.text = lex.String, text[t.pos:s.Pos().Offset]
		}
		var top rune
		if len(stack) != 0 {
			top = stack[len(stack)-1]
		}
		switch k {
		case lex.Ident:
			if top == 0 && len(stmt) > 0 && startsNewStatement(text, stmt[len(stmt)-1], t) {
				finishStatement()
			}
		case '#', '/':
			// Unsupported raw-string delimiters and regex literals cannot
			// safely be treated as ordinary punctuation.
			return
		case '(', '[', '{':
			stack = append(stack, k)
			if k == '{' {
				stmt = stmt[:0]
			}
		case ')', ']', '}':
			if k == ')' && top != '(' || k == ']' && top != '[' || k == '}' && top != '{' {
				return
			}
			stack = stack[:len(stack)-1]
			stmt = stmt[:0]
		case ';', lex.EOF:
			if top == 0 || top == '{' {
				finishStatement()
			}
			if k == lex.EOF {
				if top == 0 && !invalid {
					for _, b := range bindings {
						bind(b.name.text, b.value.pos, b.value.pos+len(b.value.text), b.envFallback)
					}
				}
				return
			}
			continue
		}
		// Keep one overflow token so a long expression cannot become a
		// valid statement by truncation.
		if k != '{' && (top == 0 || top == '{') && len(stmt) <= maxCodeStatement {
			stmt = append(stmt, t)
		}
	}
}

func startsNewStatement(text string, last, next codeToken) bool {
	if last.kind != lex.String {
		return false
	}
	switch next.text {
	case "in", "instanceof", "as", "satisfies":
		return false
	}
	return strings.Contains(text[last.pos+len(last.text):next.pos], "\n")
}

const maxCodeStatement = 128

func codeStatement(ts []codeToken) (binding codeBinding, ok bool) {
	if len(ts) < 3 || len(ts) > maxCodeStatement || ts[len(ts)-1].kind != lex.String {
		return
	}
	value := ts[len(ts)-1]
	// Consume (reference op)* backwards from the final literal. The two
	// punctuation tokens of each operator must be adjacent; JS forbids
	// mixing || and ?? without parentheses.
	ts = ts[:len(ts)-1]
	var op rune
	allEnvironment := true
	for len(ts) >= 3 && (ts[len(ts)-1].kind == '|' || ts[len(ts)-1].kind == '?') {
		right, left := ts[len(ts)-1], ts[len(ts)-2]
		if left.kind != right.kind || left.pos+1 != right.pos || op != 0 && op != right.kind || ts[len(ts)-3].kind != lex.Ident {
			return
		}
		op = right.kind
		refEnd := len(ts) - 2
		original := ts
		ts = ts[:len(ts)-3]
		for len(ts) >= 2 && ts[len(ts)-1].kind == '.' && ts[len(ts)-2].kind == lex.Ident {
			ts = ts[:len(ts)-2]
		}
		ref := original[len(ts):refEnd]
		allEnvironment = allEnvironment && len(ref) == 5 && ref[0].text == "process" && ref[2].text == "env"
	}
	if len(ts) < 2 || ts[len(ts)-1].kind != '=' {
		return
	}
	ts = ts[:len(ts)-1]
	if len(ts) > 1 {
		switch ts[0].text {
		case "let":
			ts = ts[1:]
			if ts[0].text == "mut" {
				ts = ts[1:]
			}
		case "const", "var":
			ts = ts[1:]
		default:
			return
		}
		if len(ts) == 4 && ts[1].kind == ':' && ts[2].kind == '&' && ts[3].text == "str" ||
			len(ts) == 3 && ts[1].kind == ':' && ts[2].text == "string" {
			ts = ts[:1]
		}
	}
	if len(ts) == 1 && ts[0].kind == lex.Ident {
		return codeBinding{ts[0], value, op != 0 && allEnvironment}, true
	}
	return
}
