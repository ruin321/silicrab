package main

// shell parser: builds an AST for lists, pipelines, compound commands
// (if/while/until/for/case/{ }/( )/functions) and simple commands.

import (
	"fmt"
	"os"
	"strings"
)

type node interface{}

type listNode struct {
	items []*andOrNode
	bg    []bool
}

type andOrNode struct {
	first *pipelineNode
	rest  []opPipeline
}

type opPipeline struct {
	op string
	p  *pipelineNode
}

type pipelineNode struct {
	negate bool
	cmds   []*cmdNode
}

type cmdNode struct {
	words  []token
	redirs []redir
	comp   node // setted when this is a compound command
}

type redir struct {
	kind   byte // '<' '>' 'a' 'd' (dup) 'h' (heredoc)
	fd     int
	target []part
	dup    int
	hd     int // index into sh.heredocs, -1 when not a heredoc
}

type ifNode struct {
	branches []ifBranch
	elseBody *listNode
}

type ifBranch struct {
	cond, body *listNode
}

type loopNode struct {
	cond, body *listNode
	until      bool
}

type forNode struct {
	name  string
	words [][]part
	body  *listNode
}

type caseNode struct {
	subject []part
	items   []caseItem
}

type caseItem struct {
	patterns [][]part
	body     *listNode
}

type braceNode struct{ body *listNode }

type subshellNode struct{ body *listNode }

type funcNode struct {
	name string
	body node
}

// reserved words that terminate a simple command / a list
var reserved = map[string]bool{
	"if": true, "then": true, "elif": true, "else": true, "fi": true,
	"while": true, "until": true, "do": true, "done": true, "for": true,
	"in": true, "case": true, "esac": true, "function": true, "!": true,
	"{": true, "}": true,
}

type parser struct {
	lx    *lexer
	buf   []token
	sh    *shell
	trace bool
}

// tracef explains the parse tree only when SX_TRACE=1, so a script that breaks
// the parser can be read line by line instead of guessed at.
func (p *parser) tracef(format string, args ...interface{}) {
	if p.trace {
		fmt.Fprintf(os.Stderr, "parse: "+format+"\n", args...)
	}
}

func newParser(src string, sh *shell) *parser {
	return &parser{lx: newLexer(src, sh), sh: sh, trace: os.Getenv("SX_TRACE") != ""}
}

func (p *parser) fill(n int) {
	for len(p.buf) <= n {
		p.buf = append(p.buf, p.lx.next())
	}
}

func (p *parser) at(i int) token {
	p.fill(i)
	return p.buf[i]
}

func (p *parser) shift() token {
	t := p.at(0)
	p.buf = p.buf[1:]
	return t
}

// isWord reports whether t is the unquoted literal w
func isWord(t token, w string) bool {
	if t.kind != tkWord || t.text != w {
		return false
	}
	for _, pt := range t.word {
		if pt.quoted {
			return false
		}
	}
	return true
}

func (p *parser) skipNewlines() {
	for p.at(0).kind == tkNewline {
		p.shift()
	}
}

func (p *parser) expectWord(w string) error {
	p.skipNewlines()
	t := p.at(0)
	if !isWord(t, w) {
		return fmt.Errorf("expected %q, got %q at line %d", w, tokenText(t), t.line)
	}
	p.shift()
	return nil
}

func tokenText(t token) string {
	switch t.kind {
	case tkEOF:
		return "end of input"
	case tkNewline:
		return "newline"
	case tkOp:
		return t.op
	}
	return t.text
}

// parseProgram parses the whole source.
func (p *parser) parseProgram() (*listNode, error) {
	lst, err := p.parseList(nil)
	if err != nil {
		return nil, err
	}
	if t := p.at(0); t.kind != tkEOF {
		return nil, fmt.Errorf("unexpected %q near line %d", tokenText(t), t.line)
	}
	return lst, nil
}

