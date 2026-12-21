// Package ngx parses nginx configuration files and emulates how nginx
// handles a request with them: server selection, location lookup, the
// rewrite module, try_files, index, error_page, access rules, maps and the
// content handlers. Every decision is recorded as a trace step that points
// to the file and line of the directive that made it.
package ngx

import (
	"fmt"
	"strings"
)

// Directive is one configuration directive, possibly with a block.
type Directive struct {
	Name     string       `json:"name"`
	Args     []string     `json:"args"`
	Block    []*Directive `json:"-"`
	HasBlock bool         `json:"-"`
	Raw      string       `json:"-"` // body of *_by_lua_block directives
	File     string       `json:"file"`
	Line     int          `json:"line"`
	EndLine  int          `json:"end_line"`
}

// Src is the source position of the directive.
func (d *Directive) Src() *Src {
	if d == nil || d.File == "" {
		return nil
	}
	return &Src{File: d.File, Line: d.Line, EndLine: d.EndLine}
}

// String renders the directive head as it looks in the config.
func (d *Directive) String() string {
	var b strings.Builder
	b.WriteString(d.Name)
	for _, a := range d.Args {
		b.WriteByte(' ')
		if a == "" || strings.ContainsAny(a, " \t\n;{}\"'") {
			b.WriteString(quote(a))
		} else {
			b.WriteString(a)
		}
	}
	if d.HasBlock {
		b.WriteString(" {")
	} else {
		b.WriteByte(';')
	}
	return b.String()
}

func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// Src points to a range of lines in a config file.
type Src struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	EndLine int    `json:"end_line,omitempty"`
}

// ParseError is a syntax error at a position in a file.
type ParseError struct {
	File string
	Line int
	Msg  string
}

func (e *ParseError) Error() string { return fmt.Sprintf("%s:%d: %s", e.File, e.Line, e.Msg) }

type token struct {
	text   string
	line   int
	quoted bool
	kind   byte // 0 word, ';', '{', '}'
}

type lexer struct {
	src  string
	pos  int
	line int
	file string
}

func (l *lexer) errf(line int, format string, a ...any) error {
	return &ParseError{File: l.file, Line: line, Msg: fmt.Sprintf(format, a...)}
}

// next returns the next token. It follows ngx_conf_read_token: a '#' starts
// a comment only at the start of a word, quotes group text, and "${" keeps
// braces inside a word.
func (l *lexer) next() (token, bool, error) {
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		switch c {
		case '\n':
			l.line++
			l.pos++
		case ' ', '\t', '\r':
			l.pos++
		case '#':
			for l.pos < len(l.src) && l.src[l.pos] != '\n' {
				l.pos++
			}
		case ';', '{', '}':
			l.pos++
			return token{text: string(c), line: l.line, kind: c}, true, nil
		case '"', '\'':
			return l.quoted(c)
		default:
			return l.word()
		}
	}
	return token{}, false, nil
}

func (l *lexer) quoted(q byte) (token, bool, error) {
	start := l.line
	l.pos++
	var b strings.Builder
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		if c == '\\' && l.pos+1 < len(l.src) {
			n := l.src[l.pos+1]
			switch n {
			case '"', '\'', '\\':
				b.WriteByte(n)
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case 'n':
				b.WriteByte('\n')
			default:
				b.WriteByte('\\')
				b.WriteByte(n)
			}
			if n == '\n' {
				l.line++
			}
			l.pos += 2
			continue
		}
		if c == q {
			l.pos++
			// Like ngx_conf_read_token, ")" may follow a quote directly
			// and starts the next token: if ($a = 'x') { ... }
			if l.pos < len(l.src) && !isSep(l.src[l.pos]) && l.src[l.pos] != ')' {
				return token{}, false, l.errf(l.line, "unexpected %q after quoted string", l.src[l.pos])
			}
			return token{text: b.String(), line: start, quoted: true}, true, nil
		}
		if c == '\n' {
			l.line++
		}
		b.WriteByte(c)
		l.pos++
	}
	return token{}, false, l.errf(start, "unterminated quoted string")
}

func isSep(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ';' || c == '{' || c == '}'
}

func (l *lexer) word() (token, bool, error) {
	start := l.line
	var b strings.Builder
	inVar := false
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		if c == '\\' && l.pos+1 < len(l.src) {
			n := l.src[l.pos+1]
			switch n {
			case '"', '\'', '\\':
				b.WriteByte(n)
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case 'n':
				b.WriteByte('\n')
			default:
				b.WriteByte('\\')
				b.WriteByte(n)
			}
			l.pos += 2
			continue
		}
		if c == '{' && b.Len() > 0 && strings.HasSuffix(b.String(), "$") {
			inVar = true
			b.WriteByte(c)
			l.pos++
			continue
		}
		if c == '}' && inVar {
			inVar = false
			b.WriteByte(c)
			l.pos++
			continue
		}
		if isSep(c) {
			break
		}
		b.WriteByte(c)
		l.pos++
	}
	return token{text: b.String(), line: start}, true, nil
}

