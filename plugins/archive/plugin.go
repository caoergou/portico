package archive

import (
	"context"
	"sync"
	"time"
)

// DefaultRequiredBufferCap is the default bounded slot count for required-tier scopes.
const DefaultRequiredBufferCap = 64

// ScopeRule enables archiving for a specific group or key at the given tier.
type ScopeRule struct {
	Group string
	KeyID string
	Tier  Tier
}

// Config configures the archive plugin. Off by default.
type Config struct {
	Enabled           bool
	DefaultTier       Tier
	Rules             []ScopeRule
	RequiredBufferCap int
	Sink              Sink
	Now               func() time.Time
}

// ScopeRequest identifies a call for scope decision.
type ScopeRequest struct {
	Principal string
	Group     string
	KeyID     string
}

// ScopeDecisionResult is returned by ScopeDecision.
type ScopeDecisionResult struct {
	Tier     Tier
	ScopeKey string
}

// AdmissionRequest carries metadata known before outbound egress.
type AdmissionRequest struct {
	RequestID      string
	Principal      string
	Group          string
	KeyID          string
	ExternalID     string
	KeyFingerprint string
	Protocol       string
	Model          string
	Provider       string
	Stream         bool
	RequestHeaders map[string]string
	Messages       []Message
	Metadata       map[string]any
}

// Chunk represents a streaming or non-streaming output delta.
type Chunk struct {
	Text      string
	Reasoning string
	ToolCalls []ToolCall
	// WriteErr simulates or reports a downstream/local capture write error mid-response.
	WriteErr error
}

// Completion carries final outcome fields supplied to OnComplete.
type Completion struct {
	Status           string
	IncompleteReason string
	ResponseHeaders  map[string]string
	Usage            Usage
}

// Stats holds operational counters for observability.
type Stats struct {
	WrittenCount    uint64
	DroppedCount    uint64
	WriteErrorCount uint64
	RefusedCount    uint64
	IncompleteCount uint64
	InFlightReq     int
}

// CaptureSession tracks an admitted request through CaptureChunk and OnComplete.
type CaptureSession struct {
	mu       sync.Mutex
	scopeKey string
	tier     Tier
	record   Record
	failed   bool
}

// Plugin implements the four ARC0 extension points.
type Plugin struct {
	mu          sync.RWMutex
	cfg         Config
	failClosed  map[string]bool
	inFlightReq int
	stats       Stats
}

// NewPlugin creates an archive plugin. It defaults to off (no-op) unless Enabled is true.
func NewPlugin(cfg Config) *Plugin {
	if cfg.DefaultTier == "" {
		cfg.DefaultTier = TierOff
	}
	if cfg.RequiredBufferCap <= 0 {
		cfg.RequiredBufferCap = DefaultRequiredBufferCap
	}
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	return &Plugin{
		cfg:        cfg,
		failClosed: make(map[string]bool),
	}
}

// ScopeDecision (extension point 1) resolves the effective tier and scope key.
// Key-specific rules override group rules, which override DefaultTier.
func (p *Plugin) ScopeDecision(req ScopeRequest) ScopeDecisionResult {
	p.mu.RLock()
	defer p.mu.RUnlock()

	if !p.cfg.Enabled {
		return ScopeDecisionResult{Tier: TierOff}
	}

	var groupRule *ScopeRule
	for i := range p.cfg.Rules {
		r := &p.cfg.Rules[i]
		if !r.Tier.Valid() {
			continue
		}
		if r.KeyID != "" && r.KeyID == req.KeyID {
			return ScopeDecisionResult{
				Tier:     r.Tier,
				ScopeKey: "k:" + req.KeyID,
			}
		}
		if r.KeyID == "" && r.Group != "" && r.Group == req.Group {
			groupRule = r
		}
	}
	if groupRule != nil {
		return ScopeDecisionResult{
			Tier:     groupRule.Tier,
			ScopeKey: "g:" + req.Group,
		}
	}
	scopeKey := "default"
	if req.KeyID != "" {
		scopeKey = "k:" + req.KeyID
	}
	return ScopeDecisionResult{
		Tier:     p.cfg.DefaultTier,
		ScopeKey: scopeKey,
	}
}

