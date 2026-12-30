package model

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
	"testing"
)

// fiveLevelPayloadJSON contains a 5-level nested JSON Schema with tools[]
// ordering, large integer (> 2^53), formatted float (1.00), HTML/placeholder
// characters (<>&), Unicode, null, bool, empty object, and empty array.
const fiveLevelPayloadJSON = `{
	"z_meta": {
		"unicode": "日本語 🚀 café",
		"placeholder": "__TOLLARCH_REDACTED_<API_KEY>_&>__",
		"empty_obj": {},
		"empty_arr": [],
		"flag_true": true,
		"flag_false": false,
		"nothing": null,
		"big_int": 9007199254740993,
		"exact_float": 1.00
	},
	"messages": [
		{"role": "system", "content": "Compare a < b && c > d"},
		{"role": "user", "content": "Second message must stay second"}
	],
	"tools": [
		{
			"name": "zeta_tool",
			"description": "Must remain first in tools[]",
			"input_schema": {
				"type": "object",
				"required": ["query", "filters"],
				"properties": {
					"filters": {
						"type": "object",
						"properties": {
							"nested_l4": {
								"type": "object",
								"properties": {
									"nested_l5": {
										"z_field": 9007199254740993,
										"a_field": 1.00,
										"expr": "<x> & <y>"
									}
								}
							}
						}
					},
					"query": {"type": "string"}
				}
			}
		},
		{
			"name": "alpha_tool",
			"description": "Must remain second despite alphabetical name",
			"input_schema": {
				"type": "object",
				"properties": {}
			}
		}
	]
}`

func TestCanonicalMarshal_FiveLevelNestedSchemaAndPreservation(t *testing.T) {
	t.Parallel()

	// Unmarshal via json.RawMessage so CanonicalMarshal exercises the full
	// encode + canonicalize pipeline on a struct containing json.RawMessage,
	// map[string]any, and typed fields.
	type requestEnvelope struct {
		ZPayload json.RawMessage `json:"z_payload"`
		Model    string          `json:"model"`
		MaxInt   int64           `json:"max_int"`
	}

	env := requestEnvelope{
		ZPayload: json.RawMessage(fiveLevelPayloadJSON),
		Model:    "claude-sonnet-4-6",
		MaxInt:   9007199254740993,
	}

	got, err := CanonicalMarshal(env)
	if err != nil {
		t.Fatalf("CanonicalMarshal() error = %v", err)
	}
	s := string(got)

	// 1. No trailing newline.
	if strings.HasSuffix(s, "\n") {
		t.Fatalf("expected no trailing newline, got %q", s[len(s)-5:])
	}

	// 2. Top-level keys sorted: max_int < model < z_payload.
	idxMaxInt := strings.Index(s, `"max_int":9007199254740993`)
	idxModel := strings.Index(s, `"model":"claude-sonnet-4-6"`)
	idxPayload := strings.Index(s, `"z_payload":{`)
	if !(idxMaxInt >= 0 && idxMaxInt < idxModel && idxModel < idxPayload) {
		t.Fatalf("top-level keys not sorted or big int lost: %s", s)
	}

	// 3. Large integer and float literal preserved verbatim.
	if strings.Count(s, "9007199254740993") != 3 {
		t.Fatalf("expected 3 occurrences of 9007199254740993, got %d in %s", strings.Count(s, "9007199254740993"), s)
	}
	if strings.Count(s, "1.00") != 2 {
		t.Fatalf("expected 2 occurrences of exact float 1.00, got %d in %s", strings.Count(s, "1.00"), s)
	}

	// 4. HTML escaping disabled (<, >, & preserved literally).
	if strings.Contains(s, `\u003c`) || strings.Contains(s, `\u003e`) || strings.Contains(s, `\u0026`) {
		t.Fatalf("unexpected HTML escape sequence in output: %s", s)
	}
	for _, wantSubstr := range []string{
		`"__TOLLARCH_REDACTED_<API_KEY>_&>__"`,
		`"Compare a < b && c > d"`,
		`"<x> & <y>"`,
		`"日本語 🚀 café"`,
		`"empty_arr":[]`,
		`"empty_obj":{}`,
		`"flag_false":false`,
		`"flag_true":true`,
		`"nothing":null`,
	} {
		if !strings.Contains(s, wantSubstr) {
			t.Fatalf("missing expected substring %s in %s", wantSubstr, s)
		}
	}

	// 5. Array order strictly preserved: tools[] keeps zeta_tool before alpha_tool,
	//    messages[] keeps system before user, required[] keeps query before filters.
	idxZeta := strings.Index(s, `"name":"zeta_tool"`)
	idxAlpha := strings.Index(s, `"name":"alpha_tool"`)
	if !(idxZeta >= 0 && idxZeta < idxAlpha) {
		t.Fatalf("tools[] array order was mutated: %s", s)
	}
	idxSys := strings.Index(s, `"role":"system"`)
	idxUsr := strings.Index(s, `"role":"user"`)
	if !(idxSys >= 0 && idxSys < idxUsr) {
		t.Fatalf("messages[] array order was mutated: %s", s)
	}
	if !strings.Contains(s, `"required":["query","filters"]`) {
		t.Fatalf("required[] array order was mutated: %s", s)
	}

	// 6. 5th-level object keys sorted: a_field < expr < z_field.
	wantL5 := `"nested_l5":{"a_field":1.00,"expr":"<x> & <y>","z_field":9007199254740993}`
	if !strings.Contains(s, wantL5) {
		t.Fatalf("5th-level nested object not canonicalized: want %s in %s", wantL5, s)
	}
}

