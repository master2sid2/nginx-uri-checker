package ngx

import (
	"strconv"
	"strings"
	"time"

	"github.com/dlclark/regexp2"
)

// Regex is a PCRE-like regular expression as nginx uses it. regexp2 is
// backtracking and supports lookarounds and backreferences, which Go's
// regexp does not; a match timeout guards against runaway patterns.
//
// regexp2 numbers named groups after the unnamed ones (the .NET rule) while
// PCRE numbers every group by its opening parenthesis. To get nginx's $1..$9
// right, named groups are rewritten into plain groups before compiling and
// their names are kept here.
type Regex struct {
	Src        string
	CaseInsens bool
	re         *regexp2.Regexp
	names      map[int]string // group number -> name
	groups     int
}

const regexTimeout = 200 * time.Millisecond

// CompileRegex compiles an nginx regular expression.
func CompileRegex(src string, caseInsensitive bool) (*Regex, error) {
	pat, names, groups := pcreToPlain(src)
	opts := regexp2.RegexOptions(regexp2.RE2)
	if caseInsensitive {
		opts |= regexp2.IgnoreCase
	}
	re, err := regexp2.Compile(pat, opts)
	if err != nil {
		return nil, err
	}
	re.MatchTimeout = regexTimeout
	return &Regex{Src: src, CaseInsens: caseInsensitive, re: re, names: names, groups: groups}, nil
}

// pcreToPlain replaces named groups with plain capturing groups and returns
// the names by PCRE group number, plus the number of capturing groups.
func pcreToPlain(src string) (string, map[int]string, int) {
	var b strings.Builder
	names := map[int]string{}
	byName := map[string]int{}
	n := 0
	inClass := false
	for i := 0; i < len(src); i++ {
		c := src[i]
		switch {
		case c == '\\' && i+1 < len(src):
			// \k<name> or \k{name} or \k'name' -> \N
			if !inClass && src[i+1] == 'k' && i+2 < len(src) && strings.ContainsRune("<{'", rune(src[i+2])) {
				end := strings.IndexAny(src[i+3:], ">}'")
				if end >= 0 {
					if num, ok := byName[src[i+3:i+3+end]]; ok {
						b.WriteString("\\" + strconv.Itoa(num))
						i += 3 + end
						continue
					}
				}
			}
			b.WriteByte(c)
			b.WriteByte(src[i+1])
			i++
		case inClass:
			if c == ']' {
				inClass = false
			}
			b.WriteByte(c)
		case c == '[':
			inClass = true
			b.WriteByte(c)
			// a leading ']' or '^]' is literal
			if i+1 < len(src) && src[i+1] == '^' {
				b.WriteByte('^')
				i++
			}
			if i+1 < len(src) && src[i+1] == ']' {
				b.WriteByte(']')
				i++
			}
		case c == '(':
			rest := src[i+1:]
			if !strings.HasPrefix(rest, "?") && !strings.HasPrefix(rest, "*") {
				n++
				b.WriteByte(c)
				continue
			}
			name, skip := namedGroup(rest)
			if name != "" {
				n++
				names[n] = name
				byName[name] = n
				b.WriteByte('(')
				i += skip
				continue
			}
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), names, n
}

// namedGroup recognises "?<name>", "?P<name>" and "?'name'" at the start
// of s and returns the name and the length of the prefix.
func namedGroup(s string) (string, int) {
	var open, closeCh string
	switch {
	case strings.HasPrefix(s, "?P<"):
		open, closeCh = "?P<", ">"
	case strings.HasPrefix(s, "?<") && len(s) > 2 && s[2] != '=' && s[2] != '!':
		open, closeCh = "?<", ">"
	case strings.HasPrefix(s, "?'"):
		open, closeCh = "?'", "'"
	default:
		return "", 0
	}
	end := strings.Index(s[len(open):], closeCh)
	if end <= 0 {
		return "", 0
	}
	return s[len(open) : len(open)+end], len(open) + end + len(closeCh)
}

// Match is the result of a successful match.
type Match struct {
	Groups []string          // $0..$n; unmatched groups are ""
	Named  map[string]string // named captures
}

// Exec matches s. A timeout counts as no match and is returned as err.
func (r *Regex) Exec(s string) (*Match, error) {
	if r == nil {
		return nil, nil
	}
	m, err := r.re.FindStringMatch(s)
	if err != nil || m == nil {
		return nil, err
	}
	out := &Match{Groups: make([]string, r.groups+1)}
	for i := 0; i <= r.groups; i++ {
		if g := m.GroupByNumber(i); g != nil && len(g.Captures) > 0 {
			out.Groups[i] = g.String()
		}
	}
	if len(r.names) > 0 {
		out.Named = map[string]string{}
		for num, name := range r.names {
			out.Named[name] = out.Groups[num]
		}
	}
	return out, nil
}
