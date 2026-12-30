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
	raw := fmt.Sprintf(`{"schema_version":1,"captured_at":%q,"input_sha256":"of %s","prices_sha256":"of %s","generator_sha256":"of %s","providers":%s}`, day, day, day, day, providers)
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
	out, err := exec.Command("python3", "../../scripts/catalog_snapshot_diff.py", before, after, "--summary", short, "--full", long).CombinedOutput()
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

// outsideCode returns the lines that GitHub reads as Markdown. It fails when there
// is more than one code block, or when the block stays open.
func outsideCode(t *testing.T, markdown string) string {
	t.Helper()
	fence, blocks, out := "", 0, []string{}
	for _, line := range strings.Split(markdown, "\n") {
		text := strings.TrimLeft(line, " ")
		ticks := text[:len(text)-len(strings.TrimLeft(text, "`"))]
		indented := len(line)-len(text) > 3 // no fence in Markdown
		switch {
		case fence == "" && len(ticks) >= 3 && !indented:
			fence = ticks
			blocks++
		case fence == "":
			out = append(out, line)
		case len(ticks) >= len(fence) && !indented && strings.Trim(text, "` ") == "":
			fence = ""
		}
	}
	if fence != "" || blocks > 1 {
		t.Errorf("%d code blocks, the last one open: %t", blocks, fence != "")
	}
	return strings.Join(out, "\n")
}

func TestSnapshotDiffIgnoresTheDateAndTheDigests(t *testing.T) {
	model := oneModel(`"n":"One","p":{"i":1,"o":2}`)
	if changed, summary, _ := diffSnapshots(t, writeSnapshot(t, "2026-12-22", model), writeSnapshot(t, "2026-12-29", model)); changed {
		t.Fatalf("the same data on another day is a change:\n%s", summary)
	}
	other := oneModel(`"p" : {"o":2, "i":1}, "n":"One"`)
	if changed, summary, _ := diffSnapshots(t, writeSnapshot(t, "2026-12-22", model), writeSnapshot(t, "2026-12-29", other)); changed {
		t.Fatalf("another order of the keys is a change:\n%s", summary)
	}
}