// parseList parses until a terminator keyword/op.  stops holds things like
// "fi" "done" "esac" "then" "else" "elif" ")" ";;"
func (p *parser) parseList(stops map[string]bool) (*listNode, error) {
	out := &listNode{}
	for {
		p.skipNewlines()
		t := p.at(0)
		if t.kind == tkEOF {
			return out, nil
		}
		if t.kind == tkOp && stops[t.op] {
			return out, nil
		}
		if t.kind == tkWord && !reservedOp(t) && stops[t.text] && !isWord(t, "{") {
			return out, nil
		}
		// a lone `}` or `)` closes a group
		if (t.kind == tkOp && (t.op == ")" && stops[")"])) {
			return out, nil
		}
		if t.kind == tkWord && reserved[t.text] && stops[t.text] {
			return out, nil
		}
		ao, err := p.parseAndOr()
		if err != nil {
			return nil, err
		}
		if ao == nil {
			return out, nil
		}
		out.items = append(out.items, ao)
		out.bg = append(out.bg, false)

		t = p.at(0)
		switch {
		case t.kind == tkOp && t.op == ";":
			p.shift()
		case t.kind == tkOp && t.op == "&":
			p.shift()
			out.bg[len(out.bg)-1] = true
		case t.kind == tkNewline:
			p.shift()
		case t.kind == tkEOF:
			return out, nil
		case t.kind == tkOp && stops[t.op]:
			return out, nil
		case t.kind == tkWord && stops[t.text]:
			return out, nil
		default:
			return nil, fmt.Errorf("unexpected %q near line %d", tokenText(t), t.line)
		}
	}
}

func reservedOp(t token) bool { return isWord(t, "!") }

func (p *parser) parseAndOr() (*andOrNode, error) {
	first, err := p.parsePipeline()
	if err != nil || first == nil {
		return nil, err
	}
	ao := &andOrNode{first: first}
	for {
		t := p.at(0)
		if t.kind == tkOp && (t.op == "&&" || t.op == "||") {
			p.shift()
			p.skipNewlines()
			next, err := p.parsePipeline()
			if err != nil {
				return nil, err
			}
			if next == nil {
				return nil, fmt.Errorf("expected a command after %s", t.op)
			}
			ao.rest = append(ao.rest, opPipeline{op: t.op, p: next})
			continue
		}
		break
	}
	return ao, nil
}

func (p *parser) parsePipeline() (*pipelineNode, error) {
	p.skipNewlines()
	t := p.at(0)
	if t.kind == tkEOF {
		return nil, nil
	}
	pl := &pipelineNode{}
	if isWord(t, "!") {
		pl.negate = true
		p.shift()
	}
	for {
		cmd, err := p.parseCommand()
		if err != nil {
			return nil, err
		}
		if cmd == nil {
			return nil, fmt.Errorf("expected a command")
		}
		pl.cmds = append(pl.cmds, cmd)
		if t := p.at(0); t.kind == tkOp && t.op == "|" {
			p.shift()
			p.skipNewlines()
			continue
		}
		break
	}
	return pl, nil
}

// stopsSimple reports whether t ends a simple command.  Reserved words do NOT
// end it here: `echo done` is a perfectly good command; keyword handling is the
// business of parseCommand/parseList.
func stopsSimple(t token) bool {
	switch t.kind {
	case tkEOF, tkNewline:
		return true
	case tkOp:
		switch t.op {
		case ";", "&", "&&", "||", "|", ")", ";;":
			return true
		}
		return false
	}
	return false
}

