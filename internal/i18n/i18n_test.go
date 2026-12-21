package i18n

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var placeholder = regexp.MustCompile(`\{(\w+)\}`)

func placeholders(s string) []string {
	var out []string
	for _, m := range placeholder.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Every language has exactly the keys of English, with the same placeholders.
func TestCatalogsMatchEnglish(t *testing.T) {
	en := Keys(Default)
	for _, l := range Langs {
		if l.Code == Default {
			continue
		}
		keys := Keys(l.Code)
		for _, k := range en {
			v, ok := Raw(l.Code, k)
			if !ok {
				t.Errorf("%s: missing key %q", l.Code, k)
				continue
			}
			ev, _ := Raw(Default, k)
			if !slices.Equal(placeholders(ev), placeholders(v)) {
				t.Errorf("%s: key %q placeholders %v, English has %v", l.Code, k, placeholders(v), placeholders(ev))
			}
		}
		for _, k := range keys {
			if !Has(k) {
				t.Errorf("%s: extra key %q", l.Code, k)
			}
		}
	}
}

var (
	jsKey   = regexp.MustCompile(`\b(?:t|tn|tHTML|has)\(\s*'([a-z][a-z0-9_]*\.[a-z0-9_.]+)'`)
	htmlKey = regexp.MustCompile(`data-i18n(?:-[a-z-]+)?="([a-z][a-z0-9_.]+)"`)
	goKey   = regexp.MustCompile(`i18n\.T\(\w+,\s*"([a-z][a-z0-9_]*\.[a-z0-9_.]+)"`)
	// Trace steps: r.step("phase", "code", ...) is shown as trace.<code>;
	// notes: note("code", ...) as note.<code>.
	stepCode = regexp.MustCompile(`\.step\("[a-z_]+",\s*"([a-z_]+)"`)
	noteCode = regexp.MustCompile(`\bnote\("([a-z_]+)"`)
	kindCode = regexp.MustCompile(`(?:r\.result|&Result\{Kind:)\(?"([a-z_]+)"`)
)

func TestEveryUsedKeyExists(t *testing.T) {
	root := filepath.Join("..", "..")
	seen := 0
	check := func(path, key string) {
		seen++
		if strings.HasSuffix(key, "_") || strings.HasSuffix(key, ".") {
			return // built at run time from a prefix, e.g. "content_"+kind
		}
		if !Has(key) {
			t.Errorf("%s: key %q is not in the catalog", path, key)
		}
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "bin", "locales", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		src := string(b)
		switch filepath.Ext(path) {
		case ".js":
			for _, m := range jsKey.FindAllStringSubmatch(src, -1) {
				check(path, m[1])
			}
		case ".html":
			for _, m := range htmlKey.FindAllStringSubmatch(src, -1) {
				check(path, m[1])
			}
		case ".go":
			for _, m := range goKey.FindAllStringSubmatch(src, -1) {
				check(path, m[1])
			}
			for _, m := range stepCode.FindAllStringSubmatch(src, -1) {
				check(path, "trace."+m[1])
			}
			for _, m := range noteCode.FindAllStringSubmatch(src, -1) {
				check(path, "note."+m[1])
			}
			for _, m := range kindCode.FindAllStringSubmatch(src, -1) {
				check(path, "kind."+m[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen < 200 {
		t.Errorf("found only %d key uses; the patterns no longer match the code", seen)
	}
}

// No Cyrillic (or other non-English text) outside the translation catalogs
// and the language list.
func TestEnglishOnly(t *testing.T) {
	cyr := regexp.MustCompile(`\p{Cyrillic}`)
	root := filepath.Join("..", "..")
	exts := map[string]bool{".go": true, ".js": true, ".html": true, ".css": true, ".md": true, ".yml": true, ".yaml": true, ".conf": true, ".json": true}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "bin", "locales":
				return filepath.SkipDir
			}
			return nil
		}
		if !exts[filepath.Ext(path)] {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(b), "\n") {
			if !cyr.MatchString(line) {
				continue
			}
			// the language list names each language in itself
			if strings.Contains(line, `"ru", "Русский"`) || strings.Contains(line, `code: 'ru', name: 'Русский'`) {
				continue
			}
			t.Errorf("%s:%d: non-English text: %s", path, i+1, strings.TrimSpace(line))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
