package catalog

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// writeSnapshot writes a small snapshot with these providers, as JSON.
func writeSnapshot(t *testing.T, day, providers string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "snapshot.json")
	raw := fmt.Sprintf(`{"schema_version":1,"captured_at":%q,"input_sha256":"of %s","prices_sha256":"of %s","providers":%s}`, day, day, day, providers)
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// oneModel is a provider list with one model that has these fields.
func oneModel(fields string) string { return `{"lab":{"n":"Lab","m":{"model-1":{` + fields + `}}}}` }

// diffSnapshots runs the script and returns its answer, the summary for the
// issue and the full one.
func diffSnapshots(t *testing.T, before, after string) (changed bool, summary, full string) {
	t.Helper()
	dir := t.TempDir()
	short, long := filepath.Join(dir, "short.md"), filepath.Join(dir, "long.md")
	out, err := exec.Command("python3", "../../scripts/catalog_snapshot_diff.py", before, after, "--summary", short, "--full", long, "--full-at", "SEE THE RUN").CombinedOutput()
	if err != nil {
		t.Fatalf("catalog_snapshot_diff.py: %v\n%s", err, out)
	}
	read := func(path string) string {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	switch string(out) {
	case "changed=true\n":
		changed = true
	case "changed=false\n":
	default:
		t.Fatalf("answer %q", out)
	}
	return changed, read(short), read(long)
}

// outsideCode returns the lines that GitHub reads as Markdown, and fails when a
// code block stays open.
func outsideCode(t *testing.T, markdown string) string {
	t.Helper()
	fence, out := "", []string{}
	for _, line := range strings.Split(markdown, "\n") {
		ticks := line[:len(line)-len(strings.TrimLeft(line, "`"))]
		switch {
		case fence == "" && len(ticks) >= 3:
			fence = ticks
		case fence == "":
			out = append(out, line)
		// Up to three spaces may stand before the fence that closes a block.
		case len(line)-len(strings.TrimLeft(line, " ")) <= 3 && strings.HasPrefix(strings.TrimLeft(line, " "), fence) && strings.Trim(line, "` ") == "":
			fence = ""
		}
	}
	if fence != "" {
		t.Fatal("a code block stays open")
	}
	return strings.Join(out, "\n")
}

func TestSnapshotDiffIgnoresTheDateAndTheDigests(t *testing.T) {
	model := oneModel(`"n":"One","p":{"i":1,"o":2}`)
	if changed, summary, _ := diffSnapshots(t, writeSnapshot(t, "2026-12-22", model), writeSnapshot(t, "2026-12-29", model)); changed {
		t.Fatalf("the same data on another day is a change:\n%s", summary)
	}
}

// The generator writes other data once an announced date has passed, with the
// same models.dev. A running server applied that price on its date already.
func TestSnapshotDiffIgnoresAnAnnouncedPriceOnItsDate(t *testing.T) {
	dir := t.TempDir()
	first, second := filepath.Join(dir, "first.json"), filepath.Join(dir, "second.json")
	// Until the date the price differs from the first output, so the model has the mark "k" only then.
	cost := priceJSON("2", "4", `{"when":{"date":{"lt":"2027-01-01"}},"factor":0.5}`)
	for path, raw := range map[string]string{
		first:  `{"lab":{"models":{"model-1":{"name":"One","cost":{"input":2,"output":4}}}}}`,
		second: `{"lab":{"models":{"model-1":{"type":"chat","name":"One","cost":` + cost + `}}}}`,
	} {
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	at := func(day string) string {
		path := filepath.Join(dir, day+".json")
		if out, err := exec.Command("python3", "../../scripts/gen_catalog_snapshot.py", "--input", first, "--prices-input", second, "--captured-at", day, "--output", path).CombinedOutput(); err != nil {
			t.Fatalf("generator: %v\n%s", err, out)
		}
		return path
	}
	before, after := at("2026-12-29"), at("2027-01-05")
	changed, summary, _ := diffSnapshots(t, before, after)
	if changed || strings.Contains(summary, "### Changed prices") {
		t.Errorf("the date of an announced price is a change:\n%s", summary)
	}
	if !strings.Contains(summary, "### Announced prices that are now in effect: 1 model\n") || !strings.Contains(summary, "input: 1 → 2 (+100.0%)") {
		t.Errorf("the summary does not name the price that is in effect:\n%s", summary)
	}

	// Another price than the announced one is a change, from the price in use.
	other := writeSnapshot(t, "2027-01-05", oneModel(`"n":"One","p":{"i":3,"o":4}`))
	announced := writeSnapshot(t, "2026-12-29", oneModel(`"n":"One","p":{"i":1,"o":2},"k":true,"nx":[{"d":"2027-01-01","p":{"i":2,"o":4}}]`))
	if changed, summary, _ := diffSnapshots(t, announced, other); !changed || !strings.Contains(summary, "input: 2 → 3 (+50.0%)") {
		t.Errorf("changed %t:\n%s", changed, summary)
	}
}

func TestSnapshotDiffListsEveryPartOfAPrice(t *testing.T) {
	const base = `"p":{"i":1,"o":2,"r":0.1,"w":1.25,"e":0.05,"t":[{"a":200000,"i":2,"o":4}]},` +
		`"op":{"input_bps":5000,"output_bps":5000,"label":"x","label_zh":"y","peak":[{"days":["mon","tue"],"start_minute_utc":60,"end_minute_utc":240}]},` +
		`"nx":[{"d":"2027-06-01","p":{"i":3,"o":6}}]`
	for name, tc := range map[string]struct{ old, new, want string }{
		"input":               {`"i":1,"o":2,"r"`, `"i":1.5,"o":2,"r"`, "input: 1 → 1.5 (+50.0%)"},
		"output":              {`"o":2,"r"`, `"o":1,"r"`, "output: 2 → 1 (-50.0%)"},
		"small rate":          {`"r":0.1`, `"r":0.0000001`, "cache read: 0.1 → 0.0000001"},
		"no longer stated":    {`"r":0.1,`, ``, "cache read: 0.1 → none"},
		"zero":                {`"r":0.1`, `"r":0`, "cache read: 0.1 → 0 (-100.0%)"},
		"cache write":         {`"w":1.25`, `"w":2`, "cache write: 1.25 → 2"},
		"explicit cache read": {`"e":0.05`, `"e":0.06`, "explicit cache read: 0.05 → 0.06"},
		"tier":                {`"i":2,"o":4`, `"i":2,"o":5`, "above 200000 tokens, output: 4 → 5"},
		"start of a tier":     {`"a":200000`, `"a":128000`, "above 128000 tokens, input: none → 2"},
		"discount":            {`"output_bps":5000`, `"output_bps":2500`, "off-peak output: 50% of the peak price → 25% of the peak price"},
		"hours":               {`"end_minute_utc":240`, `"end_minute_utc":300`, "peak hours (UTC): mon tue 01:00-04:00 → mon tue 01:00-05:00"},
		"holidays":            {`"label":"x"`, `"label":"x","holidays":"CN"`, `off-peak holidays: none → "CN"`},
		"announced price":     {`"i":3,"o":6`, `"i":3,"o":7`, "from 2027-06-01, output: 6 → 7"},
		"announced date":      {`2027-06-01`, `2027-07-01`, "from 2027-07-01, input: none → 3"},
		"after a sync":        {`"nx"`, `"k":true,"nx"`, "bundled price stays after a sync: none → yes"},
		"a field to come":     {`"e":0.05`, `"e":0.05,"z":7`, "z: none → 7"},
	} {
		if strings.Count(base, tc.old) != 1 {
			t.Fatalf("%s: %q must be in the base once", name, tc.old)
		}
		changed, summary, _ := diffSnapshots(t, writeSnapshot(t, "2026-12-22", oneModel(base)), writeSnapshot(t, "2026-12-29", oneModel(strings.Replace(base, tc.old, tc.new, 1))))
		if !changed || !strings.Contains(summary, "### Changed prices: 1 model\n") || !strings.Contains(summary, "\n    "+tc.want) {
			t.Errorf("%s: changed %t, want %q in:\n%s", name, changed, tc.want, summary)
		}
	}
}

func TestSnapshotDiffNamesProvidersAndModels(t *testing.T) {
	before := writeSnapshot(t, "2026-12-22", `{"lab":{"a":"https://old.example/v1","m":{"stays":{},"goes":{}}},"gone":{"m":{"x":{}}}}`)
	after := writeSnapshot(t, "2026-12-29", `{"lab":{"a":"https://new.example/v1","m":{"stays":{},"comes":{"p":{"i":1,"o":2}},"comes too":{}}},"here":{"m":{"y":{},"z":{}}}}`)
	changed, summary, _ := diffSnapshots(t, before, after)
	if !changed {
		t.Error("not a change")
	}
	for _, want := range []string{
		"### New providers: 1 provider\n\n```text\nhere\n  2 models\n```",
		"### Removed providers: 1 provider\n\n```text\ngone\n  1 model\n```",
		"### New models: 4 models\n\n```text\nhere\n  y: no price\n  z: no price\nlab\n  comes: input 1, output 2\n  comes too: no price\n```",
		"### Removed models: 2 models\n\n```text\ngone\n  x\nlab\n  goes\n```",
		"lab\n  https://old.example/v1 → https://new.example/v1\n",
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("no %q in:\n%s", want, summary)
		}
	}
}

// A field that the summary does not show is still a change, and is counted.
func TestSnapshotDiffCountsWhatItDoesNotShow(t *testing.T) {
	const base = `"n":"One","l":{"c":1000},"st":"beta","op":{"input_bps":5000,"output_bps":5000,"label":"x","peak":[]}`
	for old, tc := range map[string]struct{ new, want string }{
		`"c":1000`:    {`"c":2000`, "context or output limit 1"},
		`"st":"beta"`: {`"st":"deprecated"`, "status 1"},
		`"n":"One"`:   {`"n":"Two"`, "name 1"},
		`"label":"x"`: {`"label":"y"`, "wording of the peak hours 1"},
		`"st"`:        {`"later":1,"st"`, "another field 1"},
	} {
		changed, summary, _ := diffSnapshots(t, writeSnapshot(t, "2026-12-22", oneModel(base)), writeSnapshot(t, "2026-12-29", oneModel(strings.Replace(base, old, tc.new, 1))))
		if !changed || !strings.Contains(summary, "it only counts the models that changed: "+tc.want+".") {
			t.Errorf("%s: changed %t, want %q in:\n%s", old, changed, tc.want, summary)
		}
	}
	changed, summary, _ := diffSnapshots(t, writeSnapshot(t, "2026-12-22", `{"lab":{"n":"Lab","m":{"x":{}}}}`), writeSnapshot(t, "2026-12-29", `{"lab":{"n":"Labs","m":{"x":{}}}}`))
	if !changed || !strings.Contains(summary, "name or package of a provider 1") {
		t.Errorf("name of a provider: changed %t in:\n%s", changed, summary)
	}
}

// Anybody can propose a name to models.dev. None of them may be read as Markdown.
func TestSnapshotDiffKeepsNamesInsideCode(t *testing.T) {
	hostile := []string{
		"EVIL @someone", "EVIL ```", "EVIL\n```\n@someone", "EVIL\r\n~~~\r\n# x", "EVIL `````` x", "EVIL <img src=x>", "EVIL | a | b |",
		"EVIL [x](https://evil.example)", "EVIL\u2028```\u2028x", "EVIL\u202egnp", "EVIL\x1b[31m", "EVIL\n::error::x", "```", "EVIL " + strings.Repeat("long", 20_000),
	}
	providers := func(price int) string {
		all := map[string]any{}
		for i, name := range hostile {
			models := map[string]any{name: map[string]any{"p": map[string]any{"i": price, "o": 1, name: price}, "nx": []any{map[string]any{"d": "9 " + name, "p": map[string]any{"i": price}}}}}
			models[fmt.Sprint(name, price)] = map[string]any{}
			all[name] = map[string]any{"a": fmt.Sprint(name, price), "m": models}
			all[fmt.Sprint(name, i, price)] = map[string]any{"m": models}
		}
		raw, err := json.Marshal(all)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	_, summary, full := diffSnapshots(t, writeSnapshot(t, "2026-12-22", providers(1)), writeSnapshot(t, "2026-12-29", providers(2)))
	for name, text := range map[string]string{"summary": summary, "full": full} {
		for _, title := range []string{"Changed prices", "Changed provider addresses", "New providers", "Removed providers", "New models", "Removed models"} {
			if !strings.Contains(text, "### "+title) {
				t.Fatalf("%s: the test has nothing under %q", name, title)
			}
		}
		if out := outsideCode(t, text); strings.Contains(out, "EVIL") || strings.ContainsAny(out, "@<|~[") || strings.Contains(out, "```") {
			t.Errorf("%s: a name is outside the code blocks:\n%s", name, out)
		}
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "::") || len(line) > 2_000 {
				t.Errorf("%s: a name made its own line or an endless one: %.80q", name, line)
			}
		}
		if strings.ContainsAny(text, "\r\x1b\u2028\u202e") {
			t.Errorf("%s has a control character", name)
		}
	}
	if !strings.Contains(full, `EVIL\u000a`+"```"+`\u000a@someone`) {
		t.Error("a name with a line break is not recognizable")
	}
}