func (p *parser) parseCommand() (*cmdNode, error) {
	t := p.at(0)
	if t.kind == tkWord && !anyQuoted(t) {
		switch t.text {
		case "if":
			n, redirs, err := p.parseIf()
			return wrapCompound(n, redirs), err
		case "while", "until":
			n, redirs, err := p.parseLoop(t.text == "until")
			return wrapCompound(n, redirs), err
		case "for":
			n, redirs, err := p.parseFor()
			return wrapCompound(n, redirs), err
		case "case":
			n, redirs, err := p.parseCase()
			return wrapCompound(n, redirs), err
		case "function":
			n, err := p.parseFunction()
			return n, err
		case "{":
			p.shift()
			body, err := p.parseList(map[string]bool{"}": true})
			if err != nil {
				return nil, err
			}
			if err := p.expectWord("}"); err != nil {
				return nil, err
			}
			redirs, err := p.parseRedirs()
			return wrapCompound(&braceNode{body: body}, redirs), err
		}
		if t.text == "}" || t.text == ")" || t.text == "done" || t.text == "fi" || t.text == "esac" || t.text == "then" || t.text == "else" || t.text == "elif" || t.text == "in" || t.text == "do" {
			return nil, fmt.Errorf("unexpected %q near line %d", t.text, t.line)
		}
	}
	if t.kind == tkOp && t.op == "(" {
		p.shift()
		body, err := p.parseList(map[string]bool{")": true})
		if err != nil {
			return nil, err
		}
		if t := p.at(0); t.kind != tkOp || t.op != ")" {
			return nil, fmt.Errorf("expected )")
		}
		p.shift()
		redirs, err := p.parseRedirs()
		return wrapCompound(&subshellNode{body: body}, redirs), err
	}
	// function definition: name ( )
	if t.kind == tkWord {
		if n1 := p.at(1); n1.kind == tkOp && n1.op == "(" {
			if n2 := p.at(2); n2.kind == tkOp && n2.op == ")" {
				name := t.text
				p.shift()
				p.shift()
				p.shift()
				p.skipNewlines()
				body, err := p.parseCommand()
				if err != nil {
					return nil, err
				}
				if body == nil {
					return nil, fmt.Errorf("function %s: missing body", name)
				}
				p.sh.funcs[name] = body.comp
				return &cmdNode{comp: &funcNode{name: name, body: body.comp}}, nil
			}
		}
	}
	return p.parseSimple()
}

func wrapCompound(n node, redirs []redir) *cmdNode {
	if n == nil {
		return nil
	}
	return &cmdNode{comp: n, redirs: redirs}
}

func anyQuoted(t token) bool {
	for _, pt := range t.word {
		if pt.quoted {
			return true
		}
	}
	return false
}

func (p *parser) parseRedirs() ([]redir, error) {
	var out []redir
	for {
		t := p.at(0)
		// `2>` / `0<`: a lone digit followed by a redirection operator
		if t.kind == tkWord && len(t.text) == 1 && t.text[0] >= '0' && t.text[0] <= '9' && !anyQuoted(t) {
			nx := p.at(1)
			if nx.kind == tkOp && (nx.op == ">" || nx.op == ">>" || nx.op == "<" || nx.op == "<<" || nx.op == "<<-") {
				fd := int(t.text[0] - '0')
				p.shift()
				p.shift()
				r := redir{fd: fd, kind: nx.op[0], hd: -1}
				if nx.op == ">>" {
					r.kind = 'a'
				}
				target, dup, err := p.redirTarget()
				if err != nil {
					return nil, err
				}
				if dup >= 0 {
					r.kind = 'd'
					r.dup = dup
				}
				r.target = target
				out = append(out, r)
				continue
			}
		}
		if t.kind == tkOp && (t.op == "<<" || t.op == "<<-") {
			p.shift()
			nx := p.at(0)
			if nx.kind != tkWord {
				return nil, fmt.Errorf("missing heredoc delimiter")
			}
			name := tokenText(nx)
			p.shift()
			idx := -1
			if strings.HasPrefix(name, "__HD") && strings.HasSuffix(name, "__") {
				fmt.Sscanf(strings.TrimSuffix(strings.TrimPrefix(name, "__HD"), "__"), "%d", &idx)
			}
			out = append(out, redir{fd: 0, kind: 'h', hd: idx})
			continue
		}
		if t.kind == tkOp && (t.op == ">" || t.op == ">>" || t.op == "<") {
			p.shift()
			r := redir{fd: 1, kind: t.op[0], hd: -1}
			if t.op == ">>" {
				r.kind = 'a'
			}
			if t.op == "<" {
				r.fd = 0
			}
			target, dup, err := p.redirTarget()
			if err != nil {
				return nil, err
			}
			if dup >= 0 {
				r.kind = 'd'
				r.dup = dup
				if t.op == "<" {
					r.fd = 0
				}
			}
			r.target = target
			out = append(out, r)
			continue
		}
		return out, nil
	}
}

