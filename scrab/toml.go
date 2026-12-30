package main

// toml.go -- minimal, dependency-free TOML reader/writer covering the subset
// Scrab needs: tables, arrays of tables, dotted keys, strings (basic, literal,
// multi-line), ints, floats, bools, arrays, inline tables, dates (kept as
// strings), comments.

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

type Toml = map[string]any

type tomlError struct {
	line int
	msg  string
}

func (e *tomlError) Error() string { return fmt.Sprintf("scrab.toml line %d: %s", e.line, e.msg) }

type tparser struct {
	s    []rune
	i    int
	line int
}

func (p *tparser) errf(f string, a ...any) error {
	return &tomlError{line: p.line, msg: fmt.Sprintf(f, a...)}
}

// ParseTOML parses a TOML document into nested map[string]any.
func ParseTOML(data []byte) (Toml, error) {
	p := &tparser{s: []rune(string(data)), line: 1}
	root := Toml{}
	cur := root
	for {
		p.skipBlank()
		if p.i >= len(p.s) {
			break
		}
		if p.s[p.i] == '[' {
			isArr := p.i+1 < len(p.s) && p.s[p.i+1] == '['
			if isArr {
				p.i += 2
			} else {
				p.i++
			}
			path, err := p.parseKeyPath()
			if err != nil {
				return nil, err
			}
			if p.i >= len(p.s) {
				return nil, p.errf("unterminated table header")
			}
			if isArr {
				if p.s[p.i] != ']' || p.i+1 >= len(p.s) || p.s[p.i+1] != ']' {
					return nil, p.errf("expected ']]'")
				}
				p.i += 2
				m := root
				for _, k := range path[:len(path)-1] {
					n, err := subTable(m, k)
					if err != nil {
						return nil, err
					}
					m = n
				}
				key := path[len(path)-1]
				elems, _ := m[key].([]any)
				nm := Toml{}
				m[key] = append(elems, any(nm))
				cur = nm
			} else {
				if p.s[p.i] != ']' {
					return nil, p.errf("expected ']'")
				}
				p.i++
				m := root
				for _, k := range path {
					n, err := subTable(m, k)
					if err != nil {
						return nil, err
					}
					m = n
				}
				cur = m
			}
			if err := p.expectEOL(); err != nil {
				return nil, err
			}
			continue
		}
		path, err := p.parseKeyPath()
		if err != nil {
			return nil, err
		}
		p.skipInline()
		if p.i >= len(p.s) || p.s[p.i] != '=' {
			return nil, p.errf("expected '=' after key %q", strings.Join(path, "."))
		}
		p.i++
		p.skipInline()
		v, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		if err := setPath(cur, path, v); err != nil {
			return nil, err
		}
		if err := p.expectEOL(); err != nil {
			return nil, err
		}
	}
	return root, nil
}

func subTable(m Toml, k string) (Toml, error) {
	v, ok := m[k]
	if !ok {
		n := Toml{}
		m[k] = any(n)
		return n, nil
	}
	switch t := v.(type) {
	case Toml:
		return t, nil
	case []any:
		if len(t) > 0 {
			if last, ok := t[len(t)-1].(Toml); ok {
				return last, nil
			}
		}
	}
	return nil, fmt.Errorf("key %q is not a table", k)
}

func setPath(m Toml, path []string, v any) error {
	for _, k := range path[:len(path)-1] {
		n, err := subTable(m, k)
		if err != nil {
			return err
		}
		m = n
	}
	k := path[len(path)-1]
	if _, dup := m[k]; dup {
		return fmt.Errorf("duplicate key %q", k)
	}
	m[k] = v
	return nil
}