// rawBlock reads the body of a *_by_lua_block directive up to the matching
// closing brace, skipping strings and comments.
func (l *lexer) rawBlock() (string, error) {
	start := l.line
	depth := 1
	begin := l.pos
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		switch c {
		case '\n':
			l.line++
		case '"', '\'':
			q := c
			l.pos++
			for l.pos < len(l.src) && l.src[l.pos] != q {
				switch l.src[l.pos] {
				case '\\':
					l.pos++
				case '\n':
					l.line++
				}
				l.pos++
			}
		case '-':
			if strings.HasPrefix(l.src[l.pos:], "--") {
				for l.pos < len(l.src) && l.src[l.pos] != '\n' {
					l.pos++
				}
				continue
			}
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				body := l.src[begin:l.pos]
				l.pos++
				return body, nil
			}
		}
		l.pos++
	}
	return "", l.errf(start, "unterminated lua block")
}

// Includer resolves include patterns while parsing. It returns the matching
// files (path and content) in the order nginx would read them.
type Includer func(pattern, from string, line int) ([]IncludedFile, error)

// IncludedFile is one file returned by an Includer.
type IncludedFile struct {
	Path    string
	Content string
}

type parser struct {
	include Includer
	depth   int
}

const maxIncludeDepth = 32

// Parse parses the content of file. Include directives are expanded in
// place through inc when it is not nil.
func Parse(file, content string, inc Includer) ([]*Directive, error) {
	p := &parser{include: inc}
	return p.parseFile(file, content)
}

func (p *parser) parseFile(file, content string) ([]*Directive, error) {
	l := &lexer{src: content, line: 1, file: file}
	ds, err := p.block(l, 0, false)
	if err != nil {
		return nil, err
	}
	return ds, nil
}

func (p *parser) block(l *lexer, openLine int, inBlock bool) ([]*Directive, error) {
	var out []*Directive
	var cur *Directive
	for {
		tok, ok, err := l.next()
		if err != nil {
			return nil, err
		}
		if !ok {
			if cur != nil {
				return nil, l.errf(cur.Line, "unexpected end of file, expecting \";\" or \"}\"")
			}
			if inBlock {
				return nil, l.errf(openLine, "unexpected end of file, expecting \"}\"")
			}
			return out, nil
		}
		switch tok.kind {
		case ';':
			if cur == nil {
				return nil, l.errf(tok.line, "unexpected \";\"")
			}
			cur.EndLine = tok.line
			expanded, err := p.finish(cur)
			if err != nil {
				return nil, err
			}
			out = append(out, expanded...)
			cur = nil
		case '{':
			if cur == nil {
				return nil, l.errf(tok.line, "unexpected \"{\"")
			}
			cur.HasBlock = true
			if strings.HasSuffix(cur.Name, "_by_lua_block") {
				raw, err := l.rawBlock()
				if err != nil {
					return nil, err
				}
				cur.Raw = raw
			} else {
				body, err := p.block(l, cur.Line, true)
				if err != nil {
					return nil, err
				}
				cur.Block = body
			}
			cur.EndLine = l.line
			out = append(out, cur)
			cur = nil
		case '}':
			if cur != nil {
				return nil, l.errf(cur.Line, "unexpected \"}\", expecting \";\"")
			}
			if !inBlock {
				return nil, l.errf(tok.line, "unexpected \"}\"")
			}
			return out, nil
		default:
			if cur == nil {
				// An empty quoted name is valid inside map/types blocks
				// ("" 1;), so it is not an error here.
				cur = &Directive{Name: tok.text, File: l.file, Line: tok.line}
			} else {
				cur.Args = append(cur.Args, tok.text)
			}
		}
	}
}

// finish expands include directives; other directives are returned as is.
func (p *parser) finish(d *Directive) ([]*Directive, error) {
	if d.Name != "include" || p.include == nil || len(d.Args) != 1 {
		return []*Directive{d}, nil
	}
	if p.depth >= maxIncludeDepth {
		return nil, &ParseError{File: d.File, Line: d.Line, Msg: "include nesting is too deep (recursive include?)"}
	}
	files, err := p.include(d.Args[0], d.File, d.Line)
	if err != nil {
		return nil, err
	}
	out := []*Directive{d} // keep the include itself so the UI can show it
	p.depth++
	defer func() { p.depth-- }()
	for _, f := range files {
		ds, err := p.parseFile(f.Path, f.Content)
		if err != nil {
			return nil, err
		}
		out = append(out, ds...)
	}
	return out, nil
}
