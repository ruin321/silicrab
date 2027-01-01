package main

// shell lexer.  Expansions are *not* evaluated here: a word is kept as a list
// of parts, and each part is either literal text or a `$...` expression that is
// evaluated at execution time (so `x=5; echo $x` sees the value).

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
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

// evalBrace handles ${...}: plain names, ${#name}, prefix/suffix trimming
// (${v#pat} ${v##pat} ${v%pat} ${v%%pat}) and the default-value forms. Maintainer
// scripts lean on these heavily: update-shells keeps a hashset in a variable and
// trims it with ${PKG_SHELLS###}.
func (sh *shell) evalBrace(inner string) string {
	if inner == "" {
		return ""
	}
	if inner[0] == '#' && len(inner) > 1 {
		return strconv.Itoa(len(sh.varValue(inner[1:])))
	}
	name, op, word := splitBrace(inner)
	word = strings.Trim(word, `"'`)
	// the default/alternative word is itself expanded: ${P:-$HOME/x} means the
	// value of HOME, not the four characters "$HOME"
	if strings.ContainsAny(word, "$`") {
		word = sh.expandText(word)
	}
	val := sh.varValue(name)
	switch op {
	case "":
		return val
	case "#":
		return trimPrefixPat(val, word, false)
	case "##":
		return trimPrefixPat(val, word, true)
	case "%":
		return trimSuffixPat(val, word, false)
	case "%%":
		return trimSuffixPat(val, word, true)
	case ":-", "-":
		if val == "" {
			return word
		}
		return val
	case ":=", "=":
		if val == "" {
			os.Setenv(name, word)
			return word
		}
		return val
	case ":+", "+":
		if val == "" {
			return ""
		}
		return word
	}
	return val
}

func (sh *shell) varValue(name string) string {
	if len(name) == 1 && strings.ContainsRune("@*#?$!0", rune(name[0])) {
		return sh.specialVar(name)
	}
	if len(name) == 1 && name[0] >= '1' && name[0] <= '9' {
		return sh.specialVar(name)
	}
	return os.Getenv(name)
}

// splitBrace cuts ${name<op><word>} into its three pieces.
func splitBrace(inner string) (name, op, word string) {
	i := 0
	for i < len(inner) && (isAlnum(inner[i]) || strings.ContainsRune("@*#?$!", rune(inner[i]))) {
		if inner[i] == '#' && i > 0 {
			break
		}
		i++
	}
	name = inner[:i]
	rest := inner[i:]
	for _, cand := range []string{"##", "%%", ":-", ":=", ":+", ":?", "#", "%", "-", "=", "+", "?"} {
		if strings.HasPrefix(rest, cand) {
			return name, cand, rest[len(cand):]
		}
	}
	return name, "", rest
}

// matchShellPat matches a shell pattern the way case and ${v#pat} mean it:
// `*` also crosses `/`, because these patterns are not file names.
func matchShellPat(pat, s string) bool {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pat); i++ {
		c := pat[i]
		switch c {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		case '[':
			j := i + 1
			if j < len(pat) && (pat[j] == '!' || pat[j] == '^') {
				j++
			}
			if j < len(pat) && pat[j] == ']' {
				j++
			}
			for j < len(pat) && pat[j] != ']' {
				j++
			}
			if j >= len(pat) {
				b.WriteString(`\[`)
				continue
			}
			cls := pat[i : j+1]
			if strings.HasPrefix(cls, "[!") {
				cls = "[^" + cls[2:]
			}
			cls = strings.ReplaceAll(cls, `\`, `\\`)
			b.WriteString(cls)
			i = j
		case '\\':
			if i+1 < len(pat) {
				i++
				b.WriteString(regexp.QuoteMeta(string(pat[i])))
			}
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return pat == s
	}
	return re.MatchString(s)
}

// trimPrefixPat removes the shortest (or longest) prefix matching pat.
func trimPrefixPat(s, pat string, longest bool) string {
	if longest {
		for i := len(s); i >= 0; i-- {
			if matchShellPat(pat, s[:i]) {
				return s[i:]
			}
		}
	} else {
		for i := 0; i <= len(s); i++ {
			if matchShellPat(pat, s[:i]) {
				return s[i:]
			}
		}
	}
	return s
}

// trimSuffixPat removes the shortest (or longest) suffix matching pat.
func trimSuffixPat(s, pat string, longest bool) string {
	if longest {
		for i := 0; i <= len(s); i++ {
			if matchShellPat(pat, s[i:]) {
				return s[:i]
			}
		}
	} else {
		for i := len(s); i >= 0; i-- {
			if matchShellPat(pat, s[i:]) {
				return s[:i]
			}
		}
	}
	return s
}

// evalExpr evaluates a `$...` expression at run time.
func (sh *shell) evalExpr(expr string) string {
	if expr == "" {
		return "$"
	}
	switch {
	case strings.HasPrefix(expr, "{"):
		return sh.evalBrace(strings.TrimSuffix(strings.TrimPrefix(expr, "{"), "}"))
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
		if sh.zero != "" {
			return sh.zero
		}
		return "sh"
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

// ifsChars returns the bytes that split fields: $IFS, or the default when IFS
// is not set at all. An empty IFS means "do not split", which scripts use to
// keep a whole line in one word.
func ifsChars() string {
	v, ok := os.LookupEnv("IFS")
	if !ok {
		return " \t\n"
	}
	return v
}

func isIFS(c byte) bool { return c == ' ' || c == '\t' || c == '\n' }

// expandParts turns a word into zero or more fields (evaluating expansions now).
func (sh *shell) expandParts(parts []part) []string {
	ifs := ifsChars()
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
			c := text[i]
			if ifs != "" && strings.IndexByte(ifs, c) >= 0 {
				if c == ' ' || c == '\t' || c == '\n' {
					// whitespace separators collapse and do not create fields
					flush()
					for i < len(text) && strings.IndexByte(ifs, text[i]) >= 0 &&
						(text[i] == ' ' || text[i] == '\t' || text[i] == '\n') {
						i++
					}
					continue
				}
				// any other IFS byte ends the current field, empty or not
				words = append(words, cur.String())
				cur.Reset()
				have = false
				i++
				continue
			}
			cur.WriteByte(c)
			have = true
			i++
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
			// A '#' that starts a word begins a comment, and a comment is not
			// parsed -- package scripts say things like "upgrades from << 4.38"
			// and that "<< 4.38" is prose, not a here-document.
			if c == '#' && (j == 0 || line[j-1] == ' ' || line[j-1] == '\t' ||
				line[j-1] == ';' || line[j-1] == '&' || line[j-1] == '|' ||
				line[j-1] == '(' || line[j-1] == '\n') {
				b.WriteString(line[j:])
				j = len(line)
				break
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