// Any other difference is a change, in every place of a snapshot, and the full
// report shows its two values.
func TestSnapshotDiffTakesAnyOtherDifference(t *testing.T) {
	const base = `{"schema_version":1,"source_url":"https://one.example","captured_at":"2026-12-22","providers":{"lab":{"n":"Lab","a":"https://api.example","m":{"model-1":{` +
		`"n":"One","l":{"c":1000},"st":"beta","k":true,"op":{"input_bps":5000,"output_bps":5000,"label":"x","label_zh":"y","peak":[]}}}}}}`
	for old, tc := range map[string]struct{ new, want string }{
		"https://one.example": {"https://two.example", `source_url: "https://one.example" → "https://two.example"`},
		"https://api.example": {"https://api2.example", `address: "https://api.example" → "https://api2.example"`},
		`"n":"Lab"`:           {`"n":"Labs"`, `name: "Lab" → "Labs"`},
		`"n":"One"`:           {`"n":"Two"`, `name: "One" → "Two"`},
		`"c":1000`:            {`"c":2000`, `context and output limit: {"c": 1000} → {"c": 2000}`},
		`"st":"beta"`:         {`"st":"deprecated"`, `status: "beta" → "deprecated"`},
		`"st":"beta",`:        {``, `status: "beta" → none`},
		`"k":true`:            {`"later":null,"k":true`, `later: none → null`},
		`"label":"x"`:         {`"label":"z"`, `off-peak label: "x" → "z"`},
		`"label_zh":"y"`:      {`"label_zh":"z"`, `off-peak label_zh: "y" → "z"`},
		`,"k":true`:           {``, `bundled price stays after a sync: true → none`},
		`"peak":[]`:           {`"peak":[],"t":[]`, `off-peak field "t": none → []`},
	} {
		if strings.Count(base, old) != 1 {
			t.Fatalf("%q must be in the base once", old)
		}
		dir := t.TempDir()
		before, after := filepath.Join(dir, "before.json"), filepath.Join(dir, "after.json")
		for path, raw := range map[string]string{before: base, after: strings.Replace(base, old, tc.new, 1)} {
			if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if changed, _, full := diffSnapshots(t, before, after); !changed || !strings.Contains(full, "    "+tc.want+"\n") {
			t.Errorf("%s: changed %t, want %q in:\n%s", old, changed, tc.want, full)
		}
	}
}

// Python takes true, 1 and 1.0 for the same value. A snapshot does not, and the
// report shows both values as they are, also beside another change of the price.
func TestSnapshotDiffTellsTypesApart(t *testing.T) {
	const base = `"n":"One","t":true,"z":1,"l":{"c":1000},"p":{"i":1,"o":2,"r":7,"t":[{"a":200000,"i":3,"o":4}]},` +
		`"op":{"input_bps":5000,"output_bps":2500,"peak":[{"days":["mon"],"start_minute_utc":60,"end_minute_utc":240}]},` +
		`"nx":[{"d":"2027-06-01","p":{"i":5,"o":6}}],"k":true`
	for name, tc := range map[string]struct{ old, new, want string }{
		"true and 1":               {`"t":true`, `"t":1`, "tool calls: true → 1"},
		"1 and 1.0":                {`"z":1`, `"z":1.0`, "z: 1 → 1.0"},
		"null and a missing key":   {`"z":1`, `"z":1,"y":null`, "y: none → null"},
		"inside an object":         {`"c":1000`, `"c":1000.0`, `context and output limit: {"c": 1000} → {"c": 1000.0}`},
		"price, 1 and 1.0":         {`"o":2,`, `"o":2.0,`, "output: 2 → 2.0"},
		"price, 1 and true":        {`"o":2,`, `"o":true,`, "output: 2 → true"},
		"price, null and no key":   {`"r":7`, `"r":7,"w":null`, "cache write: none → null"},
		"tier":                     {`"i":3`, `"i":3.0`, "above 200000 tokens, input: 3 → 3.0"},
		"start of a tier":          {`"a":200000`, `"a":200000.0`, "price tiers above (tokens): [200000] → [200000.0]"},
		"no tiers, [] and no key":  {`"r":7,"t":[{"a":200000,"i":3,"o":4}]`, `"r":7,"t":[]`, "price tiers above (tokens): [200000] → []"},
		"off-peak":                 {`"input_bps":5000`, `"input_bps":5000.0`, "off-peak input: 5000 → 5000.0"},
		"peak hours":               {`"end_minute_utc":240`, `"end_minute_utc":240.0`, `"end_minute_utc": 240.0`},
		"hours and another field":  {`"end_minute_utc":240`, `"end_minute_utc":300,"zone":"CN"`, `"zone": "CN"`},
		"announced price":          {`"i":5`, `"i":5.0`, "from 2027-06-01, input: 5 → 5.0"},
		"mark for a sync":          {`"k":true`, `"k":1`, "bundled price stays after a sync: true → 1"},
		"announced prices, a null": {`"nx":[{"d":"2027-06-01","p":{"i":5,"o":6}}]`, `"nx":null`, `→ null`},
	} {
		if strings.Count(base, tc.old) != 1 {
			t.Fatalf("%s: %q must be in the base once", name, tc.old)
		}
		other := strings.Replace(base, tc.old, tc.new, 1)
		before := writeSnapshot(t, "2026-12-22", oneModel(base))
		for _, after := range []string{other, strings.Replace(other, `"p":{"i":1,`, `"p":{"i":9,`, 1)} {
			changed, _, full := diffSnapshots(t, before, writeSnapshot(t, "2026-12-29", oneModel(after)))
			if !changed || !strings.Contains(full, tc.want) {
				t.Errorf("%s: changed %t, want %q in:\n%s", name, changed, tc.want, full)
			}
		}
	}
	// The key of a provider that is empty is a key, too.
	before, after := writeSnapshot(t, "2026-12-22", `{"lab":{"":1,"m":{"x":{}}}}`), writeSnapshot(t, "2026-12-29", `{"lab":{"":1.0,"m":{"x":{}}}}`)
	if changed, _, full := diffSnapshots(t, before, after); !changed || !strings.Contains(full, "    : 1 → 1.0 (+0.0%)\n") {
		t.Errorf("changed %t:\n%s", changed, full)
	}
}

// A float has about 16 digits and one way to write a value. The report has the
// numbers as they stand in the two files.
func TestSnapshotDiffComparesNumbersAsWritten(t *testing.T) {
	for old, now := range map[string]string{
		"0.10000000000000000001": "0.10000000000000000002",
		"1e2":                    "100",
		"1.50":                   "1.5",
		"1":                      "1.0",
		"9007199254740993":       "9007199254740992.0",
	} {
		for label, fields := range map[string]string{"input": `"p":{"i":%s,"o":2}`, "z": `"z":%s`, "context and output limit": `"l":{"c":%s}`} {
			snapshot := func(day, value string) string { return writeSnapshot(t, day, oneModel(fmt.Sprintf(fields, value))) }
			want := fmt.Sprintf("    %s: %s → %s", label, old, now)
			if label[0] == 'c' {
				want = fmt.Sprintf(`    %s: {"c": %s} → {"c": %s}`, label, old, now)
			}
			if changed, summary, full := diffSnapshots(t, snapshot("2026-12-22", old), snapshot("2026-12-29", now)); !changed || !strings.Contains(full, want) || label == "input" && !strings.Contains(summary, want) {
				t.Errorf("changed %t, want %q in:\n%s", changed, want, full)
			}
			if changed, _, full := diffSnapshots(t, snapshot("2026-12-22", old), snapshot("2026-12-29", old)); changed {
				t.Errorf("%s is not the same as itself:\n%s", old, full)
			}
		}
	}
}

// Any two of these are different, wherever they stand, and the line of the report
// shows both as they are written.
func TestSnapshotDiffShowsBothSidesOfEveryPair(t *testing.T) {
	const missing = "none"
	values := []string{"0", "-0", "0.0", "1", "1.0", "1e2", "100", "1.50", "1.5", "0.10000000000000000001", "0.10000000000000000002", "true", "null", missing, `""`, "[]"}
	field := func(format, value string) string {
		if value == missing {
			return ""
		}
		return fmt.Sprintf(format, value)
	}
	// The hours are shown as one value, so there the whole of it must be in the line.
	hours := func(value string) string {
		return `[{"days": ["mon"], "end_minute_utc": 90` + field(`, "start_minute_utc": %s`, value) + `}]`
	}
	for label, place := range map[string]struct{ model, shown func(string) string }{
		"input":            {func(v string) string { return `"p":{` + field(`"i":%s,`, v) + `"o":2}` }, func(v string) string { return v }},
		"z":                {func(v string) string { return field(`"z":%s,`, v) + `"n":"One"` }, func(v string) string { return v }},
		"peak hours (UTC)": {func(v string) string { return `"op":{"peak":` + hours(v) + `}` }, hours},
	} {
		for i, old := range values {
			for _, now := range values[i+1:] {
				t.Run(label+" "+old+" "+now, func(t *testing.T) {
					t.Parallel()
					changed, _, full := diffSnapshots(t, writeSnapshot(t, "2026-12-22", oneModel(place.model(old))), writeSnapshot(t, "2026-12-29", oneModel(place.model(now))))
					_, line, _ := strings.Cut(full, "\n    "+label+": ")
					line, _, _ = strings.Cut(line, "\n")
					reading, written, both := strings.Cut(line, ", in JSON: ")
					if !both {
						reading, written = "", line
					}
					want := place.shown(old) + " → " + place.shown(now)
					if rest, ok := strings.CutPrefix(written, want); !changed || !ok || rest != "" && !strings.HasPrefix(rest, " (") {
						t.Errorf("changed %t, want %q in %q", changed, want, line)
					}
					if before, after, _ := strings.Cut(reading, " → "); both && before == after {
						t.Errorf("both readings are the same: %q", line)
					}
				})
			}
		}
	}
}

// A part of the hours changes in a way that a clock does not show.
func TestSnapshotDiffHidesNoPartOfTheHours(t *testing.T) {
	hours := func(start, end string) string {
		return oneModel(`"op":{"peak":[{"days":["mon"],"start_minute_utc":` + start + `,"end_minute_utc":` + end + `}]}`)
	}
	_, _, full := diffSnapshots(t, writeSnapshot(t, "2026-12-22", hours("0", "60")), writeSnapshot(t, "2026-12-29", hours("-0", "61")))
	if want := `peak hours (UTC): mon 00:00-01:00 → mon 00:00-01:01, in JSON: [{"days": ["mon"], "end_minute_utc": 60, "start_minute_utc": 0}] → [{"days": ["mon"], "end_minute_utc": 61, "start_minute_utc": -0}]` + "\n"; !strings.Contains(full, want) {
		t.Errorf("no %q in:\n%s", want, full)
	}
}

// U+E0001, and U+E000 with a 1 behind it: neither can be printed as it is.
func TestSnapshotDiffWritesTwoCharactersApart(t *testing.T) {
	_, _, full := diffSnapshots(t, writeSnapshot(t, "2026-12-22", oneModel(`"n":"\udb40\udc01"`)), writeSnapshot(t, "2026-12-29", oneModel(`"n":"\ue0001"`)))
	if want := `name: "\udb40\udc01" → "\ue0001"`; !strings.Contains(full, want) {
		t.Errorf("no %q in:\n%s", want, full)
	}
}

// The percentage comes from the exact values and is rounded once, a half away from zero.
func TestSnapshotDiffRoundsAPercentageOnce(t *testing.T) {
	for _, tc := range []struct{ old, now, want string }{
		{"1", "1.0005", " (+0.1%)"},
		{"1", "1.000500000000000000000000000001", " (+0.1%)"},
		{"1", "1.00049", " (+0.0%)"},
		{"1", "1.000499999999999999999999999999", " (+0.0%)"},
		{"1", "0.9995", " (-0.1%)"},
		{"3", "1", " (-66.7%)"},
		{"1e2", "150", " (+50.0%)"},
		{"0", "1", ""},
		{"0.0", "1", ""},
		{"-0", "0", ""},
		{"1", "1e999999999", ""},
	} {
		model := func(value string) string { return oneModel(`"p":{"i":` + value + `,"o":2}`) }
		_, _, full := diffSnapshots(t, writeSnapshot(t, "2026-12-22", model(tc.old)), writeSnapshot(t, "2026-12-29", model(tc.now)))
		if want := "    input: " + tc.old + " → " + tc.now + tc.want + "\n"; !strings.Contains(full, want) {
			t.Errorf("no %q in:\n%s", want, full)
		}
	}
}

// Python reads and writes these three, and JSON does not have them.
func TestSnapshotDiffRefusesNumbersThatJSONDoesNotHave(t *testing.T) {
	good := writeSnapshot(t, "2026-12-22", oneModel(`"p":{"i":1,"o":2}`))
	for _, value := range []string{"NaN", "Infinity", "-Infinity"} {
		bad := writeSnapshot(t, "2026-12-29", oneModel(`"p":{"i":`+value+`,"o":2}`))
		for name, files := range map[string][]string{"old": {bad, good}, "new": {good, bad}, "both": {bad, bad}} {
			out, err := exec.Command("python3", "../../scripts/catalog_snapshot_diff.py", files[0], files[1]).CombinedOutput()
			if err == nil || strings.Contains(string(out), "changed=") || !strings.Contains(string(out), bad+": "+value) {
				t.Errorf("%s in %s: error %v, output %q", value, name, err, out)
			}
		}
	}
}

// The guide prints the report and the answer to one place, which can be a file.
func TestSnapshotDiffWritesTheReportBeforeTheAnswer(t *testing.T) {
	before, after := writeSnapshot(t, "2026-12-22", oneModel(`"p":{"i":1,"o":2}`)), writeSnapshot(t, "2026-12-29", oneModel(`"p":{"i":3,"o":2}`))
	_, _, full := diffSnapshots(t, before, after)
	for _, target := range []string{"/dev/stdout", "-"} {
		path := filepath.Join(t.TempDir(), "report")
		out, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		command := exec.Command("python3", "../../scripts/catalog_snapshot_diff.py", before, after, "--full", target)
		command.Stdout = out
		if err := command.Run(); err != nil {
			t.Fatal(err)
		}
		_ = out.Close()
		if got, err := os.ReadFile(path); err != nil || string(got) != full+"changed=true\n" {
			t.Errorf("%s: %v, the file has:\n%s", target, err, got)
		}
	}
}

// Once an announced date has passed, the generator writes other data from the
// same models.dev. That is a change, under a heading of its own.
func TestSnapshotDiffShowsAnAnnouncedPriceOnItsDate(t *testing.T) {
	dir := t.TempDir()
	first, second := filepath.Join(dir, "first.json"), filepath.Join(dir, "second.json")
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
	if changed, _, full := diffSnapshots(t, at("2026-12-29"), at("2026-12-31")); changed {
		t.Errorf("no date has passed:\n%s", full)
	}
	changed, summary, _ := diffSnapshots(t, at("2026-12-29"), at("2027-01-05"))
	if !changed || strings.Contains(summary, "== Changed prices") ||
		!strings.Contains(summary, "== Announced prices that are now in effect: 1 model\nlab\n  model-1\n    input: 1.0 → 2 (+100.0%)\n    output: 2.0 → 4 (+100.0%)\n") {
		t.Errorf("changed %t:\n%s", changed, summary)
	}
	// Another price than the announced one is an ordinary change.
	announced := writeSnapshot(t, "2026-12-29", oneModel(`"p":{"i":1,"o":2},"nx":[{"d":"2027-01-01","p":{"i":2,"o":4}}]`))
	if changed, summary, _ := diffSnapshots(t, announced, writeSnapshot(t, "2027-01-05", oneModel(`"p":{"i":3,"o":4}`))); !changed || !strings.Contains(summary, "== Changed prices: 1 model\nlab\n  model-1\n    input: 1 → 3 (+200.0%)") {
		t.Errorf("changed %t:\n%s", changed, summary)
	}
}

// The mark "k" decides whether a running server keeps the bundled price. It can
// change on the day of an announced price, and on its own.
func TestSnapshotDiffShowsTheMarkForASyncBesideAnAnnouncedPrice(t *testing.T) {
	before := writeSnapshot(t, "2026-12-29", oneModel(`"p":{"i":1,"o":2},"k":true,"nx":[{"d":"2027-01-01","p":{"i":2,"o":4}}]`))
	const line = "bundled price stays after a sync: true → none"
	for after, marked := range map[string]bool{`"p":{"i":2,"o":4},"k":true`: false, `"p":{"i":2,"o":4}`: true} {
		changed, summary, full := diffSnapshots(t, before, writeSnapshot(t, "2027-01-05", oneModel(after)))
		if !changed || strings.Contains(summary, line) != marked || strings.Contains(full, line) != marked {
			t.Errorf("%s: changed %t, the mark is in the report: %t\n%s", after, changed, !marked, full)
		}
	}
}

// The spans differ only at the end. Both complete prices fit in the issue.
func TestSnapshotDiffShowsWholeHoursThatFit(t *testing.T) {
	hours := func(spans, last int) string {
		var all []string
		for i := range spans {
			start := 30 + i*2
			if i == spans-1 {
				start = last
			}
			all = append(all, fmt.Sprintf(`{"days":["mon","tue","wed","thu","fri"],"start_minute_utc":%d,"end_minute_utc":%d}`, start, start+1))
		}
		return oneModel(`"p":{"i":1,"o":2},"op":{"input_bps":5000,"output_bps":5000,"peak":[` + strings.Join(all, ",") + `]}`)
	}
	for _, spans := range []int{11, 100} {
		changed, summary, full := diffSnapshots(t, writeSnapshot(t, "2026-12-22", hours(spans, 19*60+30)), writeSnapshot(t, "2026-12-29", hours(spans, 19*60+31)))
		if !changed || !strings.Contains(summary, "== Changed prices: 1 model\n") {
			t.Errorf("%d spans: changed %t:\n%s", spans, changed, summary)
		}
		if strings.Count(full, "19:30-19:31") != 1 || strings.Count(full, "19:31-19:32") != 1 || strings.Contains(full, "cut here") {
			t.Errorf("%d spans: the full report does not show both hours:\n%s", spans, full)
		}
		if strings.Count(summary, "19:30-19:31") != 1 || strings.Count(summary, "19:31-19:32") != 1 || strings.Contains(summary, "cut here") {
			t.Errorf("%d spans: summary hides the change in the last span (%d bytes)", spans, len(summary))
		}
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
		"discount":            {`"output_bps":5000`, `"output_bps":2500`, "off-peak output: 50% of the peak price → 25% of the peak price, in JSON: 5000 → 2500 (-50.0%)"},
		"hours":               {`"end_minute_utc":240`, `"end_minute_utc":300`, "peak hours (UTC): mon tue 01:00-04:00 → mon tue 01:00-05:00"},
		"holidays":            {`"label":"x"`, `"label":"x","holidays":"CN"`, `off-peak field "holidays": none → "CN"`},
		"announced price":     {`"i":3,"o":6`, `"i":3,"o":7`, "from 2027-06-01, output: 6 → 7"},
		"announced date":      {`2027-06-01`, `2027-07-01`, "from 2027-07-01, input: none → 3"},
		"after a sync":        {`"nx"`, `"k":true,"nx"`, "bundled price stays after a sync: none → true"},
		"a field to come":     {`"e":0.05`, `"e":0.05,"z":7`, `field "z": none → 7`},
	} {
		if strings.Count(base, tc.old) != 1 {
			t.Fatalf("%s: %q must be in the base once", name, tc.old)
		}
		changed, summary, _ := diffSnapshots(t, writeSnapshot(t, "2026-12-22", oneModel(base)), writeSnapshot(t, "2026-12-29", oneModel(strings.Replace(base, tc.old, tc.new, 1))))
		if !changed || !strings.Contains(summary, "== Changed prices: 1 model\n") || !strings.Contains(summary, "\n    "+tc.want) {
			t.Errorf("%s: changed %t, want %q in:\n%s", name, changed, tc.want, summary)
		}
	}
}

func TestSnapshotDiffNamesProvidersAndModels(t *testing.T) {
	before := writeSnapshot(t, "2026-12-22", `{"lab":{"a":"https://old.example/v1","m":{"stays":{},"goes":{}}},"gone":{"m":{"x":{}}}}`)
	after := writeSnapshot(t, "2026-12-29", `{"lab":{"a":"https://new.example/v1","m":{"stays":{},"comes":{"p":{"i":1,"o":2}},"comes too":{}}},"here":{"a":"https://here.example","m":{"y":{"l":{"c":7}},"z":{}}}}`)
	changed, summary, full := diffSnapshots(t, before, after)
	if !changed {
		t.Error("not a change")
	}
	const other = "== Other fields of new and changed models: 1 model\n"
	if !strings.Contains(full, other+"here\n  y\n    context and output limit: none → {\"c\": 7}\n") || !strings.Contains(summary, other+"[not shown here: 1 of 1]\n") {
		t.Errorf("the other fields of a new model:\n%s", full)
	}
	for _, want := range []string{
		"== New providers: 1 provider\nhere\n    models: 2\n    address: none → \"https://here.example\"\n",
		"== Removed providers: 1 provider\ngone\n    models: 1\n",
		"== New models: 4 models\nhere\n  y: no price\n  z: no price\nlab\n  comes: input 1, output 2\n  comes too: no price\n",
		"== Removed models: 2 models\ngone\n  x\nlab\n  goes\n",
		"== Changed facts of providers: 1 provider\nlab\n    address: \"https://old.example/v1\" → \"https://new.example/v1\"\n",
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("no %q in:\n%s", want, summary)
		}
	}
}

