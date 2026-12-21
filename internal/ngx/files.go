package ngx

import (
	"bufio"
	"path"
	"slices"
	"strings"
)

// FileSet is an in-memory set of configuration files. Paths use forward
// slashes; absolute paths (from "nginx -T") start with "/".
type FileSet struct {
	files map[string]string
}

// NewFileSet returns an empty file set.
func NewFileSet() *FileSet { return &FileSet{files: map[string]string{}} }

// CleanPath normalises a path: forward slashes, no "." or ".." elements and
// no leading "./". It returns "" for paths that escape the root.
func CleanPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	abs := strings.HasPrefix(p, "/")
	c := path.Clean("/" + p)
	if c == "/" {
		return ""
	}
	if abs {
		return c
	}
	return strings.TrimPrefix(c, "/")
}

// Add stores a file, replacing an earlier one with the same path.
func (s *FileSet) Add(p, content string) {
	if p = CleanPath(p); p != "" {
		s.files[p] = content
	}
}

// Get returns a file's content.
func (s *FileSet) Get(p string) (string, bool) {
	c, ok := s.files[p]
	return c, ok
}

// Len is the number of files.
func (s *FileSet) Len() int { return len(s.files) }

// Paths returns all paths sorted.
func (s *FileSet) Paths() []string {
	out := make([]string, 0, len(s.files))
	for p := range s.files {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// Clone returns a copy of the set.
func (s *FileSet) Clone() *FileSet {
	c := NewFileSet()
	for k, v := range s.files {
		c.files[k] = v
	}
	return c
}

// Size is the total size of all files in bytes.
func (s *FileSet) Size() int {
	n := 0
	for _, v := range s.files {
		n += len(v)
	}
	return n
}

const dumpMarker = "# configuration file "

// SplitDump splits the output of "nginx -T" into its files. ok is false
// when text does not look like such output. The first file is the main one.
func SplitDump(text string) (files []IncludedFile, ok bool) {
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	var cur *IncludedFile
	var b strings.Builder
	flush := func() {
		if cur != nil {
			cur.Content = b.String()
			files = append(files, *cur)
		}
		b.Reset()
	}
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, dumpMarker) && strings.HasSuffix(line, ":") {
			flush()
			cur = &IncludedFile{Path: strings.TrimSuffix(strings.TrimPrefix(line, dumpMarker), ":")}
			continue
		}
		if cur == nil {
			continue // "nginx: the configuration file ... syntax is ok" lines
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	flush()
	return files, len(files) > 0
}

func hasGlob(p string) bool { return strings.ContainsAny(p, "*?[") }

// match returns the files whose path matches pattern (a glob or a plain
// path), sorted like nginx sorts glob results.
func (s *FileSet) match(pattern string) []string {
	if !hasGlob(pattern) {
		if _, ok := s.files[pattern]; ok {
			return []string{pattern}
		}
		return nil
	}
	var out []string
	for p := range s.files {
		if ok, _ := path.Match(pattern, p); ok {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// resolve finds the files an include pattern refers to. Relative patterns
// are relative to the prefix directory (the directory of the main file).
// An absolute pattern that is not in the set is retried with its leading
// directories stripped, so "/etc/nginx/conf.d/*.conf" finds "conf.d/x.conf"
// in an uploaded folder. via is the pattern that matched.
func (s *FileSet) resolve(pattern, prefix, from string) (paths []string, via string) {
	pattern = strings.ReplaceAll(pattern, "\\", "/")
	var cands []string
	if strings.HasPrefix(pattern, "/") {
		cands = append(cands, path.Clean(pattern))
		parts := strings.Split(strings.TrimPrefix(path.Clean(pattern), "/"), "/")
		for i := 0; i < len(parts); i++ {
			rest := strings.Join(parts[i:], "/")
			if prefix != "" {
				cands = append(cands, path.Join(prefix, rest))
			}
			cands = append(cands, rest)
		}
	} else {
		cands = append(cands, joinRel(prefix, pattern))
		if d := path.Dir(from); d != "." && d != prefix {
			cands = append(cands, joinRel(d, pattern))
		}
		cands = append(cands, CleanPath(pattern))
	}
	seen := map[string]bool{}
	for _, c := range cands {
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		if m := s.match(c); len(m) > 0 {
			return m, c
		}
	}
	return nil, ""
}

func joinRel(dir, p string) string {
	if dir == "" || dir == "." {
		return CleanPath(p)
	}
	if strings.HasPrefix(dir, "/") {
		return path.Join(dir, p)
	}
	return CleanPath(path.Join(dir, p))
}
