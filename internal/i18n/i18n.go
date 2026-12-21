// Package i18n holds the interface texts in every language. Catalogs are
// JSON files under locales/<lang>/, one per area, merged per language. A
// value is a string with {name} placeholders, or an object of CLDR plural
// forms ("one", "few", "many", "other"). A key missing in a language falls
// back to English.
package i18n

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
)

//go:embed locales
var files embed.FS

// Default is the language used when nothing else is chosen and the one every
// other language falls back to.
const Default = "en"

// Lang is a supported interface language; Name is written in that language.
type Lang struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

// Langs lists the supported languages in the order the picker shows them.
var Langs = []Lang{{"en", "English"}, {"ru", "Русский"}}

// Supported reports whether code is one of Langs.
func Supported(code string) bool {
	return slices.ContainsFunc(Langs, func(l Lang) bool { return l.Code == code })
}

type message struct {
	text  string
	forms map[string]string
}

func (m *message) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, &m.text); err == nil {
		return nil
	}
	return json.Unmarshal(b, &m.forms)
}

func (m message) MarshalJSON() ([]byte, error) {
	if m.forms != nil {
		return json.Marshal(m.forms)
	}
	return json.Marshal(m.text)
}

var (
	catalogs = map[string]map[string]message{}
	clients  = map[string][]byte{}
	// Version changes whenever any catalog changes, for cache-busting URLs.
	Version string
)

func init() {
	h := sha256.New()
	for _, l := range Langs {
		cat, err := load(l.Code, h)
		if err != nil {
			panic(err)
		}
		catalogs[l.Code] = cat
	}
	Version = hex.EncodeToString(h.Sum(nil))[:12]
	for _, l := range Langs {
		merged := maps.Clone(catalogs[Default])
		maps.Copy(merged, catalogs[l.Code])
		b, err := json.Marshal(merged)
		if err != nil {
			panic(err)
		}
		clients[l.Code] = b
	}
}

func load(lang string, h interface{ Write([]byte) (int, error) }) (map[string]message, error) {
	cat := map[string]message{}
	dir := path.Join("locales", lang)
	entries, err := fs.ReadDir(files, dir)
	if err != nil {
		return nil, fmt.Errorf("i18n: %s: %w", lang, err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := files.ReadFile(path.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		_, _ = h.Write([]byte(lang + "/" + e.Name()))
		_, _ = h.Write(b)
		var part map[string]message
		if err := json.Unmarshal(b, &part); err != nil {
			return nil, fmt.Errorf("i18n: %s/%s: %w", lang, e.Name(), err)
		}
		for k, v := range part {
			if _, dup := cat[k]; dup {
				return nil, fmt.Errorf("i18n: %s: key %q defined twice", lang, k)
			}
			cat[k] = v
		}
	}
	return cat, nil
}

// ClientCatalog is the whole catalog of lang, English filling the gaps, as
// JSON for the browser.
func ClientCatalog(lang string) ([]byte, bool) {
	b, ok := clients[lang]
	return b, ok
}

// T returns the text of key in lang with its {name} placeholders filled from
// args, given as name, value pairs. An unknown key comes back as is.
func T(lang, key string, args ...any) string {
	m, ok := catalogs[lang][key]
	if !ok {
		m, ok = catalogs[Default][key]
	}
	if !ok {
		return key
	}
	text := m.text
	if m.forms != nil {
		text = m.forms["other"]
	}
	if len(args) < 2 || !strings.Contains(text, "{") {
		return text
	}
	pairs := make([]string, 0, len(args))
	for i := 0; i+1 < len(args); i += 2 {
		pairs = append(pairs, "{"+fmt.Sprint(args[i])+"}", fmt.Sprint(args[i+1]))
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

// Has reports whether the English catalog defines key.
func Has(key string) bool {
	_, ok := catalogs[Default][key]
	return ok
}

// Keys returns the keys of lang's own catalog (without the fallback).
func Keys(lang string) []string {
	return slices.Sorted(maps.Keys(catalogs[lang]))
}

// Raw returns the untranslated value of key in lang's own catalog: the
// text, or the plural forms joined, for placeholder checks.
func Raw(lang, key string) (string, bool) {
	m, ok := catalogs[lang][key]
	if !ok {
		return "", false
	}
	if m.forms == nil {
		return m.text, true
	}
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(m.forms)) {
		parts = append(parts, m.forms[k])
	}
	return strings.Join(parts, "\n"), true
}
