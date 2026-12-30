package catalog

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Run the CLI with an existing snapshot. Rejected feeds must leave it intact.
func runSnapshotFields(t *testing.T, first, second, problem string) []byte {
	t.Helper()
	dir := t.TempDir()
	write := func(name, data string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	output := write("out.json", "previous")
	args := []string{"../../scripts/gen_catalog_snapshot.py", "--input", write("first.json", first), "--output", output, "--captured-at", "2026-12-24"}
	if second != "" {
		args = append(args, "--prices-input", write("second.json", second))
	}
	log, err := exec.Command("python3", args...).CombinedOutput()
	data, readErr := os.ReadFile(output)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if problem == "" {
		if err != nil {
			t.Fatalf("valid feed failed: %v\n%s", err, log)
		}
	} else if err == nil || !strings.Contains(string(log), problem) || string(data) != "previous" {
		t.Fatalf("want failure mentioning %q with old file intact, got err=%v, file=%s, log=%s", problem, err, data, log)
	}
	return data
}

func TestSnapshotFieldsConsumerTypes(t *testing.T) {
	for _, field := range []string{"name", "api", "npm"} {
		t.Run(field, func(t *testing.T) {
			runSnapshotFields(t, `{"p":{"`+field+`":1,"models":{"m":{}}}}`, "", "provider p has invalid "+field)
		})
	}
	for field, model := range map[string]string{
		"cost.input":                         `"cost":{"input":"invalid"}`,
		"cost.output":                        `"cost":{"output":false}`,
		"cost.cache_read":                    `"cost":{"cache_read":[]}`,
		"cost.cache_write":                   `"cost":{"cache_write":{}}`,
		"limit.context":                      `"limit":{"context":"invalid"}`,
		"limit.output":                       `"limit":{"output":1.5}`,
		"modalities.input":                   `"modalities":{"input":[1]}`,
		"modalities.output":                  `"modalities":{"output":"text"}`,
		"cost.tiers.input":                   `"cost":{"tiers":[{"tier":{"type":"context","size":20},"input":true}]}`,
		"cost.context_over_200k.cache_write": `"cost":{"context_over_200k":{"cache_write":"bad"}}`,
		"cost.tiers.size":                    `"cost":{"tiers":[{"tier":{"type":"context","size":9223372036854775808},"input":2}]}`,
		"reasoning_options.max":              `"reasoning_options":[{"type":"budget_tokens","max":9223372036854775808}]`,
	} {
		t.Run(field, func(t *testing.T) {
			runSnapshotFields(t, `{"p":{"models":{"m":{`+model+`}}}}`, "", "model p/m has invalid "+field)
		})
	}
}

func TestSnapshotFieldsFinite(t *testing.T) {
	const valid = `{"p":{"models":{"m":{}}}}`
	for _, value := range []string{"NaN", "Infinity", "-Infinity", "1e999", "1" + strings.Repeat("0", 310)} {
		t.Run("primary "+value[:min(len(value), 10)], func(t *testing.T) {
			runSnapshotFields(t, `{"p":{"models":{"m":{"cost":{"input":`+value+`}}}}}`, "", "non-finite")
		})
		t.Run("secondary "+value[:min(len(value), 10)], func(t *testing.T) {
			// Even an unused provider must not hide a malformed price.
			runSnapshotFields(t, valid, `{"unused":{"models":{"m":{"cost":{"text":{"output":{"price":`+value+`}}}}}}}`, "non-finite")
		})
	}
	t.Run("computed overflow", func(t *testing.T) {
		cost := priceJSON("1e308", "2", `{"when":{"context":{"gt":2}},"factor":10}`)
		runSnapshotFields(t, valid, `{"p":{"models":{"m":{"cost":`+cost+`}}}}`, "Out of range float")
	})
	t.Run("overflowing integer product", func(t *testing.T) {
		cost := priceJSON("1"+strings.Repeat("0", 308), "2", `{"when":{"context":{"gt":2}},"factor":10}`)
		runSnapshotFields(t, valid, `{"p":{"models":{"m":{"cost":`+cost+`}}}}`, "invalid price after multiplication")
	})
	t.Run("oversized context", func(t *testing.T) {
		cost := priceJSON("1", "2", `{"when":{"context":{"gt":9223372036854775808}},"factor":2}`)
		runSnapshotFields(t, valid, `{"p":{"models":{"m":{"cost":`+cost+`}}}}`, "invalid context threshold")
	})
	t.Run("boolean multiplier", func(t *testing.T) {
		cost := priceJSON("1", "2", `{"when":{"context":{"gt":2}},"factor":true}`)
		runSnapshotFields(t, valid, `{"p":{"models":{"m":{"cost":`+cost+`}}}}`, "invalid price multiplier")
	})
	t.Run("boolean second price", func(t *testing.T) {
		runSnapshotFields(t, valid, `{"p":{"models":{"m":{"cost":`+priceJSON("true", "2", "")+`}}}}`, "invalid price")
	})
}

func TestSnapshotFieldsRoundTrip(t *testing.T) {
	first := `{"p":{"name":"P","api":"https://p.example/v1","npm":"@p/sdk","models":{"m":{
		"limit":{"context":128000,"output":2048},"modalities":{"input":["text","image"],"output":["text"]},
		"cost":{"input":0.25,"output":2,"cache_read":0,"cache_write":null,
			"tiers":[{"tier":{"type":"context","size":4096},"input":0.5,"cache_write":0}]}
	}}}}`
	data := runSnapshotFields(t, first, "", "")
	if err := New().loadSnapshotBytes(data); err != nil {
		t.Fatal(err)
	}
	var snap embeddedSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		t.Fatal(err)
	}
	p := snap.Providers["p"]
	m := p.Models["m"]
	c := m.Cost
	if p.Name != "P" || p.API != "https://p.example/v1" || p.NPM != "@p/sdk" ||
		m.Limit.Context != 128000 || m.Limit.Output != 2048 ||
		!reflect.DeepEqual(m.Modalities, &snapshotModalities{Input: []string{"text", "image"}, Output: []string{"text"}}) ||
		c.Input == nil || *c.Input != 0.25 || c.Output == nil || *c.Output != 2 ||
		c.CacheRead == nil || *c.CacheRead != 0 || c.CacheWrite != nil || len(c.Tiers) != 1 ||
		c.Tiers[0].AboveTokens != 4096 || c.Tiers[0].Input == nil || *c.Tiers[0].Input != 0.5 ||
		c.Tiers[0].CacheWrite == nil || *c.Tiers[0].CacheWrite != 0 || c.Tiers[0].CacheRead != nil {
		t.Fatalf("unexpected snapshot: %s", data)
	}
}