func TestCanonicalMarshal_Concurrent100SHA256Consistency(t *testing.T) {
	t.Parallel()

	const workers = 100

	// Compute baseline from raw JSON.
	baselineBytes, err := CanonicalizeJSON([]byte(fiveLevelPayloadJSON))
	if err != nil {
		t.Fatalf("CanonicalizeJSON baseline error = %v", err)
	}
	baselineSum := sha256.Sum256(baselineBytes)
	baselineHex := hex.EncodeToString(baselineSum[:])

	var (
		wg      sync.WaitGroup
		hashes  = make([]string, workers)
		errs    = make([]error, workers)
		rawMsgs = make([]byte, len(fiveLevelPayloadJSON))
	)
	copy(rawMsgs, fiveLevelPayloadJSON)

	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()

			// Independently decode into map[string]any with UseNumber to force
			// randomized Go map iteration order on every goroutine.
			dec := json.NewDecoder(bytes.NewReader(rawMsgs))
			dec.UseNumber()
			var decoded any
			if err := dec.Decode(&decoded); err != nil {
				errs[idx] = err
				return
			}

			h, err := CanonicalSHA256(decoded)
			if err != nil {
				errs[idx] = err
				return
			}
			hashes[idx] = h
		}(i)
	}
	wg.Wait()

	for i := range workers {
		if errs[i] != nil {
			t.Fatalf("worker %d failed: %v", i, errs[i])
		}
		if hashes[i] != baselineHex {
			t.Fatalf("worker %d hash mismatch: got %s, want %s", i, hashes[i], baselineHex)
		}
	}
}

