package ngx

import (
	"strconv"
	"strings"
)

func (r *run) regex(src string, ci bool) (*Regex, error) {
	key := src
	if ci {
		key = "(?i)" + src
	}
	if re, ok := r.reCache[key]; ok {
		return re, nil
	}
	re, err := CompileRegex(src, ci)
	if err != nil {
		return nil, err
	}
	r.reCache[key] = re
	return re, nil
}

// execRewrite runs the rewrite module directives of a block in order.
func (r *run) execRewrite(block []*Directive, server bool) (outcome, *Result) {
	for _, d := range block {
		switch d.Name {
		case "set":
			if len(d.Args) != 2 {
				continue
			}
			name := strings.TrimPrefix(d.Args[0], "$")
			r.depth++
			v := r.expand(d.Args[1])
			r.depth--
			r.vars[name] = v
			r.step("rewrite", "set", lvlInfo, d.Src(), "var", "$"+name, "value", v, "expr", d.Args[1])
		case "break":
			r.step("rewrite", "break", lvlInfo, d.Src())
			return outBreak, nil
		case "return":
			return outBreak, r.doReturn(d)
		case "rewrite":
			o, res := r.doRewrite(d)
			if res != nil || o != outNext {
				return o, res
			}
		case "if":
			if !r.evalIf(d) {
				continue
			}
			if !server {
				r.ifCtx = d
			}
			r.depth++
			o, res := r.execRewrite(d.Block, server)
			r.depth--
			if res != nil || o != outNext {
				return o, res
			}
		}
	}
	return outNext, nil
}