// Anybody can propose a name to models.dev. None of them may be read as Markdown,
// in whatever field it stands.
func TestSnapshotDiffKeepsNamesInsideCode(t *testing.T) {
	long := "EVIL " + strings.Repeat("long", 20_000)
	hostile := []string{
		"EVIL @someone", "EVIL ```", "EVIL\n```\n@someone", "EVIL\r\n~~~\r\n# x", "EVIL `````` x", "EVIL <img src=x>", "EVIL | a | b |",
		"EVIL [x](https://evil.example)", "EVIL\u2028```\u2028x", "EVIL\u202egnp", "EVIL\x1b[31m", "EVIL\n::error::x", "```", "`````````", long,
	}
	providers := func(price int) string {
		all := map[string]any{}
		for i, name := range hostile {
			hours := map[string]any{"peak": []any{map[string]any{"days": []string{name}, "start_minute_utc": price, "end_minute_utc": 9}}, "label": fmt.Sprint(name, price)}
			models := map[string]any{name: map[string]any{"n": fmt.Sprint(name, price), "p": map[string]any{"i": price, "o": 1, name: price}, "op": hours,
				"nx": []any{map[string]any{"d": "9 " + name, "p": map[string]any{"i": price}}}, name: price}}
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
		for _, title := range []string{"Changed prices", "Changed facts of providers", "New providers", "Removed providers", "New models", "Removed models", "Other fields of new and changed models"} {
			if !strings.Contains(text, "== "+title) {
				t.Fatalf("%s: the test has nothing under %q", name, title)
			}
		}
		if out := outsideCode(t, text); strings.Contains(out, "EVIL") || strings.ContainsAny(out, "@<|~[`") {
			t.Errorf("%s: a name is outside the code block:\n%s", name, out)
		}
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "::") {
				t.Errorf("%s: a name made its own line: %.80q", name, line)
			}
		}
		if strings.ContainsAny(text, "\r\x1b\u2028\u202e") {
			t.Errorf("%s has a control character", name)
		}
	}
	if !strings.Contains(full, `EVIL\u000a`+"```"+`\u000a@someone`) {
		t.Error("a name with a line break is not recognizable")
	}
	if strings.Contains(summary, long) || !strings.Contains(summary, "not shown here") || !strings.Contains(full, long) || strings.Contains(full, "cut here") {
		t.Error("an oversized name must be counted as omitted in the summary and whole in the full report")
	}
}

