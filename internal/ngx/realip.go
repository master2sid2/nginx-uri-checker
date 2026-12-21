package ngx

import (
	"net/netip"
	"strings"
)

// realIP emulates ngx_http_realip_module in the post-read phase (http and
// server level): when the connection comes from a set_real_ip_from
// network, the client address is taken from real_ip_header.
func (r *run) realIP() {
	froms := r.effAll("set_real_ip_from")
	if len(froms) == 0 {
		return
	}
	var trusted []netip.Prefix
	for _, d := range froms {
		if len(d.Args) != 1 || strings.HasPrefix(d.Args[0], "unix:") {
			continue
		}
		if p, ok := parseNet(d.Args[0]); ok {
			trusted = append(trusted, p)
		} else {
			r.warn(note("geo_net_bad", d.Src(), "net", d.Args[0]))
		}
	}
	isTrusted := func(a netip.Addr) bool {
		for _, p := range trusted {
			if p.Contains(a) {
				return true
			}
		}
		return false
	}
	header := "X-Real-IP"
	var src *Src
	if d, _ := r.eff("real_ip_header"); d != nil && len(d.Args) == 1 {
		header, src = d.Args[0], d.Src()
	}
	recursive := false
	if d, _ := r.eff("real_ip_recursive"); d != nil && len(d.Args) == 1 && d.Args[0] == "on" {
		recursive = true
	}
	if src == nil {
		src = froms[0].Src()
	}
	addr, ok := parseAddrPort(r.remoteAddr)
	if !ok || !isTrusted(addr) {
		r.step("server", "realip_untrusted", lvlInfo, src, "addr", r.remoteAddr)
		return
	}
	if strings.EqualFold(header, "proxy_protocol") {
		r.step("server", "realip_proxy_protocol", lvlWarn, src)
		return
	}
	value := r.getVar("http_" + strings.ToLower(strings.ReplaceAll(header, "-", "_")))
	real, ok := forwardedAddr(value, isTrusted, recursive)
	if !ok {
		r.step("server", "realip_no_header", lvlInfo, src, "addr", r.remoteAddr, "header", header)
		return
	}
	r.step("server", "realip", lvlMatch, src, "from", r.remoteAddr, "to", real.String(), "header", header, "value", value)
	r.realipAddr = r.remoteAddr
	r.remoteAddr = real.String()
}