func (p *parser) redirTarget() ([]part, int, error) {
	t := p.at(0)
	// `>&1` lexes as ">" "&" "1": the '&' is an operator of its own
	if t.kind == tkOp && t.op == "&" {
		p.shift()
		nx := p.at(0)
		if nx.kind == tkWord {
			n, err := atoiSafe(tokenText(nx))
			if err != nil {
				n = 1
			}
			p.shift()
			return nil, n, nil
		}
		return nil, 1, nil
	}
	if t.kind == tkWord && len(t.word) > 0 && strings.HasPrefix(t.word[0].text, "&") && !t.word[0].quoted {
		rest := strings.TrimPrefix(t.word[0].text, "&")
		if n, err := atoiSafe(rest); err == nil {
			p.shift()
			return nil, n, nil
		}
		p.shift()
		return nil, 1, nil
	}
	if t.kind != tkWord {
		return nil, -1, fmt.Errorf("missing redirection target")
	}
	p.shift()
	return t.word, -1, nil
}

func atoiSafe(s string) (int, error) {
	n := 0
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("not a number")
		}
		n = n*10 + int(c-'0')
	}
	return n, nil
}

func (p *parser) parseSimple() (*cmdNode, error) {
	cmd := &cmdNode{}
	for {
		t := p.at(0)
		if stopsSimple(t) {
			break
		}
		// redirections come before/after words
		if t.kind == tkOp && (t.op == ">" || t.op == ">>" || t.op == "<" || t.op == "<<" || t.op == "<<-") {
			rs, err := p.parseRedirs()
			if err != nil {
				return nil, err
			}
			cmd.redirs = append(cmd.redirs, rs...)
			continue
		}
		if t.kind == tkWord && len(t.text) == 1 && t.text[0] >= '0' && t.text[0] <= '9' && !anyQuoted(t) {
			nx := p.at(1)
			if nx.kind == tkOp && (nx.op == ">" || nx.op == ">>" || nx.op == "<" || nx.op == "<<" || nx.op == "<<-") {
				rs, err := p.parseRedirs()
				if err != nil {
					return nil, err
				}
				cmd.redirs = append(cmd.redirs, rs...)
				continue
			}
		}
		if t.kind != tkWord {
			return nil, fmt.Errorf("unexpected %q near line %d", tokenText(t), t.line)
		}
		cmd.words = append(cmd.words, t)
		p.shift()
	}
	if len(cmd.words) == 0 && len(cmd.redirs) == 0 {
		return nil, fmt.Errorf("empty command")
	}
	return cmd, nil
}

func (p *parser) parseIf() (node, []redir, error) {
	p.tracef("if open @%d", p.at(0).line)
	p.shift() // if
	n := &ifNode{}
	cond, err := p.parseList(map[string]bool{"then": true})
	if err != nil {
		return nil, nil, err
	}
	if err := p.expectWord("then"); err != nil {
		return nil, nil, err
	}
	body, err := p.parseList(map[string]bool{"elif": true, "else": true, "fi": true})
	if err != nil {
		return nil, nil, err
	}
	n.branches = append(n.branches, ifBranch{cond: cond, body: body})
	for isWord(p.at(0), "elif") {
		p.shift()
		cond, err := p.parseList(map[string]bool{"then": true})
		if err != nil {
			return nil, nil, err
		}
		if err := p.expectWord("then"); err != nil {
			return nil, nil, err
		}
		body, err := p.parseList(map[string]bool{"elif": true, "else": true, "fi": true})
		if err != nil {
			return nil, nil, err
		}
		n.branches = append(n.branches, ifBranch{cond: cond, body: body})
	}
	if isWord(p.at(0), "else") {
		p.shift()
		body, err := p.parseList(map[string]bool{"fi": true})
		if err != nil {
			return nil, nil, err
		}
		n.elseBody = body
	}
	if err := p.expectWord("fi"); err != nil {
		return nil, nil, err
	}
	p.tracef("if close @%d", p.at(0).line)
	redirs, err := p.parseRedirs()
	return n, redirs, err
}