func TestCanonicalizeJSON_EquivalentKeyOrdersByteIdentical(t *testing.T) {
	t.Parallel()

	jsonA := `{
		"z": 1,
		"a": {
			"d": [3, 2, 1],
			"b": "hello <world> & friends",
			"c": 9007199254740993
		},
		"m": 1.00
	}`

	jsonB := `{"m":1.00,"a":{"c":9007199254740993,"b":"hello <world> & friends","d":[3,2,1]},"z":1}`

	jsonC := `{
		"a": {
			"b": "hello <world> & friends",
			"c": 9007199254740993,
			"d": [3, 2, 1]
		},
		"m": 1.00,
		"z": 1
	}   ` + "\n\t\r"

	outA, err := CanonicalizeJSON([]byte(jsonA))
	if err != nil {
		t.Fatalf("CanonicalizeJSON(jsonA) error = %v", err)
	}
	outB, err := CanonicalizeJSON([]byte(jsonB))
	if err != nil {
		t.Fatalf("CanonicalizeJSON(jsonB) error = %v", err)
	}
	outC, err := CanonicalizeJSON([]byte(jsonC))
	if err != nil {
		t.Fatalf("CanonicalizeJSON(jsonC) error = %v", err)
	}

	want := `{"a":{"b":"hello <world> & friends","c":9007199254740993,"d":[3,2,1]},"m":1.00,"z":1}`
	for name, out := range map[string][]byte{"A": outA, "B": outB, "C": outC} {
		if string(out) != want {
			t.Fatalf("variant %s mismatch:\ngot:  %s\nwant: %s", name, string(out), want)
		}
	}
	if !bytes.Equal(outA, outB) || !bytes.Equal(outB, outC) {
		t.Fatalf("equivalent JSON inputs did not produce byte-identical outputs")
	}

	// Verify UTF-8 byte-order sorting for non-ASCII keys as well.
	utf8A := `{"é":1,"a":2,"Z":3,"中":4}`
	utf8B := `{"中":4,"Z":3,"a":2,"é":1}`
	uA, err := CanonicalizeJSON([]byte(utf8A))
	if err != nil {
		t.Fatalf("CanonicalizeJSON(utf8A) error = %v", err)
	}
	uB, err := CanonicalizeJSON([]byte(utf8B))
	if err != nil {
		t.Fatalf("CanonicalizeJSON(utf8B) error = %v", err)
	}
	wantUTF8 := `{"Z":3,"a":2,"é":1,"中":4}`
	if string(uA) != wantUTF8 || !bytes.Equal(uA, uB) {
		t.Fatalf("UTF-8 key order mismatch: got %s / %s, want %s", uA, uB, wantUTF8)
	}
}

func TestCanonicalizeJSON_InvalidAndTrailingDataRejected(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		input string
	}{
		{name: "empty", input: ""},
		{name: "whitespace_only", input: "   \n\t\r  "},
		{name: "truncated_object", input: `{"a":1`},
		{name: "trailing_comma_object", input: `{"a":1,}`},
		{name: "trailing_comma_array", input: `[1,2,]`},
		{name: "unquoted_key", input: `{a:1}`},
		{name: "trailing_garbage_text", input: `{"a":1} garbage`},
		{name: "trailing_second_object", input: `{"a":1} {"b":2}`},
		{name: "trailing_number", input: `{"a":1} 42`},
		{name: "trailing_null", input: `{"a":1} null`},
		{name: "trailing_comma_after_object", input: `{"a":1},`},
		{name: "trailing_bracket", input: `[1,2]]`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, err := CanonicalizeJSON([]byte(tc.input))
			if err == nil {
				t.Fatalf("CanonicalizeJSON(%q) unexpectedly succeeded with %q", tc.input, string(out))
			}
		})
	}
}

func TestCanonicalMarshal_PrimitivesAndErrors(t *testing.T) {
	t.Parallel()

	// Nil and scalar values.
	nilOut, err := CanonicalMarshal(nil)
	if err != nil || string(nilOut) != "null" {
		t.Fatalf("CanonicalMarshal(nil) = (%q, %v), want (\"null\", nil)", nilOut, err)
	}

	// Unsupported Go type must return an error.
	if _, err := CanonicalMarshal(func() {}); err == nil {
		t.Fatalf("expected error for unsupported func type")
	}
	if _, err := CanonicalSHA256(make(chan int)); err == nil {
		t.Fatalf("expected error from CanonicalSHA256 for unsupported chan type")
	}

	// CanonicalSHA256 must match manual SHA-256 of CanonicalMarshal output.
	input := map[string]any{"b": 1, "a": "<tag>&"}
	b, err := CanonicalMarshal(input)
	if err != nil {
		t.Fatalf("CanonicalMarshal error = %v", err)
	}
	sum := sha256.Sum256(b)
	wantHash := hex.EncodeToString(sum[:])

	gotHash, err := CanonicalSHA256(input)
	if err != nil {
		t.Fatalf("CanonicalSHA256 error = %v", err)
	}
	if gotHash != wantHash {
		t.Fatalf("CanonicalSHA256 = %s, want %s", gotHash, wantHash)
	}
}

