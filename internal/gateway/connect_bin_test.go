package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConnectBinaryIgnoresRetiredNames(t *testing.T) {
	g, h, _, _ := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() { _ = g.Access.Close() })
	g.ConnectBinDir = t.TempDir()
	for _, name := range []string{"tollarch-connect-linux-amd64", "tollarch-connect-windows-arm64.exe"} {
		if err := os.WriteFile(filepath.Join(g.ConnectBinDir, name), []byte("retired binary"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/connect/bin/"+path, nil))
		return w
	}
	w := get("manifest.json")
	var man connectBinManifest
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &man) != nil || man.Available || len(man.Targets) != 0 {
		t.Errorf("expected an empty manifest, got %d %s", w.Code, w.Body)
	}
	for _, path := range []string{"SHA256SUMS", "linux/amd64", "windows/arm64"} {
		if got := get(path).Code; got != http.StatusNotFound {
			t.Errorf("GET /connect/bin/%s returned %d, want 404", path, got)
		}
	}
}

func TestConnectBinaryDistributionEndpoints(t *testing.T) {
	// 1. 缺失目录应安全降级为 available=false / SHA256SUMS 404，绝不报错。
	g, h, _, _ := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() { _ = g.Access.Close() })
	g.ConnectBinDir = filepath.Join(t.TempDir(), "missing")

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/connect/bin/manifest.json", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("manifest missing dir status=%d", w.Code)
	}
	var emptyManifest connectBinManifest
	if err := json.Unmarshal(w.Body.Bytes(), &emptyManifest); err != nil || emptyManifest.Available || len(emptyManifest.Targets) != 0 {
		t.Fatalf("unexpected empty manifest: %+v err=%v", emptyManifest, err)
	}

	wSum := httptest.NewRecorder()
	h.ServeHTTP(wSum, httptest.NewRequest(http.MethodGet, "/connect/bin/SHA256SUMS", nil))
	if wSum.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for empty SHA256SUMS, got %d", wSum.Code)
	}

	// 2. 放置合法常规文件及一个恶意软链接：仅暴露合法白名单二进制，拒绝软链接与未收录平台。
	binDir := t.TempDir()
	g.ConnectBinDir = binDir
	linuxPayload := []byte("ELF-fixture-tollarch-connect")
	if err := os.WriteFile(filepath.Join(binDir, "tollarch-linux-amd64"), linuxPayload, 0o755); err != nil {
		t.Fatal(err)
	}
	secretTarget := filepath.Join(t.TempDir(), "host-secret")
	if err := os.WriteFile(secretTarget, []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretTarget, filepath.Join(binDir, "tollarch-darwin-arm64")); err != nil {
		t.Fatal(err)
	}

	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/connect/bin/manifest.json", nil))
	var man connectBinManifest
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &man) != nil {
		t.Fatalf("manifest failed: %d %s", w.Code, w.Body.String())
	}
	if !man.Available || len(man.Targets) != 1 || man.Targets[0].Filename != "tollarch-linux-amd64" {
		t.Fatalf("expected only linux/amd64 regular file in manifest, got %+v", man.Targets)
	}
	// 版本只来自同目录的 VERSION 文件；缺失或内容异常时不给出版本。
	for content, want := range map[string]string{"v1.2.3\n": "v1.2.3", "<b>v1</b>": ""} {
		if err := os.WriteFile(filepath.Join(binDir, "VERSION"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := g.connectBinVersion(); got != want {
			t.Fatalf("version from %q = %q, want %q", content, got, want)
		}
	}
	if err := os.Remove(filepath.Join(binDir, "VERSION")); err != nil || g.connectBinVersion() != "" {
		t.Fatalf("version without a VERSION file: %v", err)
	}

	sumBytes := sha256.Sum256(linuxPayload)
	wantHash := hex.EncodeToString(sumBytes[:])
	if man.Targets[0].SHA256 != wantHash || man.Targets[0].Size != int64(len(linuxPayload)) {
		t.Fatalf("hash or size mismatch: %+v", man.Targets[0])
	}

	// SHA256SUMS 必须只包含合法文件且哈希一致
	wSum = httptest.NewRecorder()
	h.ServeHTTP(wSum, httptest.NewRequest(http.MethodGet, "/connect/bin/SHA256SUMS", nil))
	if wSum.Code != http.StatusOK || !strings.Contains(wSum.Body.String(), wantHash+"  tollarch-linux-amd64\n") {
		t.Fatalf("unexpected SHA256SUMS: %d %s", wSum.Code, wSum.Body.String())
	}
	if strings.Contains(wSum.Body.String(), "darwin-arm64") {
		t.Fatal("symlink binary leaked into SHA256SUMS")
	}

	// 合法下载
	wDl := httptest.NewRecorder()
	h.ServeHTTP(wDl, httptest.NewRequest(http.MethodGet, "/connect/bin/linux/amd64", nil))
	if wDl.Code != http.StatusOK || wDl.Body.String() != string(linuxPayload) ||
		wDl.Header().Get("X-Tollarch-Sha256") != wantHash ||
		wDl.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("unexpected download response: code=%d headers=%v", wDl.Code, wDl.Header())
	}
	// The portal prints commands with the manifest's file name; the browser saves the file under this one.
	if got, want := wDl.Header().Get("Content-Disposition"), `attachment; filename="`+man.Targets[0].Filename+`"`; got != want {
		t.Fatalf("download saved as %q, manifest names %q", got, want)
	}

	// 软链接、未收录平台、路径穿越全返回 404（原始 .. 由 ServeMux 重定向规范化，绝不放行）
	for _, badPath := range []string{
		"/connect/bin/darwin/arm64",
		"/connect/bin/freebsd/amd64",
		"/connect/bin/%2e%2e/secret",
		"/connect/bin/..%2fsecret/amd64",
		"/connect/bin/linux/amd64/extra",
	} {
		wBad := httptest.NewRecorder()
		h.ServeHTTP(wBad, httptest.NewRequest(http.MethodGet, badPath, nil))
		if wBad.Code != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", badPath, wBad.Code)
		}
	}
	wClean := httptest.NewRecorder()
	h.ServeHTTP(wClean, httptest.NewRequest(http.MethodGet, "/connect/bin/../secret", nil))
	if wClean.Code != http.StatusTemporaryRedirect && wClean.Code != http.StatusNotFound {
		t.Fatalf("GET /connect/bin/../secret = %d, want 307 or 404", wClean.Code)
	}
}
