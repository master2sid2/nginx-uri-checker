package server

import (
	"embed"
	"io/fs"
	"path"

	"github.com/master2sid2/nginx-uri-checker/internal/ngx"
)

//go:embed example
var exampleFS embed.FS

// exampleFiles returns the demo configuration as it would sit in
// /etc/nginx, so the absolute include paths resolve directly.
func exampleFiles() *ngx.FileSet {
	set := ngx.NewFileSet()
	_ = fs.WalkDir(exampleFS, "example", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := exampleFS.ReadFile(p)
		if err != nil {
			return err
		}
		set.Add(path.Join("/etc/nginx", p[len("example/"):]), string(b))
		return nil
	})
	return set
}

// exampleFSPaths lists the files that "exist" for the demo.
func exampleFSPaths() []string {
	return []string{
		"/var/www/site/public/index.php",
		"/var/www/site/public/index.html",
		"/var/www/site/public/robots.txt",
		"/var/www/site/public/assets/app.js",
		"/var/www/site/public/assets/app.css",
		"/var/www/site/public/errors/404.html",
		"/var/www/site/public/errors/50x.html",
		"/var/www/site/public/blog/index.php",
		"/var/www/site/public/docs/",
		"/var/www/acme/.well-known/acme-challenge/token123",
		"/srv/uploads/2026/photo.jpg",
	}
}