func (p *parser) parseLoop(until bool) (node, []redir, error) {
	p.shift() // while / until
	cond, err := p.parseList(map[string]bool{"do": true})
	if err != nil {
		return nil, nil, err
	}
	if err := p.expectWord("do"); err != nil {
		return nil, nil, err
	}
	body, err := p.parseList(map[string]bool{"done": true})
	if err != nil {
		return nil, nil, err
	}
	if err := p.expectWord("done"); err != nil {
		return nil, nil, err
	}
	redirs, err := p.parseRedirs()
	return &loopNode{cond: cond, body: body, until: until}, redirs, err
}

func (p *parser) parseFor() (node, []redir, error) {
	p.tracef("for open @%d", p.at(0).line)
	p.shift() // for
	p.skipNewlines()
	t := p.at(0)
	if t.kind != tkWord {
		return nil, nil, fmt.Errorf("for: expected a variable name")
	}
	name := t.text
	p.shift()
	var words [][]part
	p.skipNewlines()
	if isWord(p.at(0), "in") {
		p.shift()
		for {
			t := p.at(0)
			if t.kind != tkWord {
				break
			}
			words = append(words, t.word)
			p.shift()
		}
	}
	p.skipNewlines()
	if t := p.at(0); t.kind == tkOp && t.op == ";" {
		p.shift()
	}
	p.skipNewlines()
	if err := p.expectWord("do"); err != nil {
		return nil, nil, err
	}
	body, err := p.parseList(map[string]bool{"done": true})
	if err != nil {
		return nil, nil, err
	}
	if err := p.expectWord("done"); err != nil {
		return nil, nil, err
	}
	redirs, err := p.parseRedirs()
	return &forNode{name: name, words: words, body: body}, redirs, err
}

func (p *parser) parseCase() (node, []redir, error) {
	p.shift() // case
	p.skipNewlines()
	t := p.at(0)
	if t.kind != tkWord {
		return nil, nil, fmt.Errorf("case: expected a word")
	}
	n := &caseNode{subject: t.word}
	p.shift()
	p.skipNewlines()
	if err := p.expectWord("in"); err != nil {
		return nil, nil, err
	}
	for {
		p.skipNewlines()
		t := p.at(0)
		if isWord(t, "esac") {
			p.shift()
			break
		}
		// bash allows the optional `(` before a case pattern: (configure)
		if t.kind == tkOp && t.op == "(" {
			p.shift()
		}
		if t := p.at(0); t.kind == tkOp && t.op == ")" {
			p.shift()
		}
		var pats [][]part
		for {
			t := p.at(0)
			if t.kind == tkOp && t.op == ")" {
				p.shift()
				break
			}
			if t.kind == tkWord {
				if t.text == "|" {
					p.shift()
					continue
				}
				pats = append(pats, t.word)
				p.shift()
				continue
			}
			if t.kind == tkOp && t.op == "|" {
				p.shift()
				continue
			}
			return nil, nil, fmt.Errorf("case: bad pattern")
		}
		body, err := p.parseList(map[string]bool{";;": true, "esac": true})
		if err != nil {
			return nil, nil, err
		}
		n.items = append(n.items, caseItem{patterns: pats, body: body})
		if t := p.at(0); t.kind == tkOp && t.op == ";;" {
			p.shift()
		}
	}
	redirs, err := p.parseRedirs()
	return n, redirs, err
}

func (p *parser) parseFunction() (*cmdNode, error) {
	p.shift() // function
	t := p.at(0)
	if t.kind != tkWord {
		return nil, fmt.Errorf("function: expected a name")
	}
	name := t.text
	p.shift()
	if n1 := p.at(0); n1.kind == tkOp && n1.op == "(" {
		if n2 := p.at(1); n2.kind == tkOp && n2.op == ")" {
			p.shift()
			p.shift()
		}
	}
	p.skipNewlines()
	body, err := p.parseCommand()
	if err != nil {
		return nil, err
	}
	if body == nil {
		return nil, fmt.Errorf("function %s: missing body", name)
	}
	p.sh.funcs[name] = body.comp
	return &cmdNode{comp: &funcNode{name: name, body: body.comp}}, nil
}
