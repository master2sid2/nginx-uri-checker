package server

import (
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// limiter is a token bucket per client IP.
type limiter struct {
	mu      sync.Mutex
	rate    float64 // tokens per second
	burst   float64
	buckets map[string]*bucket
	now     func() time.Time
	lastGC  time.Time
}

type bucket struct {
	tokens float64
	seen   time.Time
}

func newLimiter(perSecond, burst float64) *limiter {
	return &limiter{rate: perSecond, burst: burst, buckets: map[string]*bucket{}, now: time.Now}
}

// allow takes one token for key. When the bucket is empty it returns false
// and how long to wait for the next token.
func (l *limiter) allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.lastGC) > time.Minute {
		l.gcLocked(now)
	}
	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: l.burst, seen: now}
		l.buckets[key] = b
	}
	b.tokens = math.Min(l.burst, b.tokens+now.Sub(b.seen).Seconds()*l.rate)
	b.seen = now
	if b.tokens < 1 {
		return false, time.Duration((1 - b.tokens) / l.rate * float64(time.Second))
	}
	b.tokens--
	return true, 0
}

// gcLocked forgets buckets that are full again.
func (l *limiter) gcLocked(now time.Time) {
	l.lastGC = now
	full := time.Duration(l.burst / l.rate * float64(time.Second))
	for k, b := range l.buckets {
		if now.Sub(b.seen) > full {
			delete(l.buckets, k)
		}
	}
}

// rateLimit applies the per-IP limits to the API: a general one and a
// stricter one for creating sessions. Health checks are not limited.
func (s *Server) rateLimit(next http.Handler) http.Handler {
	if s.opt.RateLimit <= 0 {
		return next
	}
	general := newLimiter(s.opt.RateLimit, math.Max(10, 3*s.opt.RateLimit))
	sessions := newLimiter(10.0/60, 20) // 10 new sessions a minute, 20 at once
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api/health" {
			next.ServeHTTP(w, r)
			return
		}
		ip := s.clientIP(r)
		ok, wait := general.allow(ip)
		if ok && r.Method == http.MethodPost && r.URL.Path == "/api/session" {
			ok, wait = sessions.allow(ip)
		}
		if !ok {
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
			s.writeError(w, r, http.StatusTooManyRequests, "rate_limited", "too many requests", nil)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// parseNets reads a comma or space separated list of CIDRs or bare IPs.
func parseNets(list string) ([]*net.IPNet, error) {
	var out []*net.IPNet
	for _, f := range strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ' ' }) {
		if !strings.Contains(f, "/") {
			ip := net.ParseIP(f)
			if ip == nil {
				return nil, &net.ParseError{Type: "IP address", Text: f}
			}
			bits := 32
			if ip.To4() == nil {
				bits = 128
			}
			f += "/" + strconv.Itoa(bits)
		}
		_, n, err := net.ParseCIDR(f)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

// ParseTrustedProxies checks the -trusted-proxies value.
func ParseTrustedProxies(list string) ([]*net.IPNet, error) { return parseNets(list) }

func inNets(ip net.IP, nets []*net.IPNet) bool {
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}
