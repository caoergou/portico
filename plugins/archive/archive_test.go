package archive

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type failingSink struct {
	err   error
	calls int
}

func (f *failingSink) Write(_ context.Context, _ Record) error {
	f.calls++
	return f.err
}

type recordingSink struct {
	records []Record
}

func (s *recordingSink) Write(_ context.Context, r Record) error {
	s.records = append(s.records, r)
	return nil
}

func TestOffByDefaultIsNoOp(t *testing.T) {
	sink := &recordingSink{}
	p := NewPlugin(Config{
		Sink: sink,
		Rules: []ScopeRule{
			{Group: "research", Tier: TierRequired},
		},
	})

	dec := p.ScopeDecision(ScopeRequest{Principal: "alice", Group: "research", KeyID: "k1"})
	if dec.Tier != TierOff {
		t.Fatalf("expected TierOff when Enabled=false, got %q", dec.Tier)
	}

	sess, err := p.AdmitBeforeEgress(context.Background(), AdmissionRequest{
		RequestID: "req-off",
		Principal: "alice",
		Group:     "research",
		KeyID:     "k1",
		Messages:  []Message{{Role: "user", Content: "marker-never-write"}},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if sess != nil {
		t.Fatalf("expected nil session when plugin is off")
	}
	if err := p.CaptureChunk(sess, Chunk{Text: "reply"}); err != nil {
		t.Fatalf("unexpected chunk error: %v", err)
	}
	if err := p.OnComplete(context.Background(), sess, Completion{Status: RecordStatusComplete}); err != nil {
		t.Fatalf("unexpected complete error: %v", err)
	}
	if len(sink.records) != 0 {
		t.Fatalf("expected 0 written records when off, got %d", len(sink.records))
	}
}

func TestBestEffortDropsAndCountsOnSinkFailure(t *testing.T) {
	sink := &failingSink{err: errors.New("disk full")}
	p := NewPlugin(Config{
		Enabled: true,
		Sink:    sink,
		Rules:   []ScopeRule{{Group: "eng", Tier: TierBestEffort}},
	})

	sess, err := p.AdmitBeforeEgress(context.Background(), AdmissionRequest{
		RequestID: "req-be-1",
		Principal: "bob",
		Group:     "eng",
		KeyID:     "k-bob",
	})
	if err != nil {
		t.Fatalf("best_effort admission failed: %v", err)
	}
	if err := p.CaptureChunk(sess, Chunk{Text: "hello"}); err != nil {
		t.Fatalf("best_effort chunk failed: %v", err)
	}
	if err := p.OnComplete(context.Background(), sess, Completion{Status: RecordStatusComplete}); err != nil {
		t.Fatalf("best_effort must not fail call on sink error, got: %v", err)
	}

	st := p.Stats()
	if st.DroppedCount != 1 || st.WriteErrorCount != 1 || st.WrittenCount != 0 {
		t.Fatalf("unexpected stats: %+v", st)
	}
	if p.IsFailClosed("g:eng") {
		t.Fatalf("best_effort scope must not enter fail-closed state")
	}
}

func TestRequiredBufferFullRefusesBeforeEgress(t *testing.T) {
	sink := &recordingSink{}
	p := NewPlugin(Config{
		Enabled:           true,
		RequiredBufferCap: 1,
		Sink:              sink,
		Rules:             []ScopeRule{{KeyID: "k-req", Tier: TierRequired}},
	})

	sess1, err := p.AdmitBeforeEgress(context.Background(), AdmissionRequest{
		RequestID: "req-1",
		Principal: "alice",
		KeyID:     "k-req",
	})
	if err != nil {
		t.Fatalf("first admission failed: %v", err)
	}

	if _, err := p.AdmitBeforeEgress(context.Background(), AdmissionRequest{
		RequestID: "req-2",
		Principal: "alice",
		KeyID:     "k-req",
	}); !errors.Is(err, ErrBufferFull) {
		t.Fatalf("expected ErrBufferFull, got %v", err)
	}

	if err := p.OnComplete(context.Background(), sess1, Completion{Status: RecordStatusComplete}); err != nil {
		t.Fatalf("first completion failed: %v", err)
	}

	// Slot released: next call admitted.
	sess3, err := p.AdmitBeforeEgress(context.Background(), AdmissionRequest{
		RequestID: "req-3",
		Principal: "alice",
		KeyID:     "k-req",
	})
	if err != nil {
		t.Fatalf("expected admission after slot release, got %v", err)
	}
	if err := p.OnComplete(context.Background(), sess3, Completion{Status: RecordStatusComplete}); err != nil {
		t.Fatalf("third completion failed: %v", err)
	}

	st := p.Stats()
	if st.RefusedCount != 1 || st.WrittenCount != 2 || st.InFlightReq != 0 {
		t.Fatalf("unexpected stats: %+v", st)
	}
}

func TestRequiredMidResponseErrorMarksIncompleteAndFailClosed(t *testing.T) {
	sink := &recordingSink{}
	p := NewPlugin(Config{
		Enabled:           true,
		RequiredBufferCap: 4,
		Sink:              sink,
		Rules:             []ScopeRule{{KeyID: "k-strict", Tier: TierRequired}},
	})

	sess, err := p.AdmitBeforeEgress(context.Background(), AdmissionRequest{
		RequestID: "req-mid-err",
		Principal: "alice",
		KeyID:     "k-strict",
	})
	if err != nil {
		t.Fatalf("unexpected admission error: %v", err)
	}

	if err := p.CaptureChunk(sess, Chunk{Text: "partial "}); err != nil {
		t.Fatalf("unexpected first chunk error: %v", err)
	}
	writeErr := errors.New("spool io error")
	if err := p.CaptureChunk(sess, Chunk{WriteErr: writeErr}); !errors.Is(err, writeErr) {
		t.Fatalf("expected mid-response write error, got %v", err)
	}
	if err := p.OnComplete(context.Background(), sess, Completion{Status: RecordStatusComplete}); err != nil {
		t.Fatalf("complete failed: %v", err)
	}

	if len(sink.records) != 1 || sink.records[0].Status != RecordStatusIncomplete {
		t.Fatalf("expected single incomplete record, got %+v", sink.records)
	}
	if !strings.Contains(sink.records[0].IncompleteReason, "spool io error") {
		t.Fatalf("missing incomplete reason: %q", sink.records[0].IncompleteReason)
	}
	if !p.IsFailClosed("k:k-strict") {
		t.Fatalf("expected scope to be fail-closed")
	}

	if _, err := p.AdmitBeforeEgress(context.Background(), AdmissionRequest{
		RequestID: "req-blocked",
		Principal: "alice",
		KeyID:     "k-strict",
	}); !errors.Is(err, ErrScopeFailClosed) {
		t.Fatalf("expected ErrScopeFailClosed, got %v", err)
	}

	p.Recover("k:k-strict")
	if p.IsFailClosed("k:k-strict") {
		t.Fatalf("expected scope to recover")
	}
	if _, err := p.AdmitBeforeEgress(context.Background(), AdmissionRequest{
		RequestID: "req-after-recover",
		Principal: "alice",
		KeyID:     "k-strict",
	}); err != nil {
		t.Fatalf("expected admission after recovery, got %v", err)
	}
}

func TestRequiredOnCompleteSinkErrorFailClosesScope(t *testing.T) {
	sink := &failingSink{err: errors.New("sink unavailable")}
	p := NewPlugin(Config{
		Enabled: true,
		Sink:    sink,
		Rules:   []ScopeRule{{KeyID: "k-fail", Tier: TierRequired}},
	})

	sess, err := p.AdmitBeforeEgress(context.Background(), AdmissionRequest{
		RequestID: "req-fail-complete",
		Principal: "alice",
		KeyID:     "k-fail",
	})
	if err != nil {
		t.Fatalf("unexpected admission error: %v", err)
	}
	if err := p.OnComplete(context.Background(), sess, Completion{Status: RecordStatusComplete}); err == nil {
		t.Fatalf("expected error from required OnComplete sink failure")
	}
	if !p.IsFailClosed("k:k-fail") {
		t.Fatalf("expected fail-closed after OnComplete write error")
	}
	if p.Stats().InFlightReq != 0 {
		t.Fatalf("expected slot released after write error, got %d", p.Stats().InFlightReq)
	}
}

func TestRedactionStripsHeadersKeysAndMetadata(t *testing.T) {
	in := Record{
		SchemaVersion: SchemaVersion,
		RequestID:     "req-redact",
		Principal:     "alice",
		KeyID:         "k1",
		RequestHeaders: map[string]string{
			"Authorization": "Bearer supersecretvalue123456",
			"x-api-key":     "sk-1234567890abcdef",
			"Cookie":        "session=abcdef123456",
			"Content-Type":  "application/json",
		},
		ResponseHeaders: map[string]string{
			"Set-Cookie": "sid=xyz",
			"X-Custom":   "ok",
		},
		Messages: []Message{
			{Role: "user", Content: "Use key sk-live1234567890 and ghp_1234567890abcdef1234"},
		},
		ResponseText: "Token is Bearer abcdef1234567890 and api_key=hunter2",
		Reasoning:    "Found AKIAIOSFODNN7EXAMPLE in prompt",
		ToolCalls: []ToolCall{
			{ID: "tc1", Name: "fetch", Arguments: `{"url":"https://example.com?token=secret999"}`},
		},
		Metadata: map[string]any{
			"api_key": "raw-secret",
			"nested": map[string]any{
				"client_secret": "nested-secret",
				"note":          "safe note",
			},
		},
	}

	out := RedactRecord(in)
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	body := string(raw)

	forbidden := []string{
		"supersecretvalue123456",
		"sk-1234567890abcdef",
		"session=abcdef123456",
		"sid=xyz",
		"sk-live1234567890",
		"ghp_1234567890abcdef1234",
		"abcdef1234567890",
		"hunter2",
		"AKIAIOSFODNN7EXAMPLE",
		"secret999",
		"raw-secret",
		"nested-secret",
	}
	for _, secret := range forbidden {
		if strings.Contains(body, secret) {
			t.Errorf("redacted record still contains secret %q: %s", secret, body)
		}
	}
	if out.RequestHeaders["Content-Type"] != "application/json" {
		t.Errorf("non-sensitive header should be preserved, got %q", out.RequestHeaders["Content-Type"])
	}
	if out.Metadata["nested"].(map[string]any)["note"] != "safe note" {
		t.Errorf("non-sensitive nested metadata should be preserved")
	}
}

func TestPathTraversalRejection(t *testing.T) {
	sink := NewLocalDirSink(t.TempDir())
	cases := []Record{
		{Principal: "../evil", KeyID: "k1", RequestID: "r1"},
		{Principal: "alice", KeyID: "k/1", RequestID: "r1"},
		{Principal: "alice", KeyID: "k1", RequestID: "..\\escape"},
		{Principal: "alice", KeyID: "k1", RequestID: "r1\x00"},
		{Principal: "", KeyID: "k1", RequestID: "r1"},
		{Principal: "alice", KeyID: "..", RequestID: "r1"},
	}
	for i, rec := range cases {
		err := sink.Write(context.Background(), rec)
		if !errors.Is(err, ErrInvalidPath) {
			t.Errorf("case %d: expected ErrInvalidPath, got %v", i, err)
		}
	}
}

func TestLocalDirSinkRoundTripAndPermissions(t *testing.T) {
	dir := t.TempDir()
	sink := NewLocalDirSink(dir)
	ts := time.Date(2026, 12, 18, 10, 30, 0, 0, time.UTC)

	rec := Record{
		SchemaVersion:  SchemaVersion,
		RequestID:      "req-rt-1",
		Timestamp:      ts,
		Principal:      "alice",
		Group:          "research",
		KeyID:          "key-1",
		ExternalID:     "ext-1",
		KeyFingerprint: "fp-1",
		Protocol:       "chat",
		Model:          "gpt-4o",
		Tier:           TierRequired,
		Status:         RecordStatusComplete,
		RequestHeaders: map[string]string{
			"Authorization": "Bearer secret-token-123456",
		},
		Messages: []Message{
			{Role: "system", Content: "You are helpful."},
			{Role: "user", Content: "Summarize ARC0."},
		},
		ResponseText: "ARC0 defines the versioned archive record format.",
		Reasoning:    "Recall spec details.",
		ToolCalls:    []ToolCall{{ID: "t1", Name: "lookup", Arguments: `{"topic":"arc0"}`}},
		Usage:        Usage{InputTokens: 10, OutputTokens: 8, TotalTokens: 18, Known: true},
	}

	if err := sink.Write(context.Background(), rec); err != nil {
		t.Fatalf("Write failed: %v", err)
	}

	expectedPath := filepath.Join(dir, "p=alice", "k=key-1", "dt=2026-12-18", "req-rt-1.json")
	info, err := os.Stat(expectedPath)
	if err != nil {
		t.Fatalf("expected file at %s: %v", expectedPath, err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("expected file mode 0600, got %o", mode)
	}
	dirInfo, err := os.Stat(filepath.Dir(expectedPath))
	if err != nil {
		t.Fatalf("stat dir failed: %v", err)
	}
	if mode := dirInfo.Mode().Perm(); mode != 0o700 {
		t.Fatalf("expected dir mode 0700, got %o", mode)
	}

	reader := NewReader(dir)

	// Full view.
	full, err := reader.Get("alice", "req-rt-1", ViewFull)
	if err != nil {
		t.Fatalf("Get full failed: %v", err)
	}
	if full.RequestHeaders["Authorization"] != RedactedValue {
		t.Fatalf("expected redacted Authorization header, got %q", full.RequestHeaders["Authorization"])
	}
	if full.Reasoning != "Recall spec details." || len(full.ToolCalls) != 1 {
		t.Fatalf("expected reasoning and tool calls in full view")
	}

	// Text view.
	textView, err := reader.Get("alice", "req-rt-1", ViewText)
	if err != nil {
		t.Fatalf("Get text failed: %v", err)
	}
	if len(textView.Messages) != 1 || textView.Messages[0].Role != "user" {
		t.Fatalf("expected only user messages in text view, got %+v", textView.Messages)
	}
	if textView.ResponseText != rec.ResponseText {
		t.Fatalf("expected response text in text view")
	}
	if textView.Reasoning != "" || len(textView.ToolCalls) != 0 || textView.RequestHeaders != nil {
		t.Fatalf("text view must omit reasoning, tool calls, and headers: %+v", textView)
	}

	// Inputs view.
	inputsView, err := reader.Get("alice", "req-rt-1", ViewInputs)
	if err != nil {
		t.Fatalf("Get inputs failed: %v", err)
	}
	if len(inputsView.Messages) != 1 || inputsView.Messages[0].Content != "Summarize ARC0." {
		t.Fatalf("expected user input only, got %+v", inputsView.Messages)
	}
	if inputsView.ResponseText != "" {
		t.Fatalf("inputs view must omit response text")
	}

	// Identity trimming: principal bob cannot read alice's record.
	if _, err := reader.Get("bob", "req-rt-1", ViewFull); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-principal read, got %v", err)
	}
}

func TestReaderQueriesARC0RecordsByTimeAndIdentity(t *testing.T) {
	dir := t.TempDir()
	ts := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)

	sink := NewLocalDirSink(dir)
	if err := sink.Write(context.Background(), Record{
		RequestID:    "req-arc0-first",
		Timestamp:    ts,
		Principal:    "alice",
		KeyID:        "k-old",
		Model:        "gpt-4",
		Messages:     []Message{{Role: "user", Content: "first prompt with sk-secret1234567890"}},
		ResponseText: "first reply",
	}); err != nil {
		t.Fatal(err)
	}

	if err := sink.Write(context.Background(), Record{
		RequestID:      "req-arc0-1",
		Timestamp:      ts.Add(time.Hour),
		Principal:      "alice",
		KeyID:          "k-new",
		ExternalID:     "ext-99",
		KeyFingerprint: "fp-99",
		Messages:       []Message{{Role: "user", Content: "new prompt"}},
		ResponseText:   "new reply",
	}); err != nil {
		t.Fatal(err)
	}

	reader := NewReader(dir)

	// Time range before the second ARC0 record returns only the first, redacted.
	gotFirst, err := reader.Query(Query{
		Principal: "alice",
		Until:     ts.Add(time.Minute),
		View:      ViewText,
	})
	if err != nil {
		t.Fatalf("time-range query failed: %v", err)
	}
	if len(gotFirst) != 1 || gotFirst[0].RequestID != "req-arc0-first" {
		t.Fatalf("expected 1 ARC0 record, got %+v", gotFirst)
	}
	if strings.Contains(gotFirst[0].Messages[0].Content, "sk-secret1234567890") {
		t.Fatalf("prompt was not redacted: %q", gotFirst[0].Messages[0].Content)
	}

	// Filter by external_id / fingerprint returns only the matching ARC0 record.
	gotMatch, err := reader.Query(Query{
		Principal:   "alice",
		ExternalID:  "ext-99",
		Fingerprint: "fp-99",
		View:        ViewFull,
	})
	if err != nil {
		t.Fatalf("arc0 query failed: %v", err)
	}
	if len(gotMatch) != 1 || gotMatch[0].RequestID != "req-arc0-1" {
		t.Fatalf("expected 1 ARC0 record, got %+v", gotMatch)
	}
}

func TestReaderRedactsRawARC0RecordOnRead(t *testing.T) {
	dir := t.TempDir()
	recordDir := filepath.Join(dir, "p=alice", "k=k-old", "dt=2026-11-01")
	if err := os.MkdirAll(recordDir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw := `{
  "schema_version": "arc0/v1",
  "request_id": "req-raw-1",
  "timestamp": "2026-11-01T09:00:00Z",
  "principal": "alice",
  "key_id": "k-old",
  "tier": "best_effort",
  "status": "complete",
  "request_headers": {
    "Authorization": "Bearer raw-secret-token",
    "Content-Type": "application/json"
  },
  "messages": [
    {"role": "user", "content": "raw prompt with sk-rawsecret1234567890"}
  ],
  "response_text": "raw reply"
}`
	if err := os.WriteFile(filepath.Join(recordDir, "req-raw-1.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	reader := NewReader(dir)
	got, err := reader.Query(Query{Principal: "alice", View: ViewFull})
	if err != nil {
		t.Fatalf("raw ARC0 query failed: %v", err)
	}
	if len(got) != 1 || got[0].RequestID != "req-raw-1" {
		t.Fatalf("expected 1 raw ARC0 record, got %+v", got)
	}
	if strings.Contains(got[0].Messages[0].Content, "sk-rawsecret1234567890") {
		t.Fatalf("raw ARC0 prompt was not redacted on read: %q", got[0].Messages[0].Content)
	}
	if got[0].RequestHeaders["Authorization"] != RedactedValue {
		t.Fatalf("raw ARC0 Authorization header was not redacted on read: %q", got[0].RequestHeaders["Authorization"])
	}
	if got[0].RequestHeaders["Content-Type"] != "application/json" {
		t.Fatalf("raw ARC0 non-sensitive header should be preserved, got %q", got[0].RequestHeaders["Content-Type"])
	}
}

func TestReaderRejectsRecordsWithoutSchemaVersion(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			name: "old fields without schema_version",
			body: `{"request_id":"req-unversioned-1","created_at":"2026-11-01T09:00:00Z","user":"alice","key":"k-old","prompt":"old prompt","reply":"old reply"}`,
		},
		{
			name: "ARC0 fields without schema_version",
			body: `{"request_id":"req-unversioned-2","principal":"alice","key_id":"k-old","status":"complete"}`,
		},
		{
			name: "shared-field type error without schema_version",
			body: `{"request_id":"req-unversioned-3","principal":"alice","timestamp":"not-a-time"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			recordDir := filepath.Join(dir, "p=alice", "k=k-old", "dt=2026-11-01")
			if err := os.MkdirAll(recordDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(recordDir, "record.json"), []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}

			reader := NewReader(dir)
			if _, err := reader.Query(Query{Principal: "alice"}); !errors.Is(err, ErrMissingSchemaVersion) {
				t.Fatalf("expected ErrMissingSchemaVersion, got %v", err)
			}
		})
	}
}

func TestReaderRejectsEmptyPrincipalAndCorruptJSON(t *testing.T) {
	dir := t.TempDir()
	sink := NewLocalDirSink(dir)
	if err := sink.Write(context.Background(), Record{
		RequestID: "req-alice-1",
		Principal: "alice",
		KeyID:     "key-a",
		Tier:      TierBestEffort,
		Status:    RecordStatusComplete,
	}); err != nil {
		t.Fatal(err)
	}
	reader := NewReader(dir)
	if _, err := reader.Query(Query{}); !errors.Is(err, ErrPrincipalRequired) {
		t.Fatalf("expected ErrPrincipalRequired on empty Query.Principal, got %v", err)
	}
	if _, err := reader.Get("", "req-alice-1", ViewFull); !errors.Is(err, ErrPrincipalRequired) {
		t.Fatalf("expected ErrPrincipalRequired on empty Get principal, got %v", err)
	}
	if items, err := reader.Query(Query{Principal: "bob"}); err != nil || len(items) != 0 {
		t.Fatalf("bob must see 0 records from alice, got %d (%v)", len(items), err)
	}

	// Corrupt JSON inside alice's partition surfaces an error rather than silent empty success (INV-03).
	corruptDir := filepath.Join(dir, "p=alice", "k=key-a", "dt=2026-12-19")
	if err := os.MkdirAll(corruptDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corruptDir, "bad.json"), []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Query(Query{Principal: "alice"}); err == nil {
		t.Fatal("expected error on corrupt JSON archive file (INV-03)")
	}
}

func TestRedactionCoversTollarchKeysAndJSONToolArguments(t *testing.T) {
	rec := Record{
		RequestID: "req-redact-1",
		Principal: "alice",
		KeyID:     "key-1",
		Messages: []Message{
			{Role: "user", Content: "Here is my key tla_AbCdEfGh12345678 and sk-ant-api03-secretkey999"},
		},
		ToolCalls: []ToolCall{
			{ID: "tc1", Name: "configure", Arguments: `{"api_key":"super-secret-val","nested":{"auth_token":"tok-123"},"safe":"hello"}`},
		},
	}
	clean := RedactRecord(rec)
	if strings.Contains(clean.Messages[0].Content, "tla_") || strings.Contains(clean.Messages[0].Content, "sk-ant-") {
		t.Fatalf("expected tla_ and sk-ant- tokens redacted, got %q", clean.Messages[0].Content)
	}
	if strings.Contains(clean.ToolCalls[0].Arguments, "super-secret-val") || strings.Contains(clean.ToolCalls[0].Arguments, "tok-123") {
		t.Fatalf("expected JSON tool arguments redacted, got %q", clean.ToolCalls[0].Arguments)
	}
	if !strings.Contains(clean.ToolCalls[0].Arguments, `"safe":"hello"`) {
		t.Fatalf("expected non-sensitive JSON tool argument preserved, got %q", clean.ToolCalls[0].Arguments)
	}
}

func TestCheckSeparateDirRejectsDataVolumeOverlap(t *testing.T) {
	base := t.TempDir()
	dataDir := filepath.Join(base, "data")
	arcDir := filepath.Join(base, "archive")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckSeparateDir(dataDir, dataDir); !errors.Is(err, ErrOverlapProtected) {
		t.Fatalf("expected overlap error on identical dir, got %v", err)
	}
	if err := CheckSeparateDir(filepath.Join(dataDir, "sub"), dataDir); !errors.Is(err, ErrOverlapProtected) {
		t.Fatalf("expected overlap error on nested dir, got %v", err)
	}
	if err := CheckSeparateDir(arcDir, dataDir); err != nil {
		t.Fatalf("distinct archive dir should pass, got %v", err)
	}
}