func (p *tparser) parseKeyPath() ([]string, error) {
	var path []string
	for {
		p.skipInline()
		if p.i >= len(p.s) {
			return nil, p.errf("unexpected end of line in key")
		}
		c := p.s[p.i]
		if c == '"' || c == '\'' {
			s, err := p.parseString()
			if err != nil {
				return nil, err
			}
			path = append(path, s)
		} else {
			start := p.i
			for p.i < len(p.s) && isKeyChar(p.s[p.i]) {
				p.i++
			}
			if p.i == start {
				return nil, p.errf("invalid character %q in key", string(c))
			}
			path = append(path, string(p.s[start:p.i]))
		}
		p.skipInline()
		if p.i < len(p.s) && p.s[p.i] == '.' {
			p.i++
			continue
		}
		break
	}
	return path, nil
}

func isKeyChar(r rune) bool {
	return r == '-' || r == '_' ||
		(r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r > 127
}

func (p *tparser) skipInline() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\t') {
		p.i++
	}
}

func (p *tparser) skipComment() {
	if p.i < len(p.s) && p.s[p.i] == '#' {
		for p.i < len(p.s) && p.s[p.i] != '\n' {
			p.i++
		}
	}
}

func (p *tparser) skipBlank() {
	for p.i < len(p.s) {
		switch p.s[p.i] {
		case ' ', '\t':
			p.i++
		case '\r':
			p.i++
		case '\n':
			p.i++
			p.line++
		case '#':
			p.skipComment()
		default:
			return
		}
	}
}

func (p *tparser) expectEOL() error {
	p.skipInline()
	p.skipComment()
	if p.i >= len(p.s) {
		return nil
	}
	if p.s[p.i] == '\r' {
		p.i++
	}
	if p.i < len(p.s) && p.s[p.i] == '\n' {
		p.i++
		p.line++
		return nil
	}
	return p.errf("expected end of line, found %q", string(p.s[p.i]))
}

func (p *tparser) parseValue() (any, error) {
	if p.i >= len(p.s) {
		return nil, p.errf("unexpected end of line, expected value")
	}
	switch p.s[p.i] {
	case '"', '\'':
		return p.parseString()
	case '[':
		return p.parseArray()
	case '{':
		return p.parseInlineTable()
	}
	start := p.i
	for p.i < len(p.s) && !isValueTerm(p.s[p.i]) {
		p.i++
	}
	tok := strings.TrimSpace(string(p.s[start:p.i]))
	if tok == "" {
		return nil, p.errf("expected value")
	}
	return parseScalar(tok)
}

func isValueTerm(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', ',', ']', '}', '#':
		return true
	}
	return false
}