func TestSnapshotDiffKeepsDistinctIDs(t *testing.T) {
	providers := func(price int) string {
		return fmt.Sprintf(`{"lab\nx":{"m":{"a\nb":{"p":{"i":%d}}}},"lab\\u000ax":{"m":{"a\\u000ab":{"p":{"i":%d}}}}}`, price, price+1)
	}
	_, summary, full := diffSnapshots(t, writeSnapshot(t, "2026-12-22", providers(1)), writeSnapshot(t, "2026-12-29", providers(2)))
	for _, report := range []string{summary, full} {
		contains(t, report, "lab\\u000ax\n  a\\u000ab\n    input: 1 → 2", "lab\\\\u000ax\n  a\\\\u000ab\n    input: 2 → 3")
	}
}

func TestSnapshotDiffCountsAnOversizedPriceAsOmitted(t *testing.T) {
	providers := func(price int) string {
		return fmt.Sprintf(`{"lab":{"m":{"a":{"op":{"label":"%s%d"}},"b":{"p":{"i":%d}}}}}`, strings.Repeat("large", 14000), price, price)
	}
	_, summary, full := diffSnapshots(t, writeSnapshot(t, "2026-12-22", providers(1)), writeSnapshot(t, "2026-12-29", providers(2)))
	contains(t, summary, "- Changed prices: 2 models, **1 not shown here**", "  b\n    input: 1 → 2")
	if len(summary) > 60_000 || strings.Contains(summary, "large") || !strings.Contains(full, "large1\" → \"large") || !strings.Contains(full, "large2\"") {
		t.Error("oversized price must be omitted as a unit only from the summary")
	}
}

