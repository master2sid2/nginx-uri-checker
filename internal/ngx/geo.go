package ngx

import (
	"net/netip"
	"slices"
	"strings"
)

// Geo is a geo block: a variable whose value depends on an IP address,
// by default the client address.
type Geo struct {
	D       *Directive
	Source  string // "$remote_addr" unless given
	Var     string
	Default *mapEntry
	Ranges  bool
	Nets    []*geoNet
	Proxies []netip.Prefix
	// ProxyRecursive takes the last address in X-Forwarded-For that is not
	// a trusted proxy, not just the last address.
	ProxyRecursive bool
}

type geoNet struct {
	pfx      netip.Prefix // non-ranges mode
	from, to netip.Addr   // ranges mode
	ent      *mapEntry
}

func (g *geoNet) contains(a netip.Addr) bool {
	if g.pfx.IsValid() {
		return g.pfx.Contains(a)
	}
	return a.BitLen() == g.from.BitLen() && g.from.Compare(a) <= 0 && a.Compare(g.to) <= 0
}

// parseNet reads "10.0.0.0/8" or "1.2.3.4" (a single address). Low bits
// beyond the mask are dropped, as nginx does with a warning.
func parseNet(s string) (netip.Prefix, bool) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return netip.Prefix{}, false
		}
		return netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-unmapBits(p.Addr())).Masked(), true
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, false
	}
	a = a.Unmap()
	return netip.PrefixFrom(a, a.BitLen()), true
}

func unmapBits(a netip.Addr) int {
	if a.Is4In6() {
		return 96
	}
	return 0
}

func (cfg *Config) addGeo(d *Directive) {
	if !d.HasBlock || len(d.Args) < 1 || len(d.Args) > 2 {
		cfg.Notes = append(cfg.Notes, note("map_bad", d.Src()))
		return
	}
	g := &Geo{D: d, Source: "$remote_addr", Var: strings.TrimPrefix(d.Args[len(d.Args)-1], "$")}
	if len(d.Args) == 2 {
		g.Source = d.Args[0]
	}
	for _, e := range d.Block {
		switch {
		case e.Name == "ranges" && len(e.Args) == 0:
			g.Ranges = true
			continue
		case e.Name == "proxy_recursive" && len(e.Args) == 0:
			g.ProxyRecursive = true
			continue
		case e.Name == "include":
			continue // already expanded
		case e.Name == "proxy" && len(e.Args) == 1:
			if p, ok := parseNet(e.Args[0]); ok {
				g.Proxies = append(g.Proxies, p)
			} else {
				cfg.Notes = append(cfg.Notes, note("geo_net_bad", e.Src(), "net", e.Args[0]))
			}
			continue
		case e.Name == "delete" && len(e.Args) == 1:
			g.delete(e.Args[0])
			continue
		}
		if len(e.Args) != 1 {
			cfg.Notes = append(cfg.Notes, note("map_entry_bad", e.Src()))
			continue
		}
		ent := &mapEntry{key: e.Name, value: e.Args[0], src: e.Src()}
		if e.Name == "default" {
			g.Default = ent
			continue
		}
		n, ok := g.parse(e.Name)
		if !ok {
			cfg.Notes = append(cfg.Notes, note("geo_net_bad", e.Src(), "net", e.Name))
			continue
		}
		n.ent = ent
		if g.Ranges {
			if other := g.overlap(n); other != nil {
				// nginx -t fails: range "a-b" overlaps "c-d"
				cfg.Notes = append(cfg.Notes, note("geo_range_overlap", e.Src(), "range", e.Name, "other", other.ent.key))
				continue
			}
			g.Nets = slices.DeleteFunc(g.Nets, func(o *geoNet) bool { return o.from == n.from && o.to == n.to })
		} else {
			// A repeated network replaces the old value.
			g.Nets = slices.DeleteFunc(g.Nets, func(o *geoNet) bool { return o.pfx == n.pfx })
		}
		g.Nets = append(g.Nets, n)
	}
	if _, ok := cfg.Maps[g.Var]; ok {
		cfg.Notes = append(cfg.Notes, note("map_duplicate", d.Src(), "var", g.Var, "other", cfg.Maps[g.Var].D.Src().String()))
		delete(cfg.Maps, g.Var)
	}
	if old, ok := cfg.Geos[g.Var]; ok {
		cfg.Notes = append(cfg.Notes, note("map_duplicate", d.Src(), "var", g.Var, "other", old.D.Src().String()))
	}
	cfg.Geos[g.Var] = g
}