// manyModels is a provider list with this many models with each prefix, all at one price.
func manyModels(price int, count map[string]int) string {
	all := map[string]any{}
	for prefix, n := range count {
		for i := range n {
			all[fmt.Sprintf("%s-%05d", prefix, i)] = map[string]any{"p": map[string]any{"i": price, "o": 1}}
		}
	}
	raw, _ := json.Marshal(map[string]any{"lab": map[string]any{"m": all}})
	return string(raw)
}

func TestSnapshotDiffFoldsModelsAndNotPrices(t *testing.T) {
	_, summary, full := diffSnapshots(t, writeSnapshot(t, "2026-12-22", manyModels(1, map[string]int{"model": 400})), writeSnapshot(t, "2026-12-29", manyModels(2, map[string]int{"model": 400, "new": 300})))
	for i := range 400 {
		if want := fmt.Sprintf("  model-%05d\n    input: 1 → 2 (+100.0%%)\n", i); !strings.Contains(summary, want) {
			t.Fatalf("the summary leaves out the price of model %d", i)
		}
	}
	if !strings.Contains(summary, "### New models: 300 models\n") || !strings.Contains(summary, "**Not shown here: 150 of 300 models.** SEE THE RUN") {
		t.Errorf("the summary does not say how many new models it leaves out:\n%s", outsideCode(t, summary))
	}
	if got := strings.Count(full, "\n  new-"); got != 300 || strings.Contains(full, "Not shown here") {
		t.Errorf("the full summary has %d of 300 new models", got)
	}
}

