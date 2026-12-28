package archive

import (
	"errors"
	"strings"
	"time"
)

const (
	// SchemaVersion is the current ARC0 record schema identifier.
	SchemaVersion = "arc0/v1"

	// RecordStatusComplete indicates the full record was captured and written.
	RecordStatusComplete = "complete"
	// RecordStatusIncomplete indicates capture or write did not finish cleanly.
	RecordStatusIncomplete = "incomplete"
)

// Tier controls whether and how strictly calls are archived.
type Tier string

const (
	TierOff        Tier = "off"
	TierBestEffort Tier = "best_effort"
	TierRequired   Tier = "required"
)

// Valid reports whether t is a recognized integrity tier.
func (t Tier) Valid() bool {
	switch t {
	case TierOff, TierBestEffort, TierRequired:
		return true
	default:
		return false
	}
}

// View controls how much of an archived record is returned on read.
type View string

const (
	ViewInputs View = "inputs"
	ViewText   View = "text"
	ViewFull   View = "full"
)

// Errors returned by admission, sink validation, and reader queries.
var (
	ErrBufferFull        = errors.New("archive: required tier buffer full")
	ErrScopeFailClosed   = errors.New("archive: scope is fail-closed until recovery")
	ErrInvalidPath       = errors.New("archive: invalid path segment")
	ErrNotFound          = errors.New("archive: record not found")
	ErrInvalidTier       = errors.New("archive: invalid tier")
	ErrInvalidView       = errors.New("archive: invalid view")
	ErrPrincipalRequired = errors.New("archive: principal scope is required")
	ErrOverlapProtected  = errors.New("archive: directory must be separate from gateway data and keys directories")
)

// Message represents a single conversation turn in an archived call.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ToolCall represents a captured tool invocation kept separate from answer text.
type ToolCall struct {
	ID        string `json:"id,omitempty"`
	Name      string `json:"name"`
	Arguments string `json:"arguments,omitempty"`
}

// Usage captures settled token counts with explicit Known tracking (INV-03).
type Usage struct {
	InputTokens  int  `json:"input_tokens,omitempty"`
	OutputTokens int  `json:"output_tokens,omitempty"`
	TotalTokens  int  `json:"total_tokens,omitempty"`
	Known        bool `json:"known"`
}

// Record is the versioned ARC0 archive record (superset of legacy format).
type Record struct {
	SchemaVersion    string            `json:"schema_version"`
	RequestID        string            `json:"request_id"`
	Timestamp        time.Time         `json:"timestamp"`
	Principal        string            `json:"principal"`
	Group            string            `json:"group,omitempty"`
	KeyID            string            `json:"key_id"`
	ExternalID       string            `json:"external_id,omitempty"`
	KeyFingerprint   string            `json:"key_fingerprint,omitempty"`
	Protocol         string            `json:"protocol,omitempty"`
	Model            string            `json:"model,omitempty"`
	Provider         string            `json:"provider,omitempty"`
	Stream           bool              `json:"stream,omitempty"`
	Tier             Tier              `json:"tier"`
	Status           string            `json:"status"`
	IncompleteReason string            `json:"incomplete_reason,omitempty"`
	RequestHeaders   map[string]string `json:"request_headers,omitempty"`
	ResponseHeaders  map[string]string `json:"response_headers,omitempty"`
	Messages         []Message         `json:"messages,omitempty"`
	ResponseText     string            `json:"response_text,omitempty"`
	Reasoning        string            `json:"reasoning,omitempty"`
	ToolCalls        []ToolCall        `json:"tool_calls,omitempty"`
	Usage            Usage             `json:"usage"`
	Metadata         map[string]any    `json:"metadata,omitempty"`
}

// LegacyRecord models unversioned records emitted by an earlier gateway.
type LegacyRecord struct {
	RequestID    string            `json:"request_id"`
	CreatedAt    time.Time         `json:"created_at"`
	User         string            `json:"user"`
	Key          string            `json:"key"`
	Model        string            `json:"model"`
	Prompt       string            `json:"prompt"`
	Reply        string            `json:"reply"`
	RequestBody  string            `json:"request_body"`
	ResponseBody string            `json:"response_body"`
	Headers      map[string]string `json:"headers"`
}

// ToRecord converts a LegacyRecord into a normalized ARC0 Record.
func (l LegacyRecord) ToRecord() Record {
	prompt := l.Prompt
	if prompt == "" {
		prompt = l.RequestBody
	}
	reply := l.Reply
	if reply == "" {
		reply = l.ResponseBody
	}
	var msgs []Message
	if prompt != "" {
		msgs = []Message{{Role: "user", Content: prompt}}
	}
	return Record{
		SchemaVersion:  SchemaVersion,
		RequestID:      l.RequestID,
		Timestamp:      l.CreatedAt.UTC(),
		Principal:      l.User,
		KeyID:          l.Key,
		Model:          l.Model,
		Tier:           TierBestEffort,
		Status:         RecordStatusComplete,
		RequestHeaders: l.Headers,
		Messages:       msgs,
		ResponseText:   reply,
	}
}

// ProjectView returns a copy of r filtered to the requested view.
func ProjectView(r Record, view View) (Record, error) {
	switch view {
	case ViewFull, "":
		return r, nil
	case ViewInputs:
		out := Record{
			SchemaVersion:  r.SchemaVersion,
			RequestID:      r.RequestID,
			Timestamp:      r.Timestamp,
			Principal:      r.Principal,
			Group:          r.Group,
			KeyID:          r.KeyID,
			ExternalID:     r.ExternalID,
			KeyFingerprint: r.KeyFingerprint,
			Protocol:       r.Protocol,
			Model:          r.Model,
			Provider:       r.Provider,
			Stream:         r.Stream,
			Tier:           r.Tier,
			Status:         r.Status,
		}
		for _, m := range r.Messages {
			if strings.EqualFold(m.Role, "user") {
				out.Messages = append(out.Messages, m)
			}
		}
		return out, nil
	case ViewText:
		out, _ := ProjectView(r, ViewInputs)
		out.ResponseText = r.ResponseText
		return out, nil
	default:
		return Record{}, ErrInvalidView
	}
}
