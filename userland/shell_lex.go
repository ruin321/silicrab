package main

// shell lexer.  Expansions are *not* evaluated here: a word is kept as a list
// of parts, and each part is either literal text or a `$...` expression that is
// evaluated at execution time (so `x=5; echo $x` sees the value).

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

type part struct {
	text   string
	expr   string // non-empty: a `$` expansion, evaluated at run time
	quoted bool   // from quotes or a backslash escape: no splitting, no globbing
	split  bool   // unquoted expansion: subject to field splitting
}

type token struct {
	kind int
	op   string
	word []part
	text string // literal text, for keyword detection ("" if the word expands)
	line int
}

const (
	tkWord = iota
	tkOp
	tkNewline
	tkEOF
)

var operators = []string{"&&", "||", ";;", ">>", "<<", ";", "&", "|", "(", ")", "<", ">"}

type heredocBody struct {
	body   string
	expand bool
}

type lexer struct {
	src  string
	pos  int
	line int
	sh   *shell
}

func newLexer(src string, sh *shell) *lexer {
	rewritten, bodies, err := preprocessHeredocs(src)
	if err != nil {
		rewritten = src
		bodies = nil
	}
	sh.heredocs = bodies
	return &lexer{src: rewritten, line: 1, sh: sh}
}

func (l *lexer) next() token {
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		if c == ' ' || c == '\t' || c == '\r' {
			l.pos++
			continue
		}
		if c == '\\' && l.pos+1 < len(l.src) && l.src[l.pos+1] == '\n' {
			l.pos += 2
			l.line++
			continue
		}
		if c == '#' {
			for l.pos < len(l.src) && l.src[l.pos] != '\n' {
				l.pos++
			}
			continue
		}
		break
	}
	if l.pos >= len(l.src) {
		return token{kind: tkEOF, line: l.line}
	}
	c := l.src[l.pos]
	if c == '\n' {
		l.pos++
		line := l.line
		l.line++
		return token{kind: tkNewline, op: "\n", line: line}
	}
	for _, op := range operators {
		if strings.HasPrefix(l.src[l.pos:], op) {
			l.pos += len(op)
			return token{kind: tkOp, op: op, line: l.line}
		}
	}
	return l.lexWord()
}

func (l *lexer) lexWord() token {
	var parts []part
	line := l.line

	addText := func(text string, quoted bool) {
		if text == "" {
			return
		}
		if n := len(parts); n > 0 && parts[n-1].expr == "" && parts[n-1].quoted == quoted {
			parts[n-1].text += text
			return
		}
		parts = append(parts, part{text: text, quoted: quoted})
	}
	addExpr := func(expr string, quoted bool) {
		parts = append(parts, part{expr: expr, quoted: quoted, split: !quoted})
	}
	markEmpty := func() {
		if len(parts) == 0 {
			parts = append(parts, part{text: "", quoted: true})
		}
	}

	for l.pos < len(l.src) {
		c := l.src[l.pos]
		switch c {
		case ' ', '\t', '\r', '\n':
			goto done
		case ';', '&', '|', '(', ')', '<', '>':
			if len(parts) == 0 {
				return l.next()
			}
			goto done
		case '\\':
			if l.pos+1 < len(l.src) {
				l.pos++
				if l.src[l.pos] == '\n' {
					l.line++
				} else {
					addText(string(l.src[l.pos]), true)
				}
			}
			l.pos++
		case '\'':
			l.pos++
			start := l.pos
			for l.pos < len(l.src) && l.src[l.pos] != '\'' {
				if l.src[l.pos] == '\n' {
					l.line++
				}
				l.pos++
			}
			if start == l.pos {
				markEmpty()
			} else {
				addText(l.src[start:l.pos], true)
			}
			if l.pos < len(l.src) {
				l.pos++
			}
		case '"':
			l.pos++
			empty := true
			for l.pos < len(l.src) && l.src[l.pos] != '"' {
				ch := l.src[l.pos]
				if ch == '\\' && l.pos+1 < len(l.src) {
					nx := l.src[l.pos+1]
					switch nx {
					case '$', '`', '"', '\\':
						addText(string(nx), true)
						empty = false
						l.pos += 2
						continue
					case '\n':
						l.pos += 2
						l.line++
						continue
					}
				}
				if ch == '`' {
					l.pos++
					addExpr(l.scanBacktick(), true)
					empty = false
					continue
				}
				if ch == '$' {
					l.pos++
					addExpr(l.scanExpr(), true)
					empty = false
					continue
				}
				if ch == '\n' {
					l.line++
				}
				addText(string(ch), true)
				empty = false
				l.pos++
			}
			if empty {
				markEmpty()
			}
			if l.pos < len(l.src) {
				l.pos++
			}
		case '$':
			l.pos++
			addExpr(l.scanExpr(), false)
		case '`':
			l.pos++
			addExpr(l.scanBacktick(), false)
		case '~':
			if len(parts) == 0 {
				nx := byte(0)
				if l.pos+1 < len(l.src) {
					nx = l.src[l.pos+1]
				}
				if nx == 0 || nx == '/' || strings.ContainsRune(" \t\n;&|", rune(nx)) {
					if home := os.Getenv("HOME"); home != "" {
						addText(home, true)
						l.pos++
						continue
					}
				}
			}
			addText("~", false)
			l.pos++
		default:
			start := l.pos
			for l.pos < len(l.src) && !strings.ContainsRune(" \t\r\n;&|()<>'\"$\\`", rune(l.src[l.pos])) {
				l.pos++
			}
			addText(l.src[start:l.pos], false)
		}
	}
done:
	text := ""
	for _, p := range parts {
		if p.expr != "" {
			text = "\x00" // an expanding word is never a keyword
			break
		}
		text += p.text
	}
	return token{kind: tkWord, word: parts, text: text, line: line}
}