func (g *Geo) parse(s string) (*geoNet, bool) {
	if g.Ranges {
		from, to, ok := strings.Cut(s, "-")
		if !ok {
			return nil, false
		}
		a, err1 := netip.ParseAddr(from)
		b, err2 := netip.ParseAddr(to)
		if err1 != nil || err2 != nil || a.BitLen() != b.BitLen() || b.Less(a) {
			return nil, false
		}
		return &geoNet{from: a.Unmap(), to: b.Unmap()}, true
	}
	p, ok := parseNet(s)
	if !ok {
		return nil, false
	}
	return &geoNet{pfx: p}, true
}

// overlap returns a range that n crosses: nginx accepts a new range only
// when it lies inside an existing one (it then wins there) or repeats it.
func (g *Geo) overlap(n *geoNet) *geoNet {
	for _, o := range g.Nets {
		if n.from.BitLen() != o.from.BitLen() || n.to.Less(o.from) || o.to.Less(n.from) {
			continue
		}
		inside := !n.from.Less(o.from) && !o.to.Less(n.to)
		if !inside {
			return o
		}
	}
	return nil
}

func (g *Geo) delete(s string) {
	n, ok := g.parse(s)
	if !ok {
		return
	}
	g.Nets = slices.DeleteFunc(g.Nets, func(o *geoNet) bool {
		if g.Ranges {
			return o.from == n.from && o.to == n.to
		}
		return o.pfx == n.pfx
	})
}

// lookup returns the entry for addr: the longest matching network, or in
// ranges mode the last range that contains it.
func (g *Geo) lookup(a netip.Addr) *mapEntry {
	var best *geoNet
	for _, n := range g.Nets {
		if !n.contains(a) {
			continue
		}
		if g.Ranges || best == nil || n.pfx.Bits() >= best.pfx.Bits() {
			best = n
		}
	}
	if best == nil {
		return nil
	}
	return best.ent
}

func (g *Geo) trusted(a netip.Addr) bool {
	for _, p := range g.Proxies {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// evalGeo computes a geo variable like ngx_http_geo_module.
func (r *run) evalGeo(name string) string {
	g := r.cfg.Geos[name]
	if v, ok := r.mapCache[name]; ok {
		return v
	}
	r.depth++
	input := strings.TrimSpace(r.expand(g.Source))
	r.depth--
	addr, err := netip.ParseAddr(input)
	if err != nil {
		// nginx looks up INADDR_NONE when the source is not an address.
		addr = netip.AddrFrom4([4]byte{255, 255, 255, 255})
	}
	addr = addr.Unmap()
	params := []string{"var", "$" + name, "input", input}
	if g.Source == "$remote_addr" && len(g.Proxies) > 0 && g.trusted(addr) {
		if real, ok := g.forwarded(r.getVar("http_x_forwarded_for")); ok {
			params = append(params, "forwarded", real.String())
			addr = real
		}
	}
	val, reason, key := "", "none", ""
	var src *Src
	if ent := g.lookup(addr); ent != nil {
		val, key, src = ent.value, ent.key, ent.src
		reason = "net"
		if g.Ranges {
			reason = "range"
		}
	} else if g.Default != nil {
		val, key, src = g.Default.value, "default", g.Default.src
		reason = "default"
	}
	if src == nil {
		src = g.D.Src()
	}
	params = append(params, "value", val, "reason", reason, "key", key, "addr", addr.String())
	r.step("map", "geo_eval", lvlInfo, src, params...)
	r.mapCache[name] = val
	return val
}

// forwarded picks the client address from X-Forwarded-For: the last one,
// or with proxy_recursive the last one that is not a trusted proxy.
func (g *Geo) forwarded(xff string) (netip.Addr, bool) {
	return forwardedAddr(xff, g.trusted, g.ProxyRecursive)
}

// forwardedAddr follows ngx_http_get_forwarded_addr: it takes the last
// address of a comma-separated list; when recursive, it keeps walking left
// while the address taken is trusted. An unparsable entry stops the walk
// at the last good address.
func forwardedAddr(list string, trusted func(netip.Addr) bool, recursive bool) (netip.Addr, bool) {
	if strings.TrimSpace(list) == "" {
		return netip.Addr{}, false
	}
	parts := strings.Split(list, ",")
	var last netip.Addr
	for i := len(parts) - 1; i >= 0; i-- {
		a, ok := parseAddrPort(strings.TrimSpace(parts[i]))
		if !ok {
			break
		}
		last = a
		if !recursive || !trusted(last) {
			return last, true
		}
	}
	return last, last.IsValid()
}

// parseAddrPort reads "1.2.3.4", "1.2.3.4:80", "::1" or "[::1]:80".
func parseAddrPort(s string) (netip.Addr, bool) {
	if a, err := netip.ParseAddr(s); err == nil {
		return a.Unmap(), true
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap(), true
	}
	return netip.Addr{}, false
}
