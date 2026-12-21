package ngx

import (
	"encoding/json"
	"os"
	"testing"
)

// TestGeoParity replays answers recorded from nginx 1.31.7 with
// testdata/geo.conf. The client address of those requests was 172.17.0.1.
func TestGeoParity(t *testing.T) {
	conf, err := os.ReadFile("testdata/geo.conf")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("testdata/geo.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct{ URL, XFF, Body string }
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	cfg := load(t, map[string]string{"nginx.conf": "http {\n" + string(conf) + "\n}"})
	for _, c := range cases {
		req := Request{URL: c.URL, RemoteAddr: "172.17.0.1"}
		if c.XFF != "" {
			req.Headers = []Header{{Name: "X-Forwarded-For", Value: c.XFF}}
		}
		if res := Trace(cfg, req); res.Body != c.Body {
			t.Errorf("%s xff=%q:\n got  %q\n want %q", c.URL, c.XFF, res.Body, c.Body)
		}
	}
}

func TestGeoRangeOverlap(t *testing.T) {
	cfg := load(t, map[string]string{"nginx.conf": `http {
  geo $arg_ip $r { ranges; 10.0.1.10-10.0.1.20 inner; 10.0.1.0-10.0.1.255 outer; }
  server { listen 80; location / { return 200 "$r"; } }
}`})
	if !hasNote(cfg.Notes, "geo_range_overlap") {
		t.Fatalf("no overlap note: %+v", cfg.Notes)
	}
}