func BenchmarkCanonicalizeJSON(b *testing.B) {
	raw := []byte(fiveLevelPayloadJSON)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := CanonicalizeJSON(raw); err != nil {
			b.Fatalf("CanonicalizeJSON error = %v", err)
		}
	}
}

func TestCanonicalizeJSON_DuplicateKeysEscapedKeysAndNil(t *testing.T) {
	// Duplicate object keys follow last-key-wins semantics deterministically.
	dupOut, err := CanonicalizeJSON([]byte(`{"a":1,"b":2,"a":3}`))
	if err != nil {
		t.Fatalf("duplicate keys: %v", err)
	}
	if string(dupOut) != `{"a":3,"b":2}` {
		t.Fatalf("unexpected duplicate key output: %s", dupOut)
	}

	// Escaped characters in both object keys and string values (quotes, backslash, control chars, HTML chars).
	escIn := `{"z\nkey":"val\twith\"quote\\and\u0000null","<k>&\"\\":"<v>&"}`
	escOut, err := CanonicalizeJSON([]byte(escIn))
	if err != nil {
		t.Fatalf("escaped keys: %v", err)
	}
	wantEsc := `{"<k>&\"\\":"<v>&","z\nkey":"val\twith\"quote\\and\u0000null"}`
	if string(escOut) != wantEsc {
		t.Fatalf("escaped keys mismatch:\ngot:  %s\nwant: %s", escOut, wantEsc)
	}

	// Nil input is rejected cleanly.
	if _, err := CanonicalizeJSON(nil); err == nil {
		t.Fatalf("expected error for nil JSON input")
	}
}

// Leaving out the second pass must not change a byte of what is sent.
func TestCanonicalMarshal_OnePassWritesTheSame(t *testing.T) {
	var decoded any
	if err := json.Unmarshal([]byte(fiveLevelPayloadJSON), &decoded); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]any{
		"decoded":      decoded,
		"numbers":      map[string]any{"b": 1.0, "a": 1e21, "c": 0.1, "d": int64(1) << 60, "e": 7, "f": json.Number("1.00"), "g": -0.0},
		"text":         map[string]any{"é": "\u2028<&>\u2029\x00\t\"\\", "z": "", "Z": "日本語 🚀", "": nil},
		"nil values":   map[string]any{"m": map[string]any(nil), "l": []any(nil), "b": []map[string]any(nil)},
		"blocks":       map[string]any{"messages": []map[string]any{{"role": "user", "content": []map[string]any{{"type": "text", "text": "a"}}}}},
		"plain string": "a < b",
		// Structs need the second pass: their fields are not sorted.
		"a struct":        map[string]any{"contents": []any{geminiPart{Text: "a", InlineData: &geminiBlob{MimeType: "b", Data: "c"}}}},
		"a list of names": map[string]any{"b": []string{"z", "a"}, "a": map[string]string{"z": "1", "a": "2"}},
	} {
		var raw bytes.Buffer
		enc := json.NewEncoder(&raw)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v); err != nil {
			t.Fatal(name, err)
		}
		want, err := CanonicalizeJSON(raw.Bytes())
		if err != nil {
			t.Fatal(name, err)
		}
		if got, err := CanonicalMarshal(v); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: %v\n got %s\nwant %s", name, err, got, want)
		}
	}
	if sortedByEncoder(map[string]any{"a": []any{geminiPart{}}}) {
		t.Error("a struct inside a map was taken for sorted")
	}
}
