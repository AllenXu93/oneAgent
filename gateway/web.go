//go:build darwin || linux

package gateway

import (
	"bytes"
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

// webFS holds the built phone client. `all:` keeps the placeholder so the
// package builds before the web app has ever been compiled.
//
//go:embed all:webdist
var webFS embed.FS

// webIndex reports whether the client was actually built. A checkout with only
// the placeholder still compiles and the gateway explains what to run.
func webIndex() (fs.FS, bool) {
	sub, err := fs.Sub(webFS, "webdist")
	if err != nil {
		return nil, false
	}
	if _, err := fs.Stat(sub, "index.html"); err != nil {
		return nil, false
	}
	return sub, true
}

func (g *Gateway) webRoutes() {
	g.mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/app/", http.StatusFound)
	})
	g.mux.Handle("GET /app/", http.HandlerFunc(g.web))
}

// web serves the single-page client. Everything under /app/ that is not a file
// falls back to index.html so hash-free deep links keep working.
func (g *Gateway) web(w http.ResponseWriter, r *http.Request) {
	root, ok := webIndex()
	if !ok {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("oneagent: the phone client is not built\n\n" +
			"run: npm --prefix web install && npm --prefix web run build\n"))
		return
	}
	name := strings.TrimPrefix(path.Clean(r.URL.Path), "/app/")
	if name == "" || name == "." || name == "/" {
		name = "index.html"
	}
	if strings.HasPrefix(name, "..") || strings.Contains(name, `\`) {
		http.NotFound(w, r)
		return
	}
	if info, err := fs.Stat(root, name); err == nil && info.IsDir() {
		name = path.Join(name, "index.html")
	} else if err != nil {
		// A missing asset is a real 404; a missing page is the SPA's.
		if strings.Contains(path.Base(name), ".") {
			http.NotFound(w, r)
			return
		}
		name = "index.html"
	}

	data, err := fs.ReadFile(root, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy",
		"default-src 'self'; img-src 'self' data:; connect-src 'self'; "+
			"style-src 'self' 'unsafe-inline'; script-src 'self'; "+
			"object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	// Go's MIME table comes from /etc/mime.types on Linux, which does not know
	// the PWA manifest. A browser ignores the manifest when it is text/plain.
	switch {
	case strings.HasSuffix(name, ".webmanifest"):
		h.Set("Content-Type", "application/manifest+json")
	case strings.HasSuffix(name, ".svg"):
		h.Set("Content-Type", "image/svg+xml")
	}
	switch {
	case name == "index.html" || name == "terminal.html":
		h.Set("Cache-Control", "no-cache")
	case name == "sw.js" || name == "registerSW.js" || name == "manifest.webmanifest":
		h.Set("Cache-Control", "no-cache")
	case strings.HasPrefix(name, "assets/"):
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	default:
		h.Set("Cache-Control", "public, max-age=3600")
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}
