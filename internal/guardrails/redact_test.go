package guardrails

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func testDerivedKey(t *testing.T, seed string) []byte {
	t.Helper()
	key, err := DeriveGuardrailKey([]byte(seed))
	if err != nil {
		t.Fatalf("DeriveGuardrailKey failed: %v", err)
	}
	return key
}

func TestParseActionAndPolicyValidation(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		in   string
		want Action
	}{
		{"redact_restore", ActionRedactRestore},
		{" REDACT_RESTORE ", ActionRedactRestore},
		{"redact_only", ActionRedactOnly},
		{"block", ActionBlock},
		{"audit", ActionAudit},
	} {
		got, err := ParseAction(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ParseAction(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}

	for _, bad := range []string{"", "unknown", "redact", "allow"} {
		if _, err := ParseAction(bad); !errors.Is(err, ErrInvalidAction) {
			t.Errorf("ParseAction(%q) error = %v, want ErrInvalidAction", bad, err)
		}
	}

	def := DefaultPolicy()
	if def.Action != ActionRedactRestore || !def.EnableSecrets || def.EnablePII || !def.ExemptPrivateChannel {
		t.Fatalf("unexpected DefaultPolicy: %+v", def)
	}
	if err := def.Validate(); err != nil {
		t.Fatalf("DefaultPolicy.Validate() = %v", err)
	}

	for _, badScore := range []float64{-0.1, 1.1, math.NaN(), math.Inf(1)} {
		p := DefaultPolicy()
		p.MinScore = badScore
		if err := p.Validate(); !errors.Is(err, ErrInvalidPolicy) {
			t.Errorf("MinScore %v: err = %v, want ErrInvalidPolicy", badScore, err)
		}
	}

	p := DefaultPolicy()
	p.CustomPatterns = []string{"secret_marker["}
	err := p.Validate()
	if !errors.Is(err, ErrInvalidPattern) {
		t.Fatalf("invalid custom pattern err = %v, want ErrInvalidPattern", err)
	}
	if strings.Contains(err.Error(), "secret_marker") {
		t.Fatalf("error leaked custom pattern: %v", err)
	}
}

func TestKeyDerivationAndZeroKeyRejection(t *testing.T) {
	t.Parallel()

	for _, badKey := range [][]byte{nil, {}, make([]byte, 32)} {
		if _, err := DeriveGuardrailKey(badKey); !errors.Is(err, ErrInvalidGuardrailKey) {
			t.Errorf("DeriveGuardrailKey(len=%d) = %v, want ErrInvalidGuardrailKey", len(badKey), err)
		}
		if _, err := FormatPlaceholder(badKey, "user-1", "AWS", "AKIA"+strings.Repeat("A", 16)); !errors.Is(err, ErrInvalidGuardrailKey) {
			t.Errorf("FormatPlaceholder(len=%d) = %v, want ErrInvalidGuardrailKey", len(badKey), err)
		}
		if _, err := NewRedactor(DefaultPolicy(), badKey); !errors.Is(err, ErrInvalidGuardrailKey) {
			t.Errorf("NewRedactor(redact_restore, zero/empty) = %v, want ErrInvalidGuardrailKey", err)
		}
		onlyPolicy := DefaultPolicy()
		onlyPolicy.Action = ActionRedactOnly
		if _, err := NewRedactor(onlyPolicy, badKey); !errors.Is(err, ErrInvalidGuardrailKey) {
			t.Errorf("NewRedactor(redact_only, zero/empty) = %v, want ErrInvalidGuardrailKey", err)
		}
	}

	// Block and Audit policies work without a placeholder key, but still reject all-zero non-empty keys.
	for _, action := range []Action{ActionBlock, ActionAudit} {
		p := DefaultPolicy()
		p.Action = action
		if _, err := NewRedactor(p, nil); err != nil {
			t.Errorf("NewRedactor(%s, nil) unexpected error: %v", action, err)
		}
		if _, err := NewRedactor(p, make([]byte, 32)); !errors.Is(err, ErrInvalidGuardrailKey) {
			t.Errorf("NewRedactor(%s, all-zero) = %v, want ErrInvalidGuardrailKey", action, err)
		}
	}

	k1 := testDerivedKey(t, "sealing-key-alpha")
	k2 := testDerivedKey(t, "sealing-key-alpha")
	k3 := testDerivedKey(t, "sealing-key-beta")
	if !bytes.Equal(k1, k2) || len(k1) != 32 {
		t.Fatal("DeriveGuardrailKey not deterministic 32-byte output")
	}
	if bytes.Equal(k1, k3) {
		t.Fatal("different sealing keys derived identical guardrail key")
	}
}

func TestDeterministicPlaceholderAcrossTurnsPodsAndPrincipals(t *testing.T) {
	t.Parallel()

	sealingKey := []byte("prod-sealing-key-fixture-32bytes!")
	keyPodA, err := DeriveGuardrailKey(sealingKey)
	if err != nil {
		t.Fatal(err)
	}
	keyPodB, err := DeriveGuardrailKey(sealingKey)
	if err != nil {
		t.Fatal(err)
	}

	podA, err := NewRedactor(DefaultPolicy(), keyPodA)
	if err != nil {
		t.Fatal(err)
	}
	podB, err := NewRedactor(DefaultPolicy(), keyPodB)
	if err != nil {
		t.Fatal(err)
	}

	awsKey := "AKIA" + strings.Repeat("B2", 8)
	ghToken := "ghp_" + strings.Repeat("c3", 18)
	payload := []byte("export AWS_ACCESS_KEY_ID=" + awsKey + "\nexport GH_TOKEN=" + ghToken)

	// 3 consecutive turns on Pod A + cross-pod check on Pod B must produce byte-identical output.
	var baseline []byte
	for turn := 1; turn <= 3; turn++ {
		out, rmap, res, err := podA.Redact("principal-alice", payload)
		if err != nil {
			t.Fatalf("turn %d redact failed: %v", turn, err)
		}
		if res.Action != ActionRedactRestore || res.RedactedCount != 2 || res.Blocked {
			t.Fatalf("turn %d unexpected result: %+v", turn, res)
		}
		wantCats := []string{"AWS_ACCESS_KEY", "GITHUB_TOKEN"}
		if !slices.Equal(res.RuleCategories, wantCats) {
			t.Fatalf("turn %d categories = %v, want %v", turn, res.RuleCategories, wantCats)
		}
		if bytes.Contains(out, []byte(awsKey)) || bytes.Contains(out, []byte(ghToken)) {
			t.Fatalf("turn %d leaked raw secret in redacted output", turn)
		}
		if len(rmap) != 2 {
			t.Fatalf("turn %d restoreMap len = %d, want 2", turn, len(rmap))
		}
		if turn == 1 {
			baseline = out
		} else if !bytes.Equal(out, baseline) {
			t.Fatalf("turn %d placeholder drifted:\ngot:  %s\nwant: %s", turn, out, baseline)
		}
	}

	outPodB, _, _, err := podB.Redact("principal-alice", payload)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(outPodB, baseline) {
		t.Fatalf("cross-pod placeholder mismatch:\npodB: %s\npodA: %s", outPodB, baseline)
	}

	// Different principal must produce different placeholders to prevent cross-member correlation.
	outBob, _, _, err := podA.Redact("principal-bob", payload)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(outBob, baseline) {
		t.Fatalf("different principals produced identical placeholders: %s", outBob)
	}

	// Verify exact placeholder format <<TOLLARCH_SECRET_<TYPE>_<8HEX>>>.
	placeholderRe := regexp.MustCompile(`<<TOLLARCH_SECRET_[A-Z0-9_]+_[0-9a-f]{8}>>`)
	matches := placeholderRe.FindAllString(string(baseline), -1)
	if len(matches) != 2 {
		t.Fatalf("expected 2 formatted placeholders, got %v in %q", matches, baseline)
	}
}

func TestFourActionModesAndZeroPlaintextMetadata(t *testing.T) {
	t.Parallel()

	key := testDerivedKey(t, "mode-test-key")
	secret := "sk-proj-" + strings.Repeat("m9", 20)
	input := []byte("Authorization: Bearer " + secret)

	t.Run("redact_restore", func(t *testing.T) {
		p := DefaultPolicy()
		p.Action = ActionRedactRestore
		r, err := NewRedactor(p, key)
		if err != nil {
			t.Fatal(err)
		}
		out, rmap, res, err := r.Redact("u1", input)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(out, []byte(secret)) {
			t.Fatal("raw secret leaked")
		}
		if len(rmap) != 1 || res.RedactedCount != 1 || res.Blocked {
			t.Fatalf("unexpected restoreMap/result: %v %+v", rmap, res)
		}
		restored := NewStreamRestorer(rmap).RestoreBytes(out)
		if !bytes.Equal(restored, input) {
			t.Fatalf("restored = %q, want %q", restored, input)
		}
	})

	t.Run("redact_only", func(t *testing.T) {
		p := DefaultPolicy()
		p.Action = ActionRedactOnly
		r, err := NewRedactor(p, key)
		if err != nil {
			t.Fatal(err)
		}
		out, rmap, res, err := r.Redact("u1", input)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(out, []byte(secret)) || rmap != nil || res.RedactedCount != 1 || res.Blocked {
			t.Fatalf("unexpected redact_only output/result: rmap=%v res=%+v", rmap, res)
		}
	})

	t.Run("block", func(t *testing.T) {
		p := DefaultPolicy()
		p.Action = ActionBlock
		r, err := NewRedactor(p, nil)
		if err != nil {
			t.Fatal(err)
		}
		out, rmap, res, err := r.Redact("u1", input)
		if err != nil {
			t.Fatal(err)
		}
		if out != nil || rmap != nil || !res.Blocked || res.RedactedCount != 1 {
			t.Fatalf("unexpected block result: out=%v rmap=%v res=%+v", out, rmap, res)
		}
	})

	t.Run("audit", func(t *testing.T) {
		p := DefaultPolicy()
		p.Action = ActionAudit
		r, err := NewRedactor(p, nil)
		if err != nil {
			t.Fatal(err)
		}
		out, rmap, res, err := r.Redact("u1", input)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(out, input) || rmap != nil || res.Blocked || res.RedactedCount != 1 {
			t.Fatalf("unexpected audit result: rmap=%v res=%+v", rmap, res)
		}
	})
}

func TestStreamRestorerArbitraryChunkBoundaries(t *testing.T) {
	t.Parallel()

	key := testDerivedKey(t, "stream-boundary-key")
	r, err := NewRedactor(DefaultPolicy(), key)
	if err != nil {
		t.Fatal(err)
	}

	awsKey := "AKIA" + strings.Repeat("K7", 8)
	ghToken := "ghp_" + strings.Repeat("z9", 18)
	original := fmt.Sprintf("prefix <tag> <<not_a_placeholder>> %s middle <<TOLLARCH_SECRET_UNKNOWN_12345678>> %s suffix <<TOLLARCH_SECRET_TRUNC", awsKey, ghToken)

	redacted, rmap, res, err := r.Redact("u-stream", []byte(original))
	if err != nil || res.RedactedCount != 2 {
		t.Fatalf("redact failed: err=%v res=%+v", err, res)
	}

	// 1. 1-byte chunks across the entire stream (covers splits at <, <<, TOLLARCH_SECRET_, 8HEX, >, >>).
	t.Run("one_byte_chunks", func(t *testing.T) {
		sr := NewStreamRestorer(rmap)
		var rebuilt bytes.Buffer
		for i := 0; i < len(redacted); i++ {
			rebuilt.Write(sr.Process(redacted[i : i+1]))
		}
		rebuilt.Write(sr.Flush())
		if rebuilt.String() != original {
			t.Fatalf("1-byte chunk restore mismatch:\ngot:  %q\nwant: %q", rebuilt.String(), original)
		}
	})

	// 2. Targeted splits at every single boundary of the first placeholder.
	var firstPH string
	for ph := range rmap {
		if strings.Contains(ph, "AWS_ACCESS_KEY") {
			firstPH = ph
			break
		}
	}
	idx := bytes.Index(redacted, []byte(firstPH))
	if idx < 0 {
		t.Fatal("placeholder not found in redacted text")
	}
	splitOffsets := []int{
		idx + 1,                          // after "<"
		idx + 2,                          // after "<<"
		idx + len(PlaceholderPrefix),     // right after "<<TOLLARCH_SECRET_"
		idx + len(PlaceholderPrefix) + 5, // inside TYPE
		idx + len(firstPH) - 6,           // inside 8HEX
		idx + len(firstPH) - 2,           // right before ">>"
		idx + len(firstPH) - 1,           // between ">" and ">"
	}
	for _, split := range splitOffsets {
		t.Run(fmt.Sprintf("split_at_%d", split-idx), func(t *testing.T) {
			sr := NewStreamRestorer(rmap)
			var rebuilt bytes.Buffer
			rebuilt.Write(sr.Process(redacted[:split]))
			rebuilt.Write(sr.Process(redacted[split:]))
			rebuilt.Write(sr.Flush())
			if rebuilt.String() != original {
				t.Fatalf("split restore mismatch:\ngot:  %q\nwant: %q", rebuilt.String(), original)
			}
		})
	}

	// 3. Zero buffering delay for normal chunks without '<'.
	t.Run("zero_delay_passthrough", func(t *testing.T) {
		sr := NewStreamRestorer(rmap)
		plain := []byte(`data: {"choices":[{"delta":{"content":"hello world"}}]}\n\n`)
		got := sr.Process(plain)
		if !bytes.Equal(got, plain) {
			t.Fatalf("plain chunk was buffered or altered: got %q", got)
		}
		if tail := sr.Flush(); len(tail) != 0 {
			t.Fatalf("unexpected buffered tail after plain chunk: %q", tail)
		}
	})

	// 4. Bounded buffer against malicious unclosed prefix.
	t.Run("bounded_unclosed_prefix", func(t *testing.T) {
		sr := NewStreamRestorer(rmap)
		malicious := append([]byte(PlaceholderPrefix), bytes.Repeat([]byte("A"), 4096)...)
		out := sr.Process(malicious)
		if len(out) == 0 {
			t.Fatal("expected malicious unclosed prefix to flush once maxKeyLen exceeded")
		}
		out = append(out, sr.Flush()...)
		if !bytes.Equal(out, malicious) {
			t.Fatal("bytes lost during bounded unclosed prefix flush")
		}
	})
}

func TestJSONRedactionAndSSEJSONStringSafeRestoration(t *testing.T) {
	t.Parallel()

	key := testDerivedKey(t, "json-pem-key")
	r, err := NewRedactor(DefaultPolicy(), key)
	if err != nil {
		t.Fatal(err)
	}

	pemKey := "-----BEGIN RSA PRIVATE KEY-----\nline1 \"quoted\" \\backslash\tindented\n-----END RSA PRIVATE KEY-----"
	awsKey := "AKIA" + strings.Repeat("Z8", 8)

	reqPayload := map[string]any{
		"model": "gpt-4o",
		"messages": []map[string]any{
			{
				"role":    "user",
				"content": "Deploy with:\n" + pemKey + "\nand AWS=" + awsKey,
			},
			{
				"role":    "assistant",
				"content": `{"tool_secret":"` + awsKey + `"}`,
			},
		},
	}
	rawReq, err := json.Marshal(reqPayload)
	if err != nil {
		t.Fatal(err)
	}

	redactedReq, rmap, res, err := r.RedactJSON("principal-dev", rawReq)
	if err != nil {
		t.Fatalf("RedactJSON failed: %v", err)
	}
	if !json.Valid(redactedReq) {
		t.Fatalf("redacted request is invalid JSON: %s", redactedReq)
	}
	if bytes.Contains(redactedReq, []byte("BEGIN RSA PRIVATE KEY")) || bytes.Contains(redactedReq, []byte(awsKey)) {
		t.Fatalf("raw secret remained in redacted JSON: %s", redactedReq)
	}
	// Placeholders must not be HTML-escaped (\u003c).
	if bytes.Contains(redactedReq, []byte(`\u003c`)) {
		t.Fatalf("placeholder was HTML-escaped in redacted JSON: %s", redactedReq)
	}
	if res.RedactedCount != 3 {
		t.Fatalf("RedactedCount = %d, want 3", res.RedactedCount)
	}

	var pemPH, awsPH string
	for ph, raw := range rmap {
		if raw == pemKey {
			pemPH = ph
		}
		if raw == awsKey {
			awsPH = ph
		}
	}
	if pemPH == "" || awsPH == "" {
		t.Fatalf("missing expected entries in restoreMap: %v", rmap)
	}

	// Simulate an OpenAI SSE delta.content stream where the model echoes both placeholders,
	// split across arbitrary SSE JSON chunks.
	sseEvent := fmt.Sprintf("data: {\"choices\":[{\"delta\":{\"content\":\"Key:\\n%s\\nAWS=%s\"}}]}\n\n", pemPH, awsPH)
	sr := NewStreamRestorer(rmap, WithJSONStringSafe(true))
	var restoredSSE bytes.Buffer
	// Split right inside the PEM placeholder across 3 chunks.
	cut1 := strings.Index(sseEvent, pemPH) + 12
	cut2 := strings.Index(sseEvent, awsPH) + len(awsPH) - 1
	restoredSSE.Write(sr.Process([]byte(sseEvent[:cut1])))
	restoredSSE.Write(sr.Process([]byte(sseEvent[cut1:cut2])))
	restoredSSE.Write(sr.Process([]byte(sseEvent[cut2:])))
	restoredSSE.Write(sr.Flush())

	line := strings.TrimPrefix(strings.TrimSpace(restoredSSE.String()), "data: ")
	var parsed struct {
		Choices []struct {
			Delta struct {
				Content string `json:"content"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if err := json.Unmarshal([]byte(line), &parsed); err != nil {
		t.Fatalf("restored SSE JSON is invalid: %v\npayload: %s", err, line)
	}
	wantContent := "Key:\n" + pemKey + "\nAWS=" + awsKey
	if len(parsed.Choices) != 1 || parsed.Choices[0].Delta.Content != wantContent {
		t.Fatalf("restored SSE content mismatch:\ngot:  %q\nwant: %q", parsed.Choices[0].Delta.Content, wantContent)
	}

	// Invalid JSON must return ErrInvalidJSON.
	if _, _, _, err := r.RedactJSON("principal-dev", []byte(`{"broken":`)); !errors.Is(err, ErrInvalidJSON) {
		t.Fatalf("invalid JSON err = %v, want ErrInvalidJSON", err)
	}
}

func TestPIIRulesAndCustomRE2AndPluggableDetector(t *testing.T) {
	t.Parallel()

	key := testDerivedKey(t, "pii-custom-key")

	// PII disabled by default.
	rDefault, err := NewRedactor(DefaultPolicy(), key)
	if err != nil {
		t.Fatal(err)
	}
	validCNID := "11000020000229018X"
	invalidCNID := "110000200002290189"
	validCard := "4" + strings.Repeat("1", 15)
	invalidCard := "4" + strings.Repeat("1", 14) + "2"
	validPhone := "13912345678"
	longDigits := "991391234567800"
	validEmail := "alice.dev@example.invalid"

	sample := strings.Join([]string{validCNID, validCard, validPhone, validEmail}, " ")
	if _, _, res, err := rDefault.Redact("u1", []byte(sample)); err != nil || res.RedactedCount != 0 {
		t.Fatalf("PII should be disabled by default, got err=%v res=%+v", err, res)
	}

	// Enable PII + custom RE2.
	p := DefaultPolicy()
	p.EnablePII = true
	p.CustomPatterns = []string{`INTERNAL_TOKEN_[A-Z0-9]{8}`}
	rPII, err := NewRedactor(p, key)
	if err != nil {
		t.Fatal(err)
	}

	allValid := strings.Join([]string{validCNID, validCard, validPhone, validEmail, "INTERNAL_TOKEN_ABCD1234"}, " | ")
	redacted, rmap, res, err := rPII.Redact("u1", []byte(allValid))
	if err != nil {
		t.Fatal(err)
	}
	wantCats := []string{"BANK_CARD", "CN_ID", "CN_PHONE", "CUSTOM", "EMAIL"}
	if res.RedactedCount != 5 || !slices.Equal(res.RuleCategories, wantCats) {
		t.Fatalf("PII+custom result = %+v, want count=5 cats=%v", res, wantCats)
	}
	if restored := NewStreamRestorer(rmap).RestoreString(string(redacted)); restored != allValid {
		t.Fatalf("PII+custom restore mismatch:\ngot:  %q\nwant: %q", restored, allValid)
	}

	// Invalid check digits and boundary near-misses must not match.
	negatives := []string{invalidCNID, invalidCard, longDigits, "user@localhost", "12312345678"}
	for _, neg := range negatives {
		if _, _, res, err := rPII.Redact("u1", []byte(neg)); err != nil || res.RedactedCount != 0 {
			t.Errorf("false positive on %q: err=%v res=%+v", neg, err, res)
		}
	}

	// Pluggable semantic detector with MinScore threshold.
	stub := stubDetector{
		spans: []Span{
			{Start: 0, End: 5, Category: "SEMANTIC_LOW", Score: 0.45, Source: "semantic"},
			{Start: 6, End: 12, Category: "SEMANTIC_HIGH", Score: 0.92, Source: "semantic"},
		},
	}
	pSem := DefaultPolicy()
	pSem.EnableSecrets = false
	pSem.MinScore = 0.80
	rSem, err := NewRedactor(pSem, key, stub)
	if err != nil {
		t.Fatal(err)
	}
	out, rmap, res, err := rSem.Redact("u1", []byte("hello secret world"))
	if err != nil {
		t.Fatal(err)
	}
	if res.RedactedCount != 1 || !slices.Equal(res.RuleCategories, []string{"SEMANTIC_HIGH"}) {
		t.Fatalf("semantic detector result = %+v, want 1 SEMANTIC_HIGH", res)
	}
	if !bytes.HasPrefix(out, []byte("hello ")) || bytes.Contains(out, []byte("secret")) {
		t.Fatalf("unexpected semantic redacted output: %q", out)
	}
	if got := NewStreamRestorer(rmap).RestoreString(string(out)); got != "hello secret world" {
		t.Fatalf("semantic restore = %q", got)
	}
}

type stubDetector struct{ spans []Span }

func (s stubDetector) Name() string           { return "stub-semantic" }
func (s stubDetector) Detect(_ string) []Span { return append([]Span(nil), s.spans...) }

func TestRedactorConcurrencyRaceSafe(t *testing.T) {
	t.Parallel()

	p := DefaultPolicy()
	p.EnablePII = true
	p.CustomPatterns = []string{`CORP-[0-9]{6}`}
	r, err := NewRedactor(p, testDerivedKey(t, "race-key"))
	if err != nil {
		t.Fatal(err)
	}

	payload := []byte(`{"text":"key AKIA` + strings.Repeat("Q1", 8) + ` id CORP-123456 email a@example.invalid"}`)
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			principal := fmt.Sprintf("member-%d", id%4)
			for i := 0; i < 20; i++ {
				redacted, rmap, res, err := r.RedactJSON(principal, payload)
				if err != nil || res.RedactedCount != 3 || !json.Valid(redacted) {
					t.Errorf("goroutine %d iter %d failed: err=%v res=%+v", id, i, err, res)
					return
				}
				restored := NewStreamRestorer(rmap, WithJSONStringSafe(true)).RestoreBytes(redacted)
				if !bytes.Equal(restored, payload) {
					t.Errorf("goroutine %d iter %d restore mismatch", id, i)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestRedactJSON32KiBPerformanceBudget(t *testing.T) {
	r, err := NewRedactor(DefaultPolicy(), testDerivedKey(t, "perf-key"))
	if err != nil {
		t.Fatal(err)
	}
	chunk := strings.Repeat("normal assistant conversation text v2.0 https://example.invalid/doc ", 490)
	body, err := json.Marshal(map[string]any{
		"model": "claude-sonnet-4",
		"messages": []map[string]string{
			{"role": "user", "content": chunk + " ghp_" + strings.Repeat("g1", 18)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(body) < 32<<10 {
		t.Fatalf("expected ~32KiB payload, got %d bytes", len(body))
	}

	const runs = 25
	durations := make([]time.Duration, runs)
	for i := 0; i < runs; i++ {
		start := time.Now()
		_, _, res, err := r.RedactJSON("perf-user", body)
		durations[i] = time.Since(start)
		if err != nil || res.RedactedCount != 1 {
			t.Fatalf("perf run failed: err=%v res=%+v", err, res)
		}
	}
	slices.Sort(durations)
	median := durations[runs/2]
	t.Logf("32KiB RedactJSON median latency: %v (payload=%d bytes)", median, len(body))
	budget := 5 * time.Millisecond
	if raceEnabled {
		budget *= 10
	}
	if median >= budget {
		t.Fatalf("32KiB RedactJSON median latency too high: %v (budget %v)", median, budget)
	}
}

func BenchmarkRedactJSON32KiB(b *testing.B) {
	r, err := NewRedactor(DefaultPolicy(), func() []byte {
		k, _ := DeriveGuardrailKey([]byte("bench-sealing-key-32bytes-fixture"))
		return k
	}())
	if err != nil {
		b.Fatal(err)
	}
	chunk := strings.Repeat("normal assistant conversation text v2.0 https://example.invalid/doc ", 490)
	body, err := json.Marshal(map[string]any{
		"model": "claude-sonnet-4",
		"messages": []map[string]string{
			{"role": "user", "content": chunk + " ghp_" + strings.Repeat("g1", 18)},
		},
	})
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		_, _, res, err := r.RedactJSON("bench-user", body)
		if err != nil || res.RedactedCount != 1 {
			b.Fatal("unexpected benchmark result")
		}
	}
}
