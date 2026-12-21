package ngx

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The parity fixtures were recorded from a real nginx (1.31.7, nginx:alpine
// image) running testdata/parityN.conf: status, body and Location header of
// every case. The config's locations answer with "return 200 ..." texts, a
// local upstream on port 9000 echoes "UP $request_uri", and static files
// contain "FILE <path>". The emulator must give the same answers.
type parityFile struct {
	FS    []string `json:"fs"`
	Cases []struct {
		Path     string            `json:"path"`
		Host     string            `json:"host"`
		Headers  map[string]string `json:"headers"`
		Status   int               `json:"status"`
		Body     string            `json:"body"`
		Location string            `json:"location"`
	} `json:"cases"`
}

func TestParityWithRealNginx(t *testing.T) {
	for _, name := range []string{"parity1", "parity2"} {
		t.Run(name, func(t *testing.T) {
			conf, err := os.ReadFile("testdata/" + name + ".conf")
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile("testdata/" + name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			var pf parityFile
			if err := json.Unmarshal(raw, &pf); err != nil {
				t.Fatal(err)
			}
			cfg := load(t, map[string]string{"nginx.conf": string(conf)})
			for _, c := range pf.Cases {
				host, port := c.Host, "8080"
				if strings.HasSuffix(host, ":8081") {
					host, port = strings.TrimSuffix(host, ":8081"), "8081"
				}
				req := Request{URL: "http://" + host + ":" + port + c.Path, FS: FSOptions{Paths: pf.FS}}
				for k, v := range c.Headers {
					req.Headers = append(req.Headers, Header{Name: k, Value: v})
				}
				res := Trace(cfg, req)
				status, body, loc := emulated(res)
				if status != c.Status || (c.Body != "" && body != c.Body) || stripPort(loc) != stripPort(c.Location) {
					t.Errorf("%s %s: nginx (%d %q %q), emulator (%d %q %q) kind=%s", c.Host, c.Path,
						c.Status, c.Body, c.Location, status, body, loc, res.Kind)
				}
			}
		})
	}
}

// emulated reduces a result to what the real server would have sent.
func emulated(res *Result) (int, string, string) {
	switch res.Kind {
	case "return":
		return res.Status, strings.TrimSpace(res.Body), ""
	case "redirect":
		return res.Status, "", res.Target
	case "proxy":
		rest := strings.TrimPrefix(res.Target, "http://")
		up := "/"
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			up = rest[i:]
		}
		status := 200
		if res.Status > 0 {
			status = res.Status
		}
		return status, "UP " + up, ""
	case "static":
		if res.Status == 200 {
			return 200, "FILE " + res.Target, ""
		}
	}
	return res.Status, "", ""
}

func stripPort(s string) string { return strings.Replace(s, ":8080", "", 1) }