func TestSnapshotDiffSaysWhatDoesNotFit(t *testing.T) {
	_, summary, full := diffSnapshots(t, writeSnapshot(t, "2026-12-22", manyModels(1, map[string]int{"model": 5_000})), writeSnapshot(t, "2026-12-29", manyModels(2, map[string]int{"model": 5_000})))
	if len(summary) > 60_000 || len(summary) < 55_000 {
		t.Errorf("the summary has %d bytes", len(summary))
	}
	shown := strings.Count(summary, "input: 1 → 2")
	if want := fmt.Sprintf("**Not shown here: %d of 5000 models.** SEE THE RUN", 5_000-shown); !strings.Contains(outsideCode(t, summary), want) {
		t.Errorf("no %q", want)
	}
	if got := strings.Count(full, "input: 1 → 2"); got != 5_000 {
		t.Errorf("the full summary has %d of 5000 prices", got)
	}
}

func TestSnapshotDiffRefusesWhatItCannotRead(t *testing.T) {
	good := writeSnapshot(t, "2026-12-22", oneModel(`"n":"One"`))
	for name, raw := range map[string]string{
		"no JSON":        `<html>`,
		"other schema":   `{"schema_version":2,"captured_at":"2026-12-29","providers":{"lab":{"m":{}}}}`,
		"no providers":   `{"schema_version":1,"captured_at":"2026-12-29","providers":{}}`,
		"no models":      `{"schema_version":1,"captured_at":"2026-12-29","providers":{"lab":{}}}`,
		"no date":        `{"schema_version":1,"captured_at":"@someone","providers":{"lab":{"m":{}}}}`,
		"a broken price": `{"schema_version":1,"captured_at":"2026-12-29","providers":{"lab":{"m":{"model-1":{"p":[1]}}}}}`,
	} {
		dir := t.TempDir()
		bad, out := filepath.Join(dir, "bad.json"), filepath.Join(dir, "summary.md")
		if err := os.WriteFile(bad, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		log, err := exec.Command("python3", "../../scripts/catalog_snapshot_diff.py", good, bad, "--summary", out).CombinedOutput()
		if err == nil || strings.Contains(string(log), "changed=") {
			t.Errorf("%s: accepted with %q", name, log)
		}
		if _, err := os.Stat(out); err == nil {
			t.Errorf("%s: left a summary", name)
		}
	}
}