func parseScalar(tok string) (any, error) {
	switch tok {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	clean := strings.ReplaceAll(tok, "_", "")
	if strings.HasPrefix(clean, "0x") || strings.HasPrefix(clean, "0o") || strings.HasPrefix(clean, "0b") {
		if n, err := strconv.ParseInt(clean, 0, 64); err == nil {
			return n, nil
		}
	}
	if !strings.ContainsAny(clean, "eE.") || looksLikeDate(tok) {
		if n, err := strconv.ParseInt(clean, 10, 64); err == nil {
			return n, nil
		}
	}
	if f, err := strconv.ParseFloat(clean, 64); err == nil && !looksLikeDate(tok) {
		return f, nil
	}
	if looksLikeDate(tok) || looksLikeTime(tok) {
		return tok, nil
	}
	return nil, fmt.Errorf("unsupported value %q", tok)
}

func looksLikeDate(tok string) bool {
	for _, sep := range []string{"-", ":", "T", "Z"} {
		if strings.Contains(tok, sep) {
			digits := 0
			for _, r := range tok {
				if r >= '0' && r <= '9' {
					digits++
				}
			}
			if digits >= 4 {
				return true
			}
		}
	}
	return false
}

func looksLikeTime(tok string) bool { return strings.Count(tok, ":") >= 2 }

func (p *tparser) parseString() (string, error) {
	q := p.s[p.i]
	multi := false
	if p.i+2 < len(p.s) && p.s[p.i+1] == q && p.s[p.i+2] == q {
		multi = true
		p.i += 3
	} else {
		p.i++
	}
	var b strings.Builder
	for p.i < len(p.s) {
		c := p.s[p.i]
		if multi {
			if c == q && p.i+2 < len(p.s) && p.s[p.i+1] == q && p.s[p.i+2] == q {
				p.i += 3
				out := b.String()
				if strings.HasPrefix(out, "\r\n") {
					out = out[2:]
				} else if strings.HasPrefix(out, "\n") {
					out = out[1:]
				}
				return out, nil
			}
		} else if c == q {
			p.i++
			return b.String(), nil
		}
		if c == '\n' {
			if !multi {
				return "", p.errf("newline inside single-line string")
			}
			p.line++
		}
		if c == '\\' && q == '"' {
			p.i++
			if p.i >= len(p.s) {
				return "", p.errf("unterminated escape")
			}
			e := p.s[p.i]
			p.i++
			switch e {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case 'b':
				b.WriteByte('\b')
			case 'f':
				b.WriteByte('\f')
			case '"':
				b.WriteByte('"')
			case '\\':
				b.WriteByte('\\')
			case '\n':
				// line-ending backslash trims following whitespace
				for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\t' || p.s[p.i] == '\n' || p.s[p.i] == '\r') {
					if p.s[p.i] == '\n' {
						p.line++
					}
					p.i++
				}
			case 'u', 'U':
				n := 4
				if e == 'U' {
					n = 8
				}
				if p.i+n > len(p.s) {
					return "", p.errf("bad unicode escape")
				}
				code, err := strconv.ParseUint(string(p.s[p.i:p.i+n]), 16, 32)
				if err != nil {
					return "", p.errf("bad unicode escape")
				}
				p.i += n
				b.WriteRune(rune(code))
			default:
				return "", p.errf("unknown escape \\%s", string(e))
			}
			continue
		}
		b.WriteRune(c)
		p.i++
	}
	return "", p.errf("unterminated string")
}

func (p *tparser) skipArrayBlank() {
	for p.i < len(p.s) {
		switch p.s[p.i] {
		case ' ', '\t', '\r':
			p.i++
		case '\n':
			p.i++
			p.line++
		case '#':
			p.skipComment()
		default:
			return
		}
	}
}

func (p *tparser) parseArray() (any, error) {
	p.i++ // consume '['
	arr := []any{}
	for {
		p.skipArrayBlank()
		if p.i >= len(p.s) {
			return nil, p.errf("unterminated array")
		}
		if p.s[p.i] == ']' {
			p.i++
			return arr, nil
		}
		v, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		arr = append(arr, v)
		p.skipArrayBlank()
		if p.i >= len(p.s) {
			return nil, p.errf("unterminated array")
		}
		switch p.s[p.i] {
		case ',':
			p.i++
		case ']':
			p.i++
			return arr, nil
		default:
			return nil, p.errf("expected ',' or ']' in array, found %q", string(p.s[p.i]))
		}
	}
}

func (p *tparser) parseInlineTable() (any, error) {
	p.i++ // consume '{'
	m := Toml{}
	for {
		p.skipInline()
		if p.i >= len(p.s) {
			return nil, p.errf("unterminated inline table")
		}
		if p.s[p.i] == '}' {
			p.i++
			return m, nil
		}
		path, err := p.parseKeyPath()
		if err != nil {
			return nil, err
		}
		p.skipInline()
		if p.i >= len(p.s) || p.s[p.i] != '=' {
			return nil, p.errf("expected '=' in inline table")
		}
		p.i++
		p.skipInline()
		v, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		if err := setPath(m, path, v); err != nil {
			return nil, err
		}
		p.skipInline()
		if p.i < len(p.s) && p.s[p.i] == ',' {
			p.i++
			continue
		}
		if p.i < len(p.s) && p.s[p.i] == '}' {
			p.i++
			return m, nil
		}
		return nil, p.errf("expected ',' or '}' in inline table")
	}
}

// ---- writer ----

// EncodeTOML renders nested maps/slices as TOML with sorted, stable key order.
func EncodeTOML(m Toml) []byte {
	var b strings.Builder
	emitTable(&b, m, nil, false)
	return []byte(b.String())
}