// AdmitBeforeEgress (extension point 2) opens a CaptureSession or refuses egress
// for required-tier scopes when the bounded buffer is full or fail-closed.
func (p *Plugin) AdmitBeforeEgress(ctx context.Context, req AdmissionRequest) (*CaptureSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dec := p.ScopeDecision(ScopeRequest{
		Principal: req.Principal,
		Group:     req.Group,
		KeyID:     req.KeyID,
	})
	if dec.Tier == TierOff {
		return nil, nil
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if dec.Tier == TierRequired {
		if p.failClosed[dec.ScopeKey] {
			p.stats.RefusedCount++
			return nil, ErrScopeFailClosed
		}
		if p.inFlightReq >= p.cfg.RequiredBufferCap {
			p.stats.RefusedCount++
			return nil, ErrBufferFull
		}
		p.inFlightReq++
		p.stats.InFlightReq = p.inFlightReq
	}

	return &CaptureSession{
		scopeKey: dec.ScopeKey,
		tier:     dec.Tier,
		record: Record{
			SchemaVersion:  SchemaVersion,
			RequestID:      req.RequestID,
			Timestamp:      p.cfg.Now().UTC(),
			Principal:      req.Principal,
			Group:          req.Group,
			KeyID:          req.KeyID,
			ExternalID:     req.ExternalID,
			KeyFingerprint: req.KeyFingerprint,
			Protocol:       req.Protocol,
			Model:          req.Model,
			Provider:       req.Provider,
			Stream:         req.Stream,
			Tier:           dec.Tier,
			Status:         RecordStatusComplete,
			RequestHeaders: req.RequestHeaders,
			Messages:       req.Messages,
			Metadata:       req.Metadata,
		},
	}, nil
}

// CaptureChunk (extension point 3) appends streaming deltas and handles mid-response write errors.
func (p *Plugin) CaptureChunk(session *CaptureSession, chunk Chunk) error {
	if session == nil {
		return nil
	}
	session.mu.Lock()
	defer session.mu.Unlock()

	if chunk.WriteErr != nil {
		session.failed = true
		session.record.Status = RecordStatusIncomplete
		if session.record.IncompleteReason == "" {
			session.record.IncompleteReason = chunk.WriteErr.Error()
		}
		p.mu.Lock()
		p.stats.WriteErrorCount++
		if session.tier == TierRequired {
			p.failClosed[session.scopeKey] = true
		} else {
			p.stats.DroppedCount++
		}
		p.mu.Unlock()
		return chunk.WriteErr
	}

	if chunk.Text != "" {
		session.record.ResponseText += chunk.Text
	}
	if chunk.Reasoning != "" {
		session.record.Reasoning += chunk.Reasoning
	}
	if len(chunk.ToolCalls) > 0 {
		session.record.ToolCalls = append(session.record.ToolCalls, chunk.ToolCalls...)
	}
	return nil
}

// OnComplete (extension point 4) finalizes, redacts, writes to the Sink, and releases buffer slots.
func (p *Plugin) OnComplete(ctx context.Context, session *CaptureSession, outcome Completion) error {
	if session == nil {
		return nil
	}

	session.mu.Lock()
	if outcome.Status != "" && !session.failed {
		session.record.Status = outcome.Status
	}
	if outcome.IncompleteReason != "" && session.record.IncompleteReason == "" {
		session.record.IncompleteReason = outcome.IncompleteReason
	}
	if len(outcome.ResponseHeaders) > 0 {
		session.record.ResponseHeaders = outcome.ResponseHeaders
	}
	session.record.Usage = outcome.Usage
	rec := session.record
	tier := session.tier
	scopeKey := session.scopeKey
	wasFailed := session.failed
	session.mu.Unlock()

	// Release required-tier slot regardless of write outcome.
	defer func() {
		if tier == TierRequired {
			p.mu.Lock()
			if p.inFlightReq > 0 {
				p.inFlightReq--
			}
			p.stats.InFlightReq = p.inFlightReq
			p.mu.Unlock()
		}
	}()

	if wasFailed {
		p.mu.Lock()
		p.stats.IncompleteCount++
		p.mu.Unlock()
	}

	sink := p.sink()
	if sink == nil {
		if tier == TierRequired {
			p.mu.Lock()
			p.failClosed[scopeKey] = true
			p.stats.WriteErrorCount++
			p.mu.Unlock()
			return ErrScopeFailClosed
		}
		p.mu.Lock()
		p.stats.DroppedCount++
		p.mu.Unlock()
		return nil
	}

	if err := sink.Write(ctx, RedactRecord(rec)); err != nil {
		p.mu.Lock()
		p.stats.WriteErrorCount++
		if tier == TierRequired {
			p.failClosed[scopeKey] = true
			p.stats.IncompleteCount++
			p.mu.Unlock()
			return err
		}
		// best_effort: drop and count, never fail the call.
		p.stats.DroppedCount++
		p.mu.Unlock()
		return nil
	}

	p.mu.Lock()
	p.stats.WrittenCount++
	p.mu.Unlock()
	return nil
}

// IsFailClosed reports whether the given scope is currently refusing required-tier calls.
func (p *Plugin) IsFailClosed(scopeKey string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.failClosed[scopeKey]
}

// Recover clears fail-closed state for scopeKey after an operator verifies sink health.
func (p *Plugin) Recover(scopeKey string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.failClosed, scopeKey)
}

// Stats returns a snapshot of plugin counters.
func (p *Plugin) Stats() Stats {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.stats
}

func (p *Plugin) sink() Sink {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg.Sink
}
