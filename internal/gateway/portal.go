package gateway

import (
	"crypto/sha256"
	"embed"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"
)

// webui holds the web/ build output. Only dist/.gitkeep is committed, so a
// checkout without Node still compiles and serves placeholder.html.
//
//go:embed all:webui/dist webui/placeholder.html
var webui embed.FS

func portalHandler() http.Handler {
	app, _ := fs.Sub(webui, "webui/dist")
	return newPortalHandler(app)
}

// Serve the Vite bundle and public artwork only. API and account routes are
// registered ahead of GET / on the gateway mux.
func newPortalHandler(app fs.FS) http.Handler {
	files := http.FileServerFS(app)
	var artworkETags sync.Map
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		p := r.URL.Path
		if strings.HasPrefix(p, "/cli/") {
			// 登录确认页能换出个人密钥，同源页面也不能嵌入它。
			w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
			w.Header().Set("X-Frame-Options", "DENY")
		}
		if p == "/portal" || p == "/portal/" {
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}

		name := strings.TrimPrefix(p, "/")
		if portalPage(name) {
			serveShell(w, r, app)
			return
		}
		file, asset := strings.CutPrefix(name, "assets/")
		isAsset := asset && bundleFile(file)
		isArtwork := !isAsset && portalArtwork(name)
		if !fs.ValidPath(name) || !(isAsset || isArtwork) {
			http.NotFound(w, r)
			return
		}
		info, err := fs.Stat(app, name)
		if err != nil || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		if isAsset {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			files.ServeHTTP(w, r)
			return
		}

		etag, err := artworkContentETag(app, &artworkETags, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", etag) // FileServerFS answers If-None-Match with it
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	})
}

// 懒计算并缓存当前处理器实例内静态插画文件的内容强 ETag。
func artworkContentETag(app fs.FS, cache *sync.Map, name string) (string, error) {
	if cached, ok := cache.Load(name); ok {
		return cached.(string), nil
	}
	data, err := fs.ReadFile(app, name)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	etag := fmt.Sprintf("\"%x\"", sum[:16])
	actual, _ := cache.LoadOrStore(name, etag)
	return actual.(string), nil
}

// Extensionless pages support client-side navigation and direct reloads.
// Missing resources and unknown API paths must never return the shell.
func portalPage(name string) bool {
	if name == "" || name == "index.html" {
		return true
	}
	trimmed := strings.TrimSuffix(name, "/")
	if strings.Contains(name, "\\") || !fs.ValidPath(trimmed) {
		return false
	}
	first, rest, hasSub := strings.Cut(trimmed, "/")
	switch first {
	case "assets", "legacy", "i18n", "provider-icons", "model-icons", "client-icons",
		"admin", "portal", "auth", "invite", "setup", "v1", "v1beta", "mcp", "mock-idp":
		return false
	case "vendors", "models", "people":
		// 支持供应商、模型与成员详情子路由直接刷新，同时拦截隐藏点路径或静态资源后缀。
		if !hasSub {
			return true
		}
		if rest == "" || strings.HasPrefix(path.Base(trimmed), ".") || strings.Contains(rest, "/.") {
			return false
		}
		switch path.Ext(trimmed) {
		case ".js", ".css", ".map", ".html", ".svg", ".png":
			return false
		}
		return true
	case "cli":
		return !hasSub || rest == "login"
	case "connect":
		return name == "connect" || name == "connect/" || name == "connect/tools" || name == "connect/tools/"
	}
	return !strings.Contains(name, ".")
}

// Vite emits content-hashed scripts and styles in one flat directory.
func bundleFile(name string) bool {
	return !strings.HasPrefix(name, ".") && !strings.ContainsAny(name, "/\\") &&
		(strings.HasSuffix(name, ".js") || strings.HasSuffix(name, ".css"))
}

func portalArtwork(name string) bool {
	switch name {
	case "favicon.png", "tollarch.svg", "tollarch-light.svg", "tollarch-dark.svg", "portal-icons.svg",
		"provider-icons/LICENSE.txt", "provider-icons/catalog/LICENSE.txt":
		return true
	}
	switch path.Dir(name) {
	case "client-icons", "model-icons", "provider-icons", "provider-icons/catalog":
		return path.Ext(name) == ".svg" && !strings.HasPrefix(path.Base(name), ".") && !strings.Contains(name, "\\")
	}
	return false
}

func serveShell(w http.ResponseWriter, r *http.Request, app fs.FS) {
	page, err := fs.ReadFile(app, "index.html")
	if err != nil {
		page, _ = webui.ReadFile("webui/placeholder.html")
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	if version, ok := r.Context().Value(demoHead{}).(string); ok {
		page = []byte(strings.Replace(string(page), "<head>", `<head><meta name="tollarch-public-demo" content="`+version+`">`, 1))
		w.Header().Set("Cache-Control", "no-store")
	}
	if r.Method != http.MethodHead {
		_, _ = w.Write(page)
	}
}
