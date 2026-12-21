package ngx

import (
	"os"
	"strings"
	"testing"
)

// TestRealIPParity replays testdata/realip.txt ("port|X-Forwarded-For and
// X-Real-IP|body"), recorded from nginx 1.31.7 for a client at 172.17.0.1.
func TestRealIPParity(t *testing.T) {
	conf, err := os.ReadFile("testdata/realip.conf")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("testdata/realip.txt")
	if err != nil {
		t.Fatal(err)
	}
	cfg := load(t, map[string]string{"nginx.conf": "http {\n" + string(conf) + "\n}"})
	n := 0
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		port, rest, _ := strings.Cut(line, "|")
		hdr, want, _ := strings.Cut(rest, "|")
		req := Request{URL: "http://h:" + port + "/", RemoteAddr: "172.17.0.1"}
		if hdr != "" {
			req.Headers = []Header{{Name: "X-Forwarded-For", Value: hdr}, {Name: "X-Real-IP", Value: hdr}}
		}
		if res := Trace(cfg, req); res.Body != want {
			t.Errorf("port %s, header %q:\n got  %q\n want %q", port, hdr, res.Body, want)
		}
		n++
	}
	if n != 36 {
		t.Fatalf("%d cases", n)
	}
}