// splitTemplate splits a rewrite replacement at its first literal "?"
// (one that is not produced by a variable).
func splitTemplate(s string) (uri, args string, hasQ bool) {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '$':
			if i+1 < len(s) && s[i+1] == '{' {
				if end := strings.IndexByte(s[i:], '}'); end > 0 {
					i += end
				}
			}
		case '?':
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

func (r *run) doRewrite(d *Directive) (outcome, *Result) {
	if len(d.Args) < 2 || len(d.Args) > 3 {
		r.warn(note("directive_bad", d.Src(), "directive", d.Name))
		return outNext, nil
	}
	re, err := r.regex(d.Args[0], false)
	if err != nil {
		r.warn(note("regex_bad", d.Src(), "regex", d.Args[0], "error", err.Error()))
		return outNext, nil
	}
	m, err := re.Exec(r.uri)
	if err != nil {
		r.warn(note("regex_timeout", d.Src(), "regex", d.Args[0]))
	}
	if m == nil {
		r.step("rewrite", "rewrite_nomatch", lvlSkip, d.Src(), "regex", d.Args[0], "uri", r.uri)
		return outNext, nil
	}
	r.setCaps(m)
	flag := ""
	if len(d.Args) == 3 {
		flag = d.Args[2]
	}
	tmpl := d.Args[1]
	tu, ta, hasQ := splitTemplate(tmpl)
	r.depth++
	newURI := r.expand(tu)
	newArgs := r.expand(ta)
	r.depth--
	args := r.args
	if hasQ {
		if strings.HasSuffix(tmpl, "?") || args == "" {
			args = newArgs
		} else if newArgs != "" {
			args = newArgs + "&" + args
		}
	}
	params := []string{"regex", d.Args[0], "uri", r.uri, "result", newURI, "flag", flag, "captures", capsList(m.Groups)}
	if args != r.args {
		params = append(params, "args", args)
	}
	if flag == "redirect" || flag == "permanent" || isRedirectURL(tu) {
		code := 302
		if flag == "permanent" {
			code = 301
		}
		target := newURI
		if args != "" {
			target += "?" + args
		}
		if !isRedirectURL(tu) {
			target = r.absoluteURL(target)
		}
		r.step("rewrite", "rewrite_redirect", lvlFinal, d.Src(), append(params, "code", strconv.Itoa(code), "target", target)...)
		return outBreak, r.redirect(code, target)
	}
	r.uri, r.args = newURI, args
	r.internal = true
	r.validUnparsed = false
	switch flag {
	case "last":
		r.uriChanged = true
		r.step("rewrite", "rewrite_last", lvlMatch, d.Src(), params...)
		return outLast, nil
	case "break":
		r.uriChanged = false
		r.validLocation = false
		r.step("rewrite", "rewrite_break", lvlMatch, d.Src(), params...)
		return outBreak, nil
	case "":
		r.uriChanged = true
		r.step("rewrite", "rewrite_continue", lvlMatch, d.Src(), params...)
		return outNext, nil
	}
	r.warn(note("rewrite_flag_bad", d.Src(), "flag", flag))
	r.uriChanged = true
	return outNext, nil
}

// evalIf evaluates the condition of an if directive.
func (r *run) evalIf(d *Directive) bool {
	args := append([]string(nil), d.Args...)
	if len(args) > 0 {
		args[0] = strings.TrimPrefix(args[0], "(")
		if args[0] == "" {
			args = args[1:]
		}
	}
	if n := len(args); n > 0 {
		args[n-1] = strings.TrimSuffix(args[n-1], ")")
		if args[n-1] == "" && n > 1 && !strings.HasSuffix(d.Args[len(d.Args)-1], `"")`) {
			args = args[:n-1]
		}
	}
	cond := strings.Join(args, " ")
	var ok bool
	detail := ""
	r.depth++
	switch {
	case len(args) == 1:
		v := r.expand(args[0])
		ok = v != "" && v != "0"
		detail = strconv.Quote(v)
	case len(args) == 2:
		p := r.expand(args[1])
		neg := strings.HasPrefix(args[0], "!")
		switch strings.TrimPrefix(args[0], "!") {
		case "-f":
			ok = r.fs.isFile(p)
		case "-d":
			ok = r.fs.isDir(p)
		case "-e":
			ok = r.fs.isFile(p) || r.fs.isDir(p)
		case "-x":
			ok = r.fs.isFile(p)
		default:
			r.warn(note("if_bad", d.Src()))
		}
		if neg {
			ok = !ok
		}
		detail = p
	case len(args) == 3:
		lhs := r.expand(args[0])
		switch op := args[1]; op {
		case "=", "!=":
			rhs := r.expand(args[2])
			ok = (lhs == rhs) == (op == "=")
			detail = strconv.Quote(lhs) + " " + op + " " + strconv.Quote(rhs)
		case "~", "~*", "!~", "!~*":
			re, err := r.regex(args[2], strings.HasSuffix(op, "*"))
			if err != nil {
				r.warn(note("regex_bad", d.Src(), "regex", args[2], "error", err.Error()))
				break
			}
			m, err := re.Exec(lhs)
			if err != nil {
				r.warn(note("regex_timeout", d.Src(), "regex", args[2]))
			}
			ok = m != nil
			if ok {
				r.setCaps(m)
			}
			if strings.HasPrefix(op, "!") {
				ok = !ok
			}
			detail = strconv.Quote(lhs) + " " + op + " " + args[2]
			if m != nil && len(m.Groups) > 1 {
				detail += "  " + capsList(m.Groups)
			}
		default:
			r.warn(note("if_bad", d.Src()))
		}
	default:
		r.warn(note("if_bad", d.Src()))
	}
	r.depth--
	code, lvl := "if_false", lvlSkip
	if ok {
		code, lvl = "if_true", lvlMatch
	}
	r.step("rewrite", code, lvl, d.Src(), "cond", cond, "detail", detail)
	return ok
}

func isRedirectCode(c int) bool {
	return c == 301 || c == 302 || c == 303 || c == 307 || c == 308
}

func (r *run) doReturn(d *Directive) *Result {
	if len(d.Args) == 0 || len(d.Args) > 2 {
		r.warn(note("directive_bad", d.Src(), "directive", d.Name))
		return r.finish(500, d.Src())
	}
	if r.loc != nil {
		if rules := r.effAll("allow", "deny"); len(rules) > 0 {
			r.warn(note("return_before_access", d.Src(), "rule", rules[0].Src().String()))
		} else if a, _ := r.eff("auth_basic"); a != nil && len(a.Args) > 0 && a.Args[0] != "off" {
			r.warn(note("return_before_access", d.Src(), "rule", a.Src().String()))
		}
	}
	if len(d.Args) == 1 && isRedirectURL(d.Args[0]) {
		target := r.expand(d.Args[0])
		r.step("rewrite", "return_redirect", lvlFinal, d.Src(), "code", "302", "target", target)
		return r.redirect(302, target)
	}
	code, err := strconv.Atoi(d.Args[0])
	if err != nil || code < 0 || code > 999 {
		r.warn(note("directive_bad", d.Src(), "directive", d.Name))
		return r.finish(500, d.Src())
	}
	text := ""
	if len(d.Args) == 2 {
		r.respStatus = code // ngx_http_send_response sets it before the text
		r.depth++
		text = r.expand(d.Args[1])
		r.depth--
	}
	switch {
	case code == 444:
		r.step("rewrite", "return_close", lvlFinal, d.Src())
		return r.result("close", 444)
	case isRedirectCode(code):
		target := text
		if target != "" && !strings.Contains(target, "://") {
			target = r.absoluteURL(target)
		}
		r.step("rewrite", "return_redirect", lvlFinal, d.Src(), "code", strconv.Itoa(code), "target", target)
		return r.redirect(code, target)
	case len(d.Args) == 2:
		r.step("rewrite", "return_text", lvlFinal, d.Src(), "code", strconv.Itoa(code), "text", text)
		res := r.result("return", code)
		res.Body = text
		res.Handler, res.HandlerSrc = d.String(), d.Src()
		return res
	}
	r.step("rewrite", "return_code", lvlFinal, d.Src(), "code", strconv.Itoa(code))
	if code >= 300 {
		return r.finish(code, d.Src())
	}
	res := r.result("return", code)
	res.Handler, res.HandlerSrc = d.String(), d.Src()
	return res
}

func (r *run) redirect(code int, target string) *Result {
	if res := r.errorPageFor(code); res != nil {
		return res
	}
	res := r.result("redirect", code)
	res.Target = target
	res.Headers = append([]Header{{Name: "Location", Value: target}}, res.Headers...)
	return res
}

// finish ends the request with an error status, honouring error_page.
func (r *run) finish(code int, src *Src) *Result {
	if res := r.errorPageFor(code); res != nil {
		return res
	}
	_ = src // the step that caused the error already points to it
	return r.result("error", code)
}

// errorPageFor applies a matching error_page, or returns nil.
func (r *run) errorPageFor(code int) *Result {
	if code < 300 || r.uriChanges <= 0 {
		return nil
	}
	if r.errorPage {
		if d, _ := r.eff("recursive_error_pages"); d == nil || len(d.Args) == 0 || d.Args[0] != "on" {
			return nil
		}
	}
	for _, d := range r.effAll("error_page") {
		if len(d.Args) < 2 {
			continue
		}
		target := d.Args[len(d.Args)-1]
		override, hasOverride := 0, false
		var codes []string
		for _, a := range d.Args[:len(d.Args)-1] {
			if strings.HasPrefix(a, "=") {
				hasOverride = true
				override, _ = strconv.Atoi(a[1:])
				continue
			}
			codes = append(codes, a)
		}
		hit := false
		for _, c := range codes {
			if c == strconv.Itoa(code) {
				hit = true
				break
			}
		}
		if !hit {
			continue
		}
		r.errorPage = true
		switch {
		case hasOverride && override > 0:
			r.forceStatus = override
		case hasOverride:
			r.forceStatus = -1
		default:
			r.forceStatus = code
		}
		// $status in the handler: the error code, the "=code" override, or
		// with a bare "=" whatever the handler answers.
		r.errStatus = max(r.forceStatus, 0)
		t := r.expand(target)
		r.step("error_page", "error_page", lvlMatch, d.Src(), "code", strconv.Itoa(code), "target", t)
		switch {
		case strings.HasPrefix(t, "@"):
			if r.method != "HEAD" {
				r.method = "GET"
			}
			return r.gotoNamed(t[1:], d.Src())
		case isRedirectURL(target):
			rc := 302
			if isRedirectCode(override) {
				rc = override
			}
			r.forceStatus = 0
			res := r.result("redirect", rc)
			res.Target = t
			res.Headers = append([]Header{{Name: "Location", Value: t}}, res.Headers...)
			return res
		default:
			if r.method != "HEAD" {
				r.method = "GET"
			}
			u, a, _ := splitArgs(t)
			return r.internalRedirect(u, a, d.Src())
		}
	}
	return nil
}

func (r *run) internalRedirect(uri, args string, src *Src) *Result {
	if !r.decChanges() {
		return r.cycleError(src)
	}
	r.redirects++
	r.uri, r.args = uri, args
	r.internal = true
	r.validUnparsed = false
	r.step("redirect", "internal_redirect", lvlInfo, src, "uri", uri, "args", args)
	return r.loop(phServerRewrite)
}

func (r *run) gotoNamed(name string, src *Src) *Result {
	if !r.decChanges() {
		return r.cycleError(src)
	}
	r.redirects++
	loc := r.server.Named[name]
	if loc == nil {
		r.step("redirect", "named_missing", lvlError, src, "name", "@"+name)
		return r.result("error", 500)
	}
	r.loc, r.ifCtx = loc, nil
	r.internal = true
	r.validLocation = true
	r.step("redirect", "named_location", lvlInfo, loc.D.Src(), "name", "@"+name)
	return r.loop(phLocRewrite)
}
