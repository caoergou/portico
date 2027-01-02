package gateway

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"io/fs"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"testing"
)

func TestPortalCatalogArtwork(t *testing.T) {
	// Untrusted provider names may only select artwork in the bundled index.
	raw, err := os.ReadFile("../../web/src/pages/vendors/catalog-marks.json")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	if err := json.Unmarshal(raw, &ids); err != nil {
		t.Fatal(err)
	}
	index := make(map[string]bool)
	valid := regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)
	for _, id := range ids {
		if !valid.MatchString(id) || index[id] {
			t.Fatalf("invalid or duplicate catalog mark %q", id)
		}
		index[id] = true
	}
	for _, id := range []string{"fireworks-ai", "azure", "xai", "mistral", "moonshotai-cn", "minimax-cn", "groq", "volcengine", "tencent-tokenhub", "siliconflow-cn", "zhipuai", "togetherai"} {
		if !index[id] {
			t.Fatalf("missing catalog mark %q", id)
		}
	}
	catalog := os.DirFS("../../web/public/provider-icons/catalog")
	names, err := fs.Glob(catalog, "*.svg")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		body, err := fs.ReadFile(catalog, name)
		if err != nil {
			t.Fatal(err)
		}
		var sprite struct {
			XMLName xml.Name `xml:"http://www.w3.org/2000/svg svg"`
			Symbols []struct {
				ID string `xml:"id,attr"`
			} `xml:"symbol"`
		}
		if err := xml.Unmarshal(body, &sprite); err != nil || len(sprite.Symbols) == 0 {
			t.Fatalf("invalid sprite %q: %v", name, err)
		}
		for _, symbol := range sprite.Symbols {
			id := symbol.ID
			if !index[id] || name != id[:1]+".svg" {
				t.Fatalf("unexpected, duplicated or misplaced symbol %q in %q", id, name)
			}
			delete(index, id)
		}
	}
	if len(index) != 0 {
		t.Fatalf("catalog points to missing artwork: %v", index)
	}
}

// Vite copies public/ verbatim. Verify every URL even on a Go-only checkout,
// then use the same assertions against the actual embed when present.
func TestPortalPublicArtwork(t *testing.T) {
	src := os.DirFS("../../web/public")
	for _, file := range []string{
		"favicon.png", "tollarch.svg", "tollarch-light.svg", "tollarch-dark.svg", "portal-icons.svg",
		"client-icons/claude.svg", "client-icons/codex.svg", "model-icons/claude.svg", "model-icons/gemma.svg",
		"model-icons/glm.svg", "model-icons/grok.svg", "model-icons/kimi.svg", "model-icons/llama.svg", "model-icons/mistral.svg", "model-icons/qwen.svg",
		"provider-icons/LICENSE.txt", "provider-icons/catalog/LICENSE.txt", "provider-icons/anthropic.svg", "provider-icons/deepseek.svg",
		"provider-icons/gemini.svg", "provider-icons/openai.svg", "provider-icons/openrouter.svg", "provider-icons/qwen.svg",
	} {
		body, err := fs.ReadFile(src, file)
		if err != nil || len(body) == 0 || path.Ext(file) == ".txt" && !bytes.Contains(body, []byte("MIT License")) {
			t.Fatalf("missing or invalid public artwork or license %q: %v", file, err)
		}
	}
	handlers := map[string]http.Handler{"source": newPortalHandler(src)}
	if _, err := webui.ReadFile("webui/dist/index.html"); err == nil {
		handlers["embed"] = portalHandler()
	}
	err := fs.WalkDir(src, ".", func(name string, file fs.DirEntry, err error) error {
		if err != nil || file.IsDir() {
			return err
		}
		body, err := fs.ReadFile(src, name)
		if err != nil {
			return err
		}
		media := map[string]string{".svg": "image/svg+xml", ".png": "image/png", ".txt": "text/plain"}[path.Ext(name)]
		for target, h := range handlers {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				w := portalGet(h, method, "/"+name)
				want := body
				if method == http.MethodHead {
					want = nil
				}
				if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), want) || media == "" ||
					!strings.HasPrefix(w.Header().Get("Content-Type"), media) || w.Header().Get("Cache-Control") != "no-cache" {
					t.Fatalf("%s %s /%s = %d %v with %d bytes", target, method, name, w.Code, w.Header(), w.Body.Len())
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