// An added model with a very long fence must not displace a changed price.
func TestSnapshotDiffBudgetsBothFences(t *testing.T) {
	old := writeSnapshot(t, "2026-12-22", oneModel(`"p":{"i":1}`))
	for _, n := range []int{10_000, 41_000} {
		name := strings.Repeat("`", n)
		providers := fmt.Sprintf(`{"lab":{"n":"Lab","m":{"model-1":{"p":{"i":2}},%q:{"p":{"i":3}}}}}`, name)
		_, summary, full := diffSnapshots(t, old, writeSnapshot(t, "2026-12-29", providers))
		if len(summary) > 60_000 || !strings.Contains(summary, "input: 1 → 2") || !strings.Contains(full, name+": input 3") {
			t.Errorf("fence of %d: changed price lost or report invalid (%d bytes)", n, len(summary))
		}
		if strings.Contains(summary, name+": input 3") != (n == 10_000) || strings.Contains(summary, "1 not shown here") != (n == 41_000) {
			t.Errorf("fence of %d: wrong inclusion or omission count", n)
		}
	}
}

// The ID of a provider stands on a line of its own, like the end of a code block.
func TestSnapshotDiffKeepsAProviderNamedLikeAFence(t *testing.T) {
	for ticks := 3; ticks <= 12; ticks++ {
		providers := func(price int) string {
			return fmt.Sprintf(`{%q:{"m":{"**bold**":{"p":{"i":%d,"o":1}}}}}`, strings.Repeat("`", ticks), price)
		}
		_, summary, full := diffSnapshots(t, writeSnapshot(t, "2026-12-22", providers(1)), writeSnapshot(t, "2026-12-29", providers(2)))
		for _, text := range []string{summary, full} {
			if out := outsideCode(t, text); strings.Contains(out, "**bold**") || !strings.Contains(out, "provider's own price page") {
				t.Errorf("%d backticks:\n%s", ticks, text)
			}
		}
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
	if !strings.Contains(outsideCode(t, summary), "- New models: 300 models, **150 not shown here**\n") || !strings.Contains(summary, "[not shown here: 150 of 300]") {
		t.Errorf("the summary does not say how many new models it leaves out:\n%s", outsideCode(t, summary))
	}
	if got := strings.Count(full, "\n  new-"); got != 300 || strings.Contains(full, "not shown here") {
		t.Errorf("the full summary has %d of 300 new models", got)
	}
}

func TestSnapshotDiffSaysWhatDoesNotFit(t *testing.T) {
	_, summary, full := diffSnapshots(t, writeSnapshot(t, "2026-12-22", manyModels(1, map[string]int{"model": 5_000})), writeSnapshot(t, "2026-12-29", manyModels(2, map[string]int{"model": 5_000})))
	if len(summary) > 60_000 || len(summary) < 55_000 {
		t.Errorf("the summary has %d bytes", len(summary))
	}
	shown := strings.Count(summary, "input: 1 → 2")
	if want := fmt.Sprintf("- Changed prices: 5000 models, **%d not shown here**\n", 5_000-shown); !strings.Contains(outsideCode(t, summary), want) {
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
		"a key twice":    `{"schema_version":1,"captured_at":"2026-12-29","providers":{"lab":{"m":{"model-1":{"n":"One","n":"One"}}}}}`,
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