func sortedKeys(m Toml) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func isSubTable(v any) (Toml, bool) {
	t, ok := v.(Toml)
	return t, ok
}

func isTableArray(v any) ([]any, bool) {
	a, ok := v.([]any)
	if !ok || len(a) == 0 {
		return nil, false
	}
	for _, e := range a {
		if _, ok := e.(Toml); !ok {
			return nil, false
		}
	}
	return a, true
}

func emitTable(b *strings.Builder, m Toml, path []string, isArrayElem bool) {
	keys := sortedKeys(m)
	for _, k := range keys {
		v := m[k]
		if _, ok := isSubTable(v); ok {
			continue
		}
		if _, ok := isTableArray(v); ok {
			continue
		}
		b.WriteString(quoteKey(k))
		b.WriteString(" = ")
		b.WriteString(encodeValue(v))
		b.WriteString("\n")
	}
	for _, k := range keys {
		v := m[k]
		if sub, ok := isSubTable(v); ok {
			np := append(append([]string{}, path...), k)
			b.WriteString("\n[")
			b.WriteString(strings.Join(quotedPath(np), "."))
			b.WriteString("]\n")
			emitTable(b, sub, np, false)
			continue
		}
		if arr, ok := isTableArray(v); ok {
			np := append(append([]string{}, path...), k)
			for _, e := range arr {
				b.WriteString("\n[[")
				b.WriteString(strings.Join(quotedPath(np), "."))
				b.WriteString("]]\n")
				emitTable(b, e.(Toml), np, true)
			}
		}
	}
}

func quotedPath(p []string) []string {
	out := make([]string, len(p))
	for i, k := range p {
		out[i] = quoteKey(k)
	}
	return out
}

func quoteKey(k string) string {
	ok := k != ""
	for _, r := range k {
		if !isKeyChar(r) {
			ok = false
			break
		}
	}
	if ok {
		return k
	}
	return quoteTOML(k)
}

func quoteTOML(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func encodeValue(v any) string {
	switch t := v.(type) {
	case string:
		return quoteTOML(t)
	case bool:
		if t {
			return "true"
		}
		return "false"
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64)
	case []string:
		parts := make([]string, len(t))
		for i, s := range t {
			parts[i] = quoteTOML(s)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case []any:
		parts := make([]string, len(t))
		for i, e := range t {
			parts[i] = encodeValue(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case nil:
		return `""`
	}
	return quoteTOML(fmt.Sprintf("%v", v))
}

// ---- typed accessors ----

func tstr(m Toml, k string) string {
	if v, ok := m[k]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func tstrDefault(m Toml, k, def string) string {
	if s := tstr(m, k); s != "" {
		return s
	}
	return def
}

func tint(m Toml, k string) int64 {
	if v, ok := m[k]; ok {
		switch t := v.(type) {
		case int64:
			return t
		case int:
			return int64(t)
		case float64:
			return int64(t)
		case string:
			if n, err := strconv.ParseInt(t, 10, 64); err == nil {
				return n
			}
		}
	}
	return 0
}

func tbool(m Toml, k string) bool {
	if v, ok := m[k]; ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return false
}

func tstrs(m Toml, k string) []string {
	v, ok := m[k]
	if !ok {
		return nil
	}
	switch t := v.(type) {
	case []any:
		out := make([]string, 0, len(t))
		for _, e := range t {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return t
	case string:
		if t == "" {
			return nil
		}
		return []string{t}
	}
	return nil
}

func tsub(m Toml, k string) Toml {
	if v, ok := m[k]; ok {
		if t, ok := v.(Toml); ok {
			return t
		}
	}
	return Toml{}
}

func tables(m Toml, k string) []Toml {
	v, ok := m[k].([]any)
	if !ok {
		return nil
	}
	out := make([]Toml, 0, len(v))
	for _, e := range v {
		if t, ok := e.(Toml); ok {
			out = append(out, t)
		}
	}
	return out
}
