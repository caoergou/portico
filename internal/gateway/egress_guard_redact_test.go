package gateway

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/guardrails"
)

func testSealingKey() []byte {
	return []byte("tollarch-test-sealing-key-32bytes!")
}

// writeInPieces sends data through the writer that puts redacted values back, in
// pieces of size bytes, and returns what the client receives.
func writeInPieces(t *testing.T, data []byte, restoreMap guardrails.RestoreMap, size int) string {
	t.Helper()
	held := maps.Clone(restoreMap)
	rec := httptest.NewRecorder()
	w := NewEgressRestoreWriter(rec, held)
	for piece := range slices.Chunk(data, size) {
		if n, err := w.Write(piece); err != nil || n != len(piece) {
			t.Fatalf("pieces of %d bytes: wrote %d, %v", size, n, err)
		}
		w.Flush()
	}
	if err := w.Close(); err != nil {
		t.Fatalf("pieces of %d bytes: close: %v", size, err)
	}
	if len(held) != 0 {
		t.Fatalf("pieces of %d bytes: %d values stay in memory after the end", size, len(held))
	}
	return rec.Body.String()
}

func TestEgressGuardAllModes(t *testing.T) {
	awsKey := "AKIA" + strings.Repeat("M", 16)
	ghToken := "ghp_" + strings.Repeat("Z", 36)
	reqJSON := []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"use ` + awsKey + ` and ` + ghToken + `"}]}`)

	t.Run("redact_restore", func(t *testing.T) {
		policy := guardrails.DefaultPolicy()
		policy.Action = guardrails.ActionRedactRestore
		g, err := NewEgressGuard(policy, testSealingKey())
		if err != nil {
			t.Fatalf("NewEgressGuard: %v", err)
		}

		out, rm, res, blocked, err := g.GuardOutboundJSON("tenant-a", reqJSON, false)
		if err != nil {
			t.Fatalf("GuardOutboundJSON: %v", err)
		}
		defer ClearRestoreMap(&rm)

		if blocked || res.Blocked {
			t.Fatal("expected request not to be blocked")
		}
		if res.Action != guardrails.ActionRedactRestore || res.RedactedCount != 2 {
			t.Fatalf("unexpected result: %+v", res)
		}
		if !slices.Equal(res.RuleCategories, []string{"AWS_ACCESS_KEY", "GITHUB_TOKEN"}) {
			t.Fatalf("unexpected categories: %v", res.RuleCategories)
		}
		if !json.Valid(out) {
			t.Fatalf("redacted output is not valid JSON: %s", out)
		}
		if bytes.Contains(out, []byte(awsKey)) || bytes.Contains(out, []byte(ghToken)) {
			t.Fatalf("raw secret leaked into outbound JSON: %s", out)
		}
		if !bytes.Contains(out, []byte(guardrails.PlaceholderPrefix)) {
			t.Fatalf("expected deterministic placeholder in outbound JSON: %s", out)
		}
		if len(rm) != 2 {
			t.Fatalf("expected 2 entries in RestoreMap, got %d", len(rm))
		}
	})

	t.Run("redact_only", func(t *testing.T) {
		policy := guardrails.DefaultPolicy()
		policy.Action = guardrails.ActionRedactOnly
		g, err := NewEgressGuard(policy, testSealingKey())
		if err != nil {
			t.Fatalf("NewEgressGuard: %v", err)
		}

		out, rm, res, blocked, err := g.GuardOutboundJSON("tenant-a", reqJSON, false)
		if err != nil {
			t.Fatalf("GuardOutboundJSON: %v", err)
		}
		if blocked || res.Blocked {
			t.Fatal("expected request not to be blocked")
		}
		if rm != nil {
			t.Fatalf("expected nil RestoreMap in redact_only mode, got %v", rm)
		}
		if res.Action != guardrails.ActionRedactOnly || res.RedactedCount != 2 {
			t.Fatalf("unexpected result: %+v", res)
		}
		if !json.Valid(out) || bytes.Contains(out, []byte(awsKey)) || bytes.Contains(out, []byte(ghToken)) {
			t.Fatalf("invalid or leaking redact_only output: %s", out)
		}
	})

	t.Run("audit", func(t *testing.T) {
		policy := guardrails.DefaultPolicy()
		policy.Action = guardrails.ActionAudit
		// Audit mode does not require a sealing key.
		g, err := NewEgressGuard(policy, nil)
		if err != nil {
			t.Fatalf("NewEgressGuard: %v", err)
		}

		out, rm, res, blocked, err := g.GuardOutboundJSON("tenant-a", reqJSON, false)
		if err != nil {
			t.Fatalf("GuardOutboundJSON: %v", err)
		}
		if blocked || res.Blocked {
			t.Fatal("expected request not to be blocked in audit mode")
		}
		if rm != nil {
			t.Fatalf("expected nil RestoreMap in audit mode, got %v", rm)
		}
		if !bytes.Equal(out, reqJSON) {
			t.Fatal("audit mode must forward payload untouched")
		}
		if res.Action != guardrails.ActionAudit || res.RedactedCount != 2 {
			t.Fatalf("unexpected audit result: %+v", res)
		}
	})

	t.Run("block", func(t *testing.T) {
		policy := guardrails.DefaultPolicy()
		policy.Action = guardrails.ActionBlock
		// Block mode does not require a sealing key.
		g, err := NewEgressGuard(policy, nil)
		if err != nil {
			t.Fatalf("NewEgressGuard: %v", err)
		}

		out, rm, res, blocked, err := g.GuardOutboundJSON("tenant-a", reqJSON, false)
		if err != nil {
			t.Fatalf("GuardOutboundJSON: %v", err)
		}
		if !blocked || !res.Blocked {
			t.Fatal("expected request to be blocked")
		}
		if out != nil || rm != nil {
			t.Fatal("blocked request must return nil payload and nil RestoreMap")
		}
		if res.Action != guardrails.ActionBlock || res.RedactedCount != 2 {
			t.Fatalf("unexpected block result: %+v", res)
		}
	})

	t.Run("private_channel_exemption", func(t *testing.T) {
		policy := guardrails.DefaultPolicy()
		policy.Action = guardrails.ActionBlock
		policy.ExemptPrivateChannel = true
		g, err := NewEgressGuard(policy, nil)
		if err != nil {
			t.Fatalf("NewEgressGuard: %v", err)
		}

		out, rm, res, blocked, err := g.GuardOutboundJSON("tenant-a", reqJSON, true)
		if err != nil {
			t.Fatalf("GuardOutboundJSON: %v", err)
		}
		if blocked || rm != nil || res.RedactedCount != 0 || !bytes.Equal(out, reqJSON) {
			t.Fatalf("expected private channel to be exempted, got blocked=%v count=%d", blocked, res.RedactedCount)
		}

		// When exemption is disabled, private channels are still guarded.
		policy.ExemptPrivateChannel = false
		g2, err := NewEgressGuard(policy, nil)
		if err != nil {
			t.Fatalf("NewEgressGuard: %v", err)
		}
		_, _, _, blocked, err = g2.GuardOutboundJSON("tenant-a", reqJSON, true)
		if err != nil || !blocked {
			t.Fatalf("expected non-exempt private channel to be blocked, blocked=%v err=%v", blocked, err)
		}
	})

	t.Run("key_validation_and_invalid_json", func(t *testing.T) {
		for _, act := range []guardrails.Action{guardrails.ActionRedactRestore, guardrails.ActionRedactOnly} {
			p := guardrails.DefaultPolicy()
			p.Action = act
			if _, err := NewEgressGuard(p, nil); err != guardrails.ErrInvalidGuardrailKey {
				t.Fatalf("action %s with nil key: want ErrInvalidGuardrailKey, got %v", act, err)
			}
			if _, err := NewEgressGuard(p, make([]byte, 32)); err != guardrails.ErrInvalidGuardrailKey {
				t.Fatalf("action %s with zero key: want ErrInvalidGuardrailKey, got %v", act, err)
			}
		}

		g, err := NewEgressGuard(guardrails.DefaultPolicy(), testSealingKey())
		if err != nil {
			t.Fatalf("NewEgressGuard: %v", err)
		}
		if _, _, _, _, err := g.GuardOutboundJSON("tenant-a", []byte(`{"broken":`), false); err != guardrails.ErrInvalidJSON {
			t.Fatalf("want ErrInvalidJSON, got %v", err)
		}
	})
}

func TestEgressGuardSSEStreamRestore(t *testing.T) {
	pemSecret := "-----BEGIN PRIVATE KEY-----\nline1=\"quoted\"\nline2=\\escaped\\\n-----END PRIVATE KEY-----"
	awsKey := "AKIA" + strings.Repeat("K", 16)

	reqObj := map[string]any{
		"model": "gpt-4o",
		"messages": []any{
			map[string]any{
				"role":    "user",
				"content": "Deploy key:\n" + pemSecret + "\nAWS=" + awsKey,
			},
		},
	}
	reqBytes, err := json.Marshal(reqObj)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}

	g, err := NewEgressGuard(guardrails.DefaultPolicy(), testSealingKey())
	if err != nil {
		t.Fatalf("NewEgressGuard: %v", err)
	}

	outJSON, restoreMap, res, blocked, err := g.GuardOutboundJSON("tenant-stream", reqBytes, false)
	if err != nil || blocked || res.RedactedCount != 2 {
		t.Fatalf("GuardOutboundJSON failed: blocked=%v res=%+v err=%v", blocked, res, err)
	}
	if bytes.Contains(outJSON, []byte("BEGIN PRIVATE KEY")) || bytes.Contains(outJSON, []byte(awsKey)) {
		t.Fatal("raw secret leaked into outbound JSON")
	}

	var pemPlaceholder, awsPlaceholder string
	for ph, raw := range restoreMap {
		switch raw {
		case pemSecret:
			pemPlaceholder = ph
		case awsKey:
			awsPlaceholder = ph
		}
	}
	if pemPlaceholder == "" || awsPlaceholder == "" {
		t.Fatalf("missing expected placeholders in restoreMap: %v", restoreMap)
	}

	// Build an SSE stream whose JSON string fields carry both placeholders.
	sseStream := strings.Join([]string{
		`data: {"choices":[{"delta":{"content":"Here is your PEM:\n` + pemPlaceholder + `"}}]}`,
		``,
		`data: {"choices":[{"delta":{"content":"And AWS key: ` + awsPlaceholder + `"}}]}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")

	verifySSE := func(t *testing.T, restored string) {
		t.Helper()
		var contents []string
		for _, line := range strings.Split(restored, "\n") {
			if !strings.HasPrefix(line, "data: ") || line == "data: [DONE]" {
				continue
			}
			payload := strings.TrimPrefix(line, "data: ")
			var chunk struct {
				Choices []struct {
					Delta struct {
						Content string `json:"content"`
					} `json:"delta"`
				} `json:"choices"`
			}
			if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
				t.Fatalf("restored SSE chunk is not valid JSON: %v\npayload=%s", err, payload)
			}
			if len(chunk.Choices) != 1 {
				t.Fatalf("unexpected choices count: %+v", chunk)
			}
			contents = append(contents, chunk.Choices[0].Delta.Content)
		}
		if len(contents) != 2 {
			t.Fatalf("expected 2 SSE data frames, got %d", len(contents))
		}
		if contents[0] != "Here is your PEM:\n"+pemSecret {
			t.Fatalf("PEM content mismatch:\ngot:  %q\nwant: %q", contents[0], "Here is your PEM:\n"+pemSecret)
		}
		if contents[1] != "And AWS key: "+awsKey {
			t.Fatalf("AWS content mismatch:\ngot:  %q\nwant: %q", contents[1], "And AWS key: "+awsKey)
		}
	}

	// Each size cuts at other places, also inside "<<TOLLARCH_SECRET_" and ">>".
	for _, size := range []int{1, 3, 5, 7, 17, 64, len(sseStream)} {
		verifySSE(t, writeInPieces(t, []byte(sseStream), restoreMap, size))
	}

	// Test non-streaming JSON body restoration with JSON-string-safe escaping.
	nonStreamBody := []byte(`{"id":"cmpl-1","content":"` + pemPlaceholder + `"}`)
	restoredBody := RestoreResponseBody(nonStreamBody, restoreMap, true)
	var decoded struct {
		ID      string `json:"id"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(restoredBody, &decoded); err != nil {
		t.Fatalf("non-streaming restored body is invalid JSON: %v\nbody=%s", err, restoredBody)
	}
	if decoded.Content != pemSecret {
		t.Fatalf("non-streaming PEM mismatch:\ngot:  %q\nwant: %q", decoded.Content, pemSecret)
	}

	// Clean up original map and verify passthrough when restoreMap is empty.
	ClearRestoreMap(&restoreMap)
	if restoreMap != nil {
		t.Fatal("expected restoreMap to be nil after ClearRestoreMap")
	}
	if got := writeInPieces(t, []byte("plain chunk"), nil, 4); got != "plain chunk" {
		t.Fatalf("without a value to put back: %q", got)
	}
}

func TestEgressGuardPromptCacheAndTenantIsolation(t *testing.T) {
	awsKey := "AKIA" + strings.Repeat("P", 16)
	payload := []byte(`{"model":"claude-3-7-sonnet","messages":[{"role":"user","content":"secret=` + awsKey + `"}]}`)

	// Create two independent EgressGuard instances from the same sealing key
	// (simulating stateless K8s multi-replica pods).
	g1, err := NewEgressGuard(guardrails.DefaultPolicy(), testSealingKey())
	if err != nil {
		t.Fatalf("NewEgressGuard g1: %v", err)
	}
	g2, err := NewEgressGuard(guardrails.DefaultPolicy(), testSealingKey())
	if err != nil {
		t.Fatalf("NewEgressGuard g2: %v", err)
	}

	var firstOut []byte
	var firstPlaceholder string
	for round := range 5 {
		guard := g1
		if round%2 == 1 {
			guard = g2
		}
		out, rm, res, blocked, err := guard.GuardOutboundJSON("tenant-alpha", payload, false)
		if err != nil || blocked || res.RedactedCount != 1 {
			t.Fatalf("round %d failed: blocked=%v res=%+v err=%v", round, blocked, res, err)
		}
		var ph string
		for k := range rm {
			ph = k
		}
		ClearRestoreMap(&rm)

		if round == 0 {
			firstOut = out
			firstPlaceholder = ph
			continue
		}
		if !bytes.Equal(out, firstOut) {
			t.Fatalf("round %d broke Prompt Cache determinism:\ngot:  %s\nwant: %s", round, out, firstOut)
		}
		if ph != firstPlaceholder {
			t.Fatalf("round %d placeholder drift: got %q, want %q", round, ph, firstPlaceholder)
		}
	}

	// Different tenant must receive a distinct placeholder for the exact same secret.
	otherOut, otherRM, res, blocked, err := g1.GuardOutboundJSON("tenant-beta", payload, false)
	if err != nil || blocked || res.RedactedCount != 1 {
		t.Fatalf("tenant-beta failed: blocked=%v res=%+v err=%v", blocked, res, err)
	}
	var otherPlaceholder string
	for k := range otherRM {
		otherPlaceholder = k
	}
	ClearRestoreMap(&otherRM)

	if otherPlaceholder == firstPlaceholder || bytes.Equal(otherOut, firstOut) {
		t.Fatalf("tenant isolation violated: tenant-alpha=%q tenant-beta=%q", firstPlaceholder, otherPlaceholder)
	}
}

func TestEgressGuardClearRestoreMap(t *testing.T) {
	// Safe on nil pointer and nil map.
	ClearRestoreMap(nil)
	var empty guardrails.RestoreMap
	ClearRestoreMap(&empty)

	rm := guardrails.RestoreMap{
		"<<TOLLARCH_SECRET_AWS_ACCESS_KEY_12345678>>": "AKIA" + strings.Repeat("C", 16),
	}
	alias := rm
	ClearRestoreMap(&rm)
	if rm != nil {
		t.Fatal("expected RestoreMap variable to be set to nil")
	}
	if len(alias) != 0 {
		t.Fatalf("expected underlying map entries to be cleared, got len=%d", len(alias))
	}
}

func TestEgressGuardAuditZeroPlaintext(t *testing.T) {
	customToken := "CORP-SECRET-99887766"
	awsKey := "AKIA" + strings.Repeat("A", 16)

	policy := guardrails.DefaultPolicy()
	policy.CustomPatterns = []string{`CORP-SECRET-[0-9]{8}`}
	g, err := NewEgressGuard(policy, testSealingKey())
	if err != nil {
		t.Fatalf("NewEgressGuard: %v", err)
	}

	payload := []byte(`{"messages":[{"role":"user","content":"` + awsKey + ` ` + customToken + `"}]}`)
	_, rm, res, blocked, err := g.GuardOutboundJSON("tenant-audit", payload, false)
	if err != nil || blocked {
		t.Fatalf("GuardOutboundJSON: blocked=%v err=%v", blocked, err)
	}
	defer ClearRestoreMap(&rm)

	meta := BuildGuardrailAuditMeta(res)
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		t.Fatalf("json.Marshal(meta): %v", err)
	}

	hdr := make(http.Header)
	ApplyGuardrailHeaders(hdr, res)
	if hdr.Get(GuardrailActionHeader) != string(guardrails.ActionRedactRestore) {
		t.Fatalf("unexpected action header: %q", hdr.Get(GuardrailActionHeader))
	}
	if hdr.Get(GuardrailRedactedCountHeader) != "2" {
		t.Fatalf("unexpected count header: %q", hdr.Get(GuardrailRedactedCountHeader))
	}

	// Verify neither serialized audit metadata nor HTTP headers contain raw secrets,
	// placeholders, or custom regex text.
	combined := string(metaJSON) + "\n" + hdr.Get(GuardrailActionHeader) + "\n" + hdr.Get(GuardrailRedactedCountHeader)
	for _, forbidden := range []string{awsKey, customToken, "CORP-SECRET", guardrails.PlaceholderPrefix} {
		if strings.Contains(combined, forbidden) {
			t.Fatalf("audit metadata or headers leaked %q: %s", forbidden, combined)
		}
	}

	// Mutating audit meta slice must not mutate original RedactResult.
	meta.RuleCategories[0] = "MUTATED"
	if res.RuleCategories[0] == "MUTATED" {
		t.Fatal("BuildGuardrailAuditMeta did not copy RuleCategories")
	}
}

func TestEgressGuardDryRunSandbox(t *testing.T) {
	awsKey := "AKIA" + strings.Repeat("D", 16)
	sampleText := []byte("sandbox test key=" + awsKey)
	sampleJSON := []byte(`{"messages":[{"role":"user","content":"sandbox key=` + awsKey + `"}]}`)

	// Production guard to prove sandbox placeholders never share production key material.
	prodGuard, err := NewEgressGuard(guardrails.DefaultPolicy(), testSealingKey())
	if err != nil {
		t.Fatalf("NewEgressGuard: %v", err)
	}
	prodOut, prodRM, _, _, err := prodGuard.GuardOutboundJSON("tenant-sandbox", sampleJSON, false)
	if err != nil {
		t.Fatalf("prod GuardOutboundJSON: %v", err)
	}
	ClearRestoreMap(&prodRM)

	// 1. JSON dry-run in redact_restore mode.
	dryJSON, err := DryRunEgressGuard(guardrails.DefaultPolicy(), "tenant-sandbox", sampleJSON, true)
	if err != nil {
		t.Fatalf("DryRunEgressGuard JSON: %v", err)
	}
	if dryJSON.Blocked || dryJSON.RedactedCount != 1 || !slices.Equal(dryJSON.RuleCategories, []string{"AWS_ACCESS_KEY"}) {
		t.Fatalf("unexpected dry-run JSON result: %+v", dryJSON)
	}
	if !json.Valid([]byte(dryJSON.Preview)) {
		t.Fatalf("dry-run JSON preview is invalid JSON: %s", dryJSON.Preview)
	}
	if strings.Contains(dryJSON.Preview, awsKey) || !strings.Contains(dryJSON.Preview, guardrails.PlaceholderPrefix) {
		t.Fatalf("dry-run preview did not redact secret: %s", dryJSON.Preview)
	}
	if dryJSON.Preview == string(prodOut) {
		t.Fatal("dry-run sandbox must not derive the same placeholder as the production sealing key")
	}

	// 2. Plain-text dry-run in block mode.
	blockPolicy := guardrails.DefaultPolicy()
	blockPolicy.Action = guardrails.ActionBlock
	dryBlock, err := DryRunEgressGuard(blockPolicy, "tenant-sandbox", sampleText, false)
	if err != nil {
		t.Fatalf("DryRunEgressGuard block: %v", err)
	}
	if !dryBlock.Blocked || dryBlock.Preview != "" || dryBlock.RedactedCount != 1 {
		t.Fatalf("unexpected dry-run block result: %+v", dryBlock)
	}

	// 3. Plain-text dry-run in audit mode.
	auditPolicy := guardrails.DefaultPolicy()
	auditPolicy.Action = guardrails.ActionAudit
	dryAudit, err := DryRunEgressGuard(auditPolicy, "tenant-sandbox", sampleText, false)
	if err != nil {
		t.Fatalf("DryRunEgressGuard audit: %v", err)
	}
	if dryAudit.Blocked || dryAudit.Preview != string(sampleText) || dryAudit.RedactedCount != 1 {
		t.Fatalf("unexpected dry-run audit result: %+v", dryAudit)
	}

	// 4. Invalid custom regex must fail without echoing the raw pattern.
	badPolicy := guardrails.DefaultPolicy()
	badPolicy.CustomPatterns = []string{"[unclosed-secret-pattern"}
	if _, err := DryRunEgressGuard(badPolicy, "tenant-sandbox", sampleText, false); err != guardrails.ErrInvalidPattern {
		t.Fatalf("want ErrInvalidPattern, got %v", err)
	} else if strings.Contains(err.Error(), "unclosed-secret-pattern") {
		t.Fatalf("error message leaked raw pattern: %v", err)
	}
}

func TestEgressGuard_SmallWritesAndHKDFDerivation(t *testing.T) {
	sealingKey := []byte("0123456789abcdef0123456789abcdef")
	pol := guardrails.Policy{Action: guardrails.ActionRedactRestore, EnableSecrets: true}

	gHKDF, err := NewEgressGuard(pol, sealingKey)
	if err != nil {
		t.Fatalf("NewEgressGuard: %v", err)
	}
	derived, err := guardrails.DeriveGuardrailKey(sealingKey)
	if err != nil {
		t.Fatalf("DeriveGuardrailKey: %v", err)
	}
	gExplicit, err := NewEgressGuardWithDerivedKey(pol, derived)
	if err != nil {
		t.Fatalf("NewEgressGuardWithDerivedKey: %v", err)
	}
	gRaw, err := NewEgressGuardWithDerivedKey(pol, sealingKey)
	if err != nil {
		t.Fatalf("NewEgressGuardWithDerivedKey raw: %v", err)
	}

	pemSecret := "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7\n-----END PRIVATE KEY-----"
	payload, _ := json.Marshal(map[string]string{"content": pemSecret})

	outHKDF, rmap, _, _, err := gHKDF.GuardOutboundJSON("tenant-a", payload, false)
	if err != nil {
		t.Fatalf("GuardOutboundJSON HKDF: %v", err)
	}
	outExplicit, _, _, _, err := gExplicit.GuardOutboundJSON("tenant-a", payload, false)
	if err != nil {
		t.Fatalf("GuardOutboundJSON explicit: %v", err)
	}
	outRaw, _, _, _, err := gRaw.GuardOutboundJSON("tenant-a", payload, false)
	if err != nil {
		t.Fatalf("GuardOutboundJSON raw: %v", err)
	}
	if !bytes.Equal(outHKDF, outExplicit) {
		t.Fatalf("NewEgressGuard output did not match DeriveGuardrailKey output")
	}
	if bytes.Equal(outHKDF, outRaw) {
		t.Fatalf("NewEgressGuard bypassed HKDF domain separation")
	}

	// The value is much longer than each piece and than its placeholder.
	if got := writeInPieces(t, outHKDF, rmap, 8); got != string(payload) {
		t.Fatalf("cut off or damaged:\ngot:  %s\nwant: %s", got, payload)
	}
}

// What is still held back at the end goes out: a whole answer in one piece, a
// stream without its last line break, an answer that is too short to tell what it
// is, and the start of a placeholder that never ends.
func TestEgressGuard_NothingIsLostAtTheEnd(t *testing.T) {
	sealingKey := []byte("0123456789abcdef0123456789abcdef")
	g, err := NewEgressGuard(guardrails.Policy{Action: guardrails.ActionRedactRestore, EnableSecrets: true}, sealingKey)
	if err != nil {
		t.Fatalf("NewEgressGuard: %v", err)
	}
	pemSecret := "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7\n-----END PRIVATE KEY-----"
	payload, _ := json.Marshal(map[string]string{"content": pemSecret})
	out, rmap, _, _, err := g.GuardOutboundJSON("tenant-a", payload, false)
	if err != nil {
		t.Fatalf("GuardOutboundJSON: %v", err)
	}
	content := func(body string) string {
		t.Helper()
		var got struct{ Content string }
		if err := json.Unmarshal([]byte(strings.TrimPrefix(body, "data: ")), &got); err != nil {
			t.Fatalf("%v: %s", err, body)
		}
		return got.Content
	}
	for _, size := range []int{8, len(out) + 6} {
		if got := writeInPieces(t, out, rmap, size); got != string(payload) {
			t.Errorf("pieces of %d bytes:\ngot:  %s\nwant: %s", size, got, payload)
		}
		if got := writeInPieces(t, append([]byte("data: "), out...), rmap, size); content(got) != pemSecret {
			t.Errorf("last line of a stream in pieces of %d bytes: %s", size, got)
		}
		for _, cut := range []string{`{"content":"<<TOLLARCH_SEC`, `data: {"content":"<<TOLLARCH_SEC`, "OK"} {
			if got := writeInPieces(t, []byte(cut), rmap, size); got != cut {
				t.Errorf("%q in pieces of %d bytes: %q", cut, size, got)
			}
		}
	}
}
