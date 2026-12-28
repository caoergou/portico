package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const defaultConnectBinDir = "/etc/portico/connect-bin"

type connectBinSpec struct {
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	Filename string `json:"filename"`
}

// connectBinSpecs 定义允许对外分发的静态白名单目标平台，防止路径穿越或越权读取。
var connectBinSpecs = []connectBinSpec{
	{OS: "darwin", Arch: "arm64", Filename: "portico-darwin-arm64"},
	{OS: "darwin", Arch: "amd64", Filename: "portico-darwin-amd64"},
	{OS: "linux", Arch: "amd64", Filename: "portico-linux-amd64"},
	{OS: "linux", Arch: "arm64", Filename: "portico-linux-arm64"},
	{OS: "windows", Arch: "amd64", Filename: "portico-windows-amd64.exe"},
	{OS: "windows", Arch: "arm64", Filename: "portico-windows-arm64.exe"},
}

type connectBinTarget struct {
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	Filename string `json:"filename"`
	URL      string `json:"url"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
	diskPath string
	modTime  time.Time
}

type connectBinManifest struct {
	Available bool `json:"available"`
	// Version 来自构建时写在同一目录的 VERSION 文件；没有该文件时省略，不用网关自身版本代替。
	Version string             `json:"version,omitempty"`
	Targets []connectBinTarget `json:"targets"`
}

func (g *Gateway) connectBinDir() string {
	if g != nil && strings.TrimSpace(g.ConnectBinDir) != "" {
		return strings.TrimSpace(g.ConnectBinDir)
	}
	if env := strings.TrimSpace(os.Getenv("PORTICO_CONNECT_BIN_DIR")); env != "" {
		return env
	}
	return defaultConnectBinDir
}

func findConnectBinSpec(osName, arch string) (connectBinSpec, bool) {
	for _, spec := range connectBinSpecs {
		if spec.OS == osName && spec.Arch == arch {
			return spec, true
		}
	}
	return connectBinSpec{}, false
}

func inspectConnectBinFile(dir string, spec connectBinSpec) (connectBinTarget, bool) {
	if dir == "" {
		return connectBinTarget{}, false
	}
	fullPath := filepath.Join(dir, spec.Filename)
	info, err := os.Lstat(fullPath)
	if errors.Is(err, os.ErrNotExist) {
		legacyName := strings.Replace(spec.Filename, "portico-", "portico-connect-", 1)
		fullPath = filepath.Join(dir, legacyName)
		info, err = os.Lstat(fullPath)
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() <= 0 {
		return connectBinTarget{}, false
	}
	f, err := os.Open(fullPath)
	if err != nil {
		return connectBinTarget{}, false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return connectBinTarget{}, false
	}
	return connectBinTarget{
		OS:       spec.OS,
		Arch:     spec.Arch,
		Filename: spec.Filename,
		URL:      "/connect/bin/" + spec.OS + "/" + spec.Arch,
		SHA256:   hex.EncodeToString(h.Sum(nil)),
		Size:     info.Size(),
		diskPath: fullPath,
		modTime:  info.ModTime(),
	}, true
}

func (g *Gateway) listConnectBinTargets() []connectBinTarget {
	dir := g.connectBinDir()
	out := make([]connectBinTarget, 0, len(connectBinSpecs))
	for _, spec := range connectBinSpecs {
		if t, ok := inspectConnectBinFile(dir, spec); ok {
			out = append(out, t)
		}
	}
	return out
}

var connectBinVersionFormat = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)

func (g *Gateway) connectBinVersion() string {
	path := filepath.Join(g.connectBinDir(), "VERSION")
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() || info.Size() > 128 {
		return ""
	}
	raw, err := os.ReadFile(path)
	if version := strings.TrimSpace(string(raw)); err == nil && connectBinVersionFormat.MatchString(version) {
		return version
	}
	return ""
}

func (g *Gateway) handleConnectBinManifest(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-cache")
	targets := g.listConnectBinTargets()
	out := connectBinManifest{Available: len(targets) > 0, Targets: targets}
	if out.Available {
		out.Version = g.connectBinVersion()
	}
	writeJSON(w, http.StatusOK, out)
}

func (g *Gateway) handleConnectBinChecksums(w http.ResponseWriter, r *http.Request) {
	targets := g.listConnectBinTargets()
	if len(targets) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "public, max-age=300")
	var b strings.Builder
	for _, t := range targets {
		fmt.Fprintf(&b, "%s  %s\n", t.SHA256, t.Filename)
	}
	_, _ = io.WriteString(w, b.String())
}

func (g *Gateway) handleConnectBinDownload(w http.ResponseWriter, r *http.Request) {
	spec, ok := findConnectBinSpec(r.PathValue("os"), r.PathValue("arch"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	target, ok := inspectConnectBinFile(g.connectBinDir(), spec)
	if !ok {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(target.diskPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, target.Filename))
	w.Header().Set("X-Portico-Sha256", target.SHA256)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "public, max-age=300")
	http.ServeContent(w, r, target.Filename, target.modTime, f)
}
