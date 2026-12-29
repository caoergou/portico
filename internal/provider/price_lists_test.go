package provider

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestCatalogIDsPutTheEntryForTheAddressFirst(t *testing.T) {
	for _, tc := range []struct {
		id, base string
		want     []string
	}{
		{"gemini", "", []string{"google", "gemini"}},
		{"gemini", geminiNativeBase, []string{"google", "gemini"}},
		{"qwen", "https://ws-demo.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", []string{"alibaba-cn", "alibaba", "qwen"}},
		{"qwen", "https://WS-demo.CN-Beijing.maas.aliyuncs.com:443", []string{"alibaba-cn", "alibaba", "qwen"}},
		{"qwen", "https://{workspace}.cn-beijing.maas.aliyuncs.com", []string{"alibaba-cn", "alibaba", "qwen"}},
		{"qwen", "https://ws-demo.ap-southeast-1.maas.aliyuncs.com/apps/anthropic", []string{"alibaba", "alibaba-cn", "qwen"}},
		{"qwen", "https://ws-demo.cn-beijing.maas.aliyuncs.com.example.com", []string{"alibaba", "alibaba-cn", "qwen"}},
		{" Qwen ", "", []string{"alibaba", "alibaba-cn", "qwen"}},
		{"moonshotai-cn", "https://api.moonshot.cn/v1", []string{"moonshotai-cn"}},
		{"moonshotai-cn", "https://api.moonshot.ai/v1", []string{"moonshotai", "moonshotai-cn"}},
		{"minimax-cn", "https://api.minimax.io/anthropic", []string{"minimax", "minimax-cn"}},
		{"siliconflow-cn", "https://api.siliconflow.com/v1", []string{"siliconflow", "siliconflow-cn"}},
		{"deepseek", "https://relay.example/v1", []string{"deepseek"}},
		{"directory-id", "", []string{"directory-id"}},
		{"", "https://api.deepseek.com", nil},
	} {
		if got := CatalogIDs(tc.id, tc.base); !slices.Equal(got, tc.want) {
			t.Errorf("CatalogIDs(%q, %q) = %v, want %v", tc.id, tc.base, got, tc.want)
		}
	}
	// Billing identifies the endpoint; the console starts from the supplier. Both must name the same entry.
	for _, d := range definitions {
		for _, deployment := range d.Deployments {
			base := strings.NewReplacer("{workspace}", "ws-demo", "{region}", "us-east-1", "{location}", "us-central1", "{project}", "demo-project").Replace(deployment.BaseURL)
			if supplier, entry := IdentifyEndpoint(base); supplier != d.ID || entry != CatalogIDs(d.ID, base)[0] {
				t.Errorf("%s: billing reads (%s, %s), the console reads %v", base, supplier, entry, CatalogIDs(d.ID, base))
			}
		}
	}
}

// A supplier's rules belong in its own file. Names that are also API formats
// are left out: code may branch on a format.
func TestOtherPackagesDoNotBranchOnASupplier(t *testing.T) {
	var ids []string
	var quotedIDs [][]byte
	for _, d := range definitions {
		if !slices.Contains([]string{"anthropic", "gemini", "openai"}, d.ID) {
			ids = append(ids, regexp.QuoteMeta(d.ID))
			quotedIDs = append(quotedIDs, []byte(`"`+d.ID+`"`))
		}
	}
	branch := regexp.MustCompile(`(?:[!=]=\s*|case [^:\n]*)"(?:` + strings.Join(ids, "|") + `)"`)
	findBranch := func(source []byte) []byte {
		for _, id := range quotedIDs {
			if bytes.Contains(source, id) {
				// Search the whole file: the comparison may span lines.
				return branch.Find(source)
			}
		}
		return nil
	}
	if findBranch([]byte(`if pid == "qwen" {`)) == nil || findBranch([]byte(`case "gemini", "qwen":`)) == nil {
		t.Fatal("the pattern does not find a supplier branch")
	}
	for _, dir := range []string{"access", "gateway", "meter", "model", "pricing", "quota"} {
		files, err := filepath.Glob(filepath.Join("..", dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no source in %s: %v", dir, err)
		}
		for _, file := range files {
			source, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			if found := findBranch(source); found != nil {
				t.Errorf("%s branches on a supplier (%s); declare the rule in the supplier's file", file, found)
			}
		}
	}
}