// scanBacktick reads a `cmd` substitution; the position is just past the
// opening backtick. It returns the same "(" + cmd + ")" shape as $(cmd), so the
// executor can run both with one code path.
func (l *lexer) scanBacktick() string {
	var b strings.Builder
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		if c == '`' {
			l.pos++
			return "(" + b.String() + ")"
		}
		if c == '\\' && l.pos+1 < len(l.src) {
			nx := l.src[l.pos+1]
			if nx == '`' || nx == '\\' || nx == '$' {
				b.WriteByte(nx)
				l.pos += 2
				continue
			}
		}
		if c == '\n' {
			l.line++
		}
		b.WriteByte(c)
		l.pos++
	}
	return ""
}

// scanExpr reads one `$` expression; the position is just past the '$'.
func (l *lexer) scanExpr() string {
	if l.pos >= len(l.src) {
		return ""
	}
	c := l.src[l.pos]
	switch c {
	case '{':
		end := strings.IndexByte(l.src[l.pos:], '}')
		if end < 0 {
			return ""
		}
		name := l.src[l.pos+1 : l.pos+end]
		l.pos += end + 1
		return "{" + name + "}"
	case '(':
		j := substEnd(l.src, l.pos)
		if j < 0 {
			return ""
		}
		cmd := l.src[l.pos+1 : j]
		l.pos = j + 1
		return "(" + cmd + ")"
	}
	if strings.ContainsRune("?#$@*!0", rune(c)) {
		l.pos++
		return string(c)
	}
	if c >= '1' && c <= '9' {
		l.pos++
		return string(c)
	}
	start := l.pos
	for l.pos < len(l.src) && isAlnum(l.src[l.pos]) {
		l.pos++
	}
	if start == l.pos {
		return ""
	}
	return l.src[start:l.pos]
}

// substEnd finds the index of the ')' that closes the '(' at start, ignoring
// parens that sit inside quotes: `tr -d ')'` must not end the substitution.
func substEnd(src string, start int) int {
	depth := 0
	for j := start; j < len(src); j++ {
		switch src[j] {
		case '\\':
			j++ // skip the escaped byte, whatever it is
		case '\'':
			j++
			for j < len(src) && src[j] != '\'' {
				j++
			}
		case '"':
			j++
			for j < len(src) && src[j] != '"' {
				if src[j] == '\\' {
					j++
				}
				j++
			}
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return -1
}

func isAlnum(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// evalExpr evaluates a `$...` expression at run time.
func (sh *shell) evalExpr(expr string) string {
	if expr == "" {
		return "$"
	}
	switch {
	case strings.HasPrefix(expr, "{"):
		return sh.specialVar(strings.TrimSuffix(strings.TrimPrefix(expr, "{"), "}"))
	case strings.HasPrefix(expr, "("):
		return runCapture(strings.TrimSuffix(strings.TrimPrefix(expr, "("), ")"))
	}
	return sh.specialVar(expr)
}

func (sh *shell) specialVar(name string) string {
	switch name {
	case "?":
		return strconv.Itoa(sh.last)
	case "#":
		return strconv.Itoa(len(sh.args))
	case "$":
		return strconv.Itoa(os.Getpid())
	case "0":
		return "sx"
	case "!":
		return ""
	case "@", "*":
		return strings.Join(sh.args, " ")
	}
	if len(name) == 1 && name[0] >= '1' && name[0] <= '9' {
		idx := int(name[0] - '1')
		if idx < len(sh.args) {
			return sh.args[idx]
		}
		return ""
	}
	return os.Getenv(name)
}

func isIFS(c byte) bool { return c == ' ' || c == '\t' || c == '\n' }

// expandParts turns a word into zero or more fields (evaluating expansions now).
func (sh *shell) expandParts(parts []part) []string {
	var words []string
	var cur strings.Builder
	have := false
	flush := func() {
		if have {
			words = append(words, cur.String())
			cur.Reset()
			have = false
		}
	}
	for _, p := range parts {
		text := p.text
		split := p.split
		if p.expr == "@" || p.expr == "{@}" {
			// "$@" is the one expansion that yields several fields that are
			// not re-split: every positional parameter stays one argument.
			if p.quoted {
				switch len(sh.args) {
				case 0:
					continue
				case 1:
					cur.WriteString(sh.args[0])
					have = true
					continue
				}
				cur.WriteString(sh.args[0])
				have = true
				flush()
				for i := 1; i < len(sh.args)-1; i++ {
					words = append(words, sh.args[i])
				}
				cur.WriteString(sh.args[len(sh.args)-1])
				have = true
				continue
			}
		}
		if p.expr != "" {
			text = sh.evalExpr(p.expr)
			split = !p.quoted
		}
		if !split {
			cur.WriteString(text)
			have = true
			continue
		}
		i := 0
		for i < len(text) {
			if isIFS(text[i]) {
				flush()
				for i < len(text) && isIFS(text[i]) {
					i++
				}
				continue
			}
			j := i
			for j < len(text) && !isIFS(text[j]) {
				j++
			}
			cur.WriteString(text[i:j])
			have = true
			i = j
		}
	}
	flush()
	return words
}

// wordHasGlob reports whether globbing should be attempted: the user typed an
// unquoted glob character literally (expansion results do not glob).
func wordHasGlob(parts []part) bool {
	for _, p := range parts {
		if p.quoted || p.expr != "" {
			continue
		}
		if strings.ContainsAny(p.text, "*?[") {
			return true
		}
	}
	return false
}

// heredocText returns the body of heredoc #idx, expanded unless the delimiter
// was quoted.
func (sh *shell) heredocText(idx int) string {
	if idx < 0 || idx >= len(sh.heredocs) {
		return ""
	}
	h := sh.heredocs[idx]
	if !h.expand {
		return h.body
	}
	return sh.expandText(h.body)
}

// expandText expands `$...` inside a here-document body.
func (sh *shell) expandText(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case '$', '`', '\\':
				b.WriteByte(s[i+1])
				i += 2
				continue
			}
			b.WriteByte(c)
			i++
			continue
		}
		if c == '$' {
			l := &lexer{src: s, pos: i + 1, line: 1, sh: sh}
			expr := l.scanExpr()
			if l.pos == i+1 {
				b.WriteByte('$')
				i++
				continue
			}
			b.WriteString(sh.evalExpr(expr))
			i = l.pos
			continue
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

// preprocessHeredocs pulls `<<` bodies out of the source, leaving
// `<< __HD<n>__` markers behind and remembering the bodies on the shell.
func preprocessHeredocs(src string) (string, []heredocBody, error) {
	lines := strings.Split(src, "\n")
	var bodies []heredocBody
	var out []string
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		var b strings.Builder
		j := 0
		for j < len(line) {
			c := line[j]
			if c == '\\' && j+1 < len(line) {
				b.WriteByte(c)
				b.WriteByte(line[j+1])
				j += 2
				continue
			}
			if c == '\'' || c == '"' {
				q := c
				b.WriteByte(c)
				j++
				for j < len(line) && line[j] != q {
					b.WriteByte(line[j])
					j++
				}
				if j < len(line) {
					b.WriteByte(line[j])
					j++
				}
				continue
			}
			if strings.HasPrefix(line[j:], "<<") && !strings.HasPrefix(line[j:], "<<<") {
				k := j + 2
				stripTabs := false
				if k < len(line) && line[k] == '-' {
					stripTabs = true
					k++
				}
				for k < len(line) && (line[k] == ' ' || line[k] == '\t') {
					k++
				}
				if k >= len(line) {
					b.WriteString(line[j:])
					break
				}
				quoted := false
				var delim string
				if line[k] == '\'' || line[k] == '"' {
					q := line[k]
					quoted = true
					k++
					start := k
					for k < len(line) && line[k] != q {
						k++
					}
					delim = line[start:k]
					if k < len(line) {
						k++
					}
				} else {
					start := k
					for k < len(line) && line[k] != ' ' && line[k] != '\t' && line[k] != ';' && line[k] != '|' && line[k] != '&' {
						k++
					}
					delim = line[start:k]
				}
				if delim == "" {
					b.WriteString(line[j:])
					break
				}
				body := ""
				found := false
				next := i + 1
				for ; next < len(lines); next++ {
					cand := lines[next]
					if stripTabs && strings.HasPrefix(cand, "\t") {
						for strings.HasPrefix(cand, "\t") {
							cand = cand[1:]
						}
					}
					if cand == delim {
						found = true
						break
					}
					if stripTabs {
						body += cand + "\n"
					} else {
						body += lines[next] + "\n"
					}
				}
				if !found {
					return "", nil, fmt.Errorf("here-document delimited by end-of-file (wanted %q)", delim)
				}
				bodies = append(bodies, heredocBody{body: body, expand: !quoted})
				fmt.Fprintf(&b, "<< __HD%d__", len(bodies)-1)
				i = next
				j = k
				continue
			}
			b.WriteByte(c)
			j++
		}
		out = append(out, b.String())
	}
	return strings.Join(out, "\n"), bodies, nil
}

// runCapture runs `$(...)` in a child shell, returns stdout minus trailing \n.
func runCapture(src string) string {
	c := exec.Command(selfPath(), "sh", "-c", src)
	out, err := c.Output()
	if err != nil && len(out) == 0 {
		return ""
	}
	return strings.TrimRight(string(out), "\n")
}
