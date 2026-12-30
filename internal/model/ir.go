// Superset Canonical Intermediate Representation (IR) for 4×4 generation
// protocols (openai-chat, openai-responses, anthropic, gemini) and
// POST /v1/decisions.
//
// Design contract (.agents/rules/protocol.md P3, P6):
//  1. Every generation request decodes into CanonicalRequest; every upstream
//     call encodes from CanonicalRequest via the target ProtocolCodec.
//  2. First-class union nodes represent all shared and superset capabilities
//     (text, images/audio/PDF documents, tool calls & results, reasoning blocks
//     with tollarch:rs1 HMAC envelopes, cache_control breakpoints, structured
//     JSON schemas, and calibrated decision contracts).
//  3. DialectExt preserves dialect-specific tail attributes losslessly when
//     target_protocol == origin_protocol, and enforces strict allowlist /
//     compatibility-warning arbitration when target_protocol != origin_protocol.
package model

import (
	"context"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/caoergou/tollarch/internal/pricing"
)

// Protocol identifies a canonical wire dialect handled by internal/model.
type Protocol string

const (
	ProtocolChat      Protocol = "openai-chat"
	ProtocolResponses Protocol = "openai-responses"
	ProtocolMessages  Protocol = "anthropic"
	ProtocolGemini    Protocol = "gemini"
	ProtocolDecision  Protocol = "tollarch-decision"
	ProtocolMock      Protocol = "mock"
)

// NormalizeProtocol maps wire/config aliases to their canonical Protocol token.
func NormalizeProtocol(raw string) Protocol {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "openai-chat", "chat", "chat-completions":
		return ProtocolChat
	case "openai-responses", "responses":
		return ProtocolResponses
	case "anthropic", "messages", "anthropic-messages":
		return ProtocolMessages
	case "gemini", "google-gemini":
		return ProtocolGemini
	case "tollarch-decision", "decision", "decisions":
		return ProtocolDecision
	case "mock":
		return ProtocolMock
	default:
		return Protocol(strings.ToLower(strings.TrimSpace(raw)))
	}
}

// ProtocolDisplayName 返回与网关错误目录契约一致的目标协议人类可读名称。
func ProtocolDisplayName(p Protocol) string {
	switch NormalizeProtocol(string(p)) {
	case ProtocolChat, ProtocolMock:
		return "OpenAI Chat Completions"
	case ProtocolResponses:
		return "OpenAI Responses"
	case ProtocolMessages:
		return "Anthropic Messages"
	case ProtocolGemini:
		return "Google Gemini"
	case ProtocolDecision:
		return "Tollarch Decisions"
	default:
		return string(p)
	}
}

// TranslationError 封装跨协议转换语义不兼容错误。
// Error() 直接输出无前缀的诊断短语（供网关 errors_catalog 精确匹配字段名），Unwrap() 关联 ErrRequestTranslation。
type TranslationError struct {
	Message string
}

func (e *TranslationError) Error() string {
	if e == nil || e.Message == "" {
		return ErrRequestTranslation.Error()
	}
	return e.Message
}

func (e *TranslationError) Unwrap() error { return ErrRequestTranslation }

// NewTranslationError 构造满足 errors.Is(err, ErrRequestTranslation) 且不污染前缀的转换错误。
func NewTranslationError(msg string) error {
	return &TranslationError{Message: msg}
}

// CannotTranslateError 构造标准的 "cannot translate <feature> to <Target>" 跨协议拒绝错误。
func CannotTranslateError(feature string, target Protocol) error {
	return &TranslationError{
		Message: "cannot translate " + feature + " to " + ProtocolDisplayName(target),
	}
}

// IRRole identifies the speaker of a canonical conversation turn.
type IRRole string

const (
	RoleSystem    IRRole = "system"
	RoleDeveloper IRRole = "developer"
	RoleUser      IRRole = "user"
	RoleAssistant IRRole = "assistant"
	RoleTool      IRRole = "tool"
)

// IRPartKind discriminates the typed union members of IRPart.
type IRPartKind string

const (
	PartText       IRPartKind = "text"
	PartMedia      IRPartKind = "media"
	PartToolCall   IRPartKind = "tool_call"
	PartToolResult IRPartKind = "tool_result"
	PartReasoning  IRPartKind = "reasoning"
)

// IRModality classifies non-text media inputs for S7 / channel modality policy checks.
type IRModality string

const (
	ModalityImage    IRModality = "image"
	ModalityAudio    IRModality = "audio"
	ModalityVideo    IRModality = "video"
	ModalityDocument IRModality = "document"
)

// IRMediaSourceKind describes how media bytes or references are supplied inline.
type IRMediaSourceKind string

const (
	MediaSourceURL     IRMediaSourceKind = "url"
	MediaSourceBase64  IRMediaSourceKind = "base64"
	MediaSourceText    IRMediaSourceKind = "text"
	MediaSourceContent IRMediaSourceKind = "content"
)

// IRCacheHint represents a cross-protocol prompt-cache breakpoint (e.g. Anthropic cache_control).
type IRCacheHint struct {
	Type  string
	TTL   string
	Scope string
}

func (c *IRCacheHint) Clone() *IRCacheHint {
	if c == nil {
		return nil
	}
	cp := *c
	return &cp
}

// IRCitation represents structured grounding/document citation metadata on a text block.
type IRCitation struct {
	Kind       string
	Title      string
	URL        string
	CitedText  string
	DocIndex   *int
	RawDialect map[string]any
}

func (c IRCitation) Clone() IRCitation {
	cp := c
	if c.DocIndex != nil {
		v := *c.DocIndex
		cp.DocIndex = &v
	}
	if c.RawDialect != nil {
		cp.RawDialect = DeepCopyBody(c.RawDialect)
	}
	return cp
}

// IRPart is one union content item inside System or IRTurn.Parts.
type IRPart struct {
	Kind IRPartKind

	// PartText
	Text      string
	Refusal   bool
	Citations []IRCitation

	// PartMedia
	Modality         IRModality
	SourceKind       IRMediaSourceKind
	MIMEType         string
	URL              string
	Data             string
	Detail           string
	Title            string
	Context          string
	CitationsEnabled *bool
	SubParts         []IRPart
	Clip             map[string]any // a video as the caller wrote it, see clip.go

	// PartToolCall
	ID               string
	Name             string
	Namespace        string
	ArgumentsJSON    string
	CustomInput      string
	IsCustom         bool
	ServerToolKind   string
	ThoughtSignature string

	// PartToolResult
	ToolCallID string
	ToolName   string
	IsError    bool
	Content    []IRPart
	Tools      []IRTool

	// PartReasoning
	Thinking        string
	Summary         []string
	Redacted        bool
	CarrierKind     ReasoningKind
	SealedOrRawData string

	Cache *IRCacheHint
	Ext   DialectExt
}

func (p IRPart) Clone() IRPart {
	cp := p
	if p.Citations != nil {
		cp.Citations = make([]IRCitation, len(p.Citations))
		for i, c := range p.Citations {
			cp.Citations[i] = c.Clone()
		}
	}
	if p.CitationsEnabled != nil {
		v := *p.CitationsEnabled
		cp.CitationsEnabled = &v
	}
	if p.SubParts != nil {
		cp.SubParts = cloneParts(p.SubParts)
	}
	if p.Content != nil {
		cp.Content = cloneParts(p.Content)
	}
	if p.Tools != nil {
		cp.Tools = cloneTools(p.Tools)
	}
	if p.Summary != nil {
		cp.Summary = slices.Clone(p.Summary)
	}
	cp.Clip = DeepCopyBody(p.Clip)
	cp.Cache = p.Cache.Clone()
	cp.Ext = p.Ext.Clone()
	return cp
}

func cloneParts(in []IRPart) []IRPart {
	if in == nil {
		return nil
	}
	out := make([]IRPart, len(in))
	for i, p := range in {
		out[i] = p.Clone()
	}
	return out
}

// IRTurn represents a logical conversation turn in CanonicalRequest.
type IRTurn struct {
	Role  IRRole
	Parts []IRPart
	Ext   DialectExt
}

func (t IRTurn) Clone() IRTurn {
	return IRTurn{
		Role:  t.Role,
		Parts: cloneParts(t.Parts),
		Ext:   t.Ext.Clone(),
	}
}

// IRToolKind categorizes client-executed and capability tools in CanonicalRequest.
type IRToolKind string

const (
	ToolKindFunction      IRToolKind = "function"
	ToolKindCustom        IRToolKind = "custom"
	ToolKindNamespace     IRToolKind = "namespace"
	ToolKindToolSearch    IRToolKind = "tool_search"
	ToolKindLocalShell    IRToolKind = "local_shell"
	ToolKindWebSearch     IRToolKind = "web_search"
	ToolKindCodeExecution IRToolKind = "code_execution"
	ToolKindURLContext    IRToolKind = "url_context"
	ToolKindHostedOther   IRToolKind = "hosted_other"
)

// IRTool represents a unified tool definition across all dialects.
type IRTool struct {
	Kind         IRToolKind
	Name         string
	Namespace    string
	Description  string
	Parameters   map[string]any
	Strict       *bool
	Format       map[string]any
	DeferLoading bool
	Execution    string
	Nested       []IRTool
	Cache        *IRCacheHint
	Ext          DialectExt
}

func (t IRTool) Clone() IRTool {
	cp := t
	if t.Parameters != nil {
		cp.Parameters = DeepCopyBody(t.Parameters)
	}
	if t.Strict != nil {
		v := *t.Strict
		cp.Strict = &v
	}
	if t.Format != nil {
		cp.Format = DeepCopyBody(t.Format)
	}
	if t.Nested != nil {
		cp.Nested = cloneTools(t.Nested)
	}
	cp.Cache = t.Cache.Clone()
	cp.Ext = t.Ext.Clone()
	return cp
}

func cloneTools(in []IRTool) []IRTool {
	if in == nil {
		return nil
	}
	out := make([]IRTool, len(in))
	for i, t := range in {
		out[i] = t.Clone()
	}
	return out
}

// IRToolChoice represents cross-protocol tool selection constraints.
type IRToolChoice struct {
	Mode            string // "auto", "none", "required", "tool", "allowed_tools"
	Name            string
	Namespace       string
	IsCustom        bool
	DisableParallel *bool
	AllowedTools    []IRTool
}

func (c *IRToolChoice) Clone() *IRToolChoice {
	if c == nil {
		return nil
	}
	cp := *c
	if c.DisableParallel != nil {
		v := *c.DisableParallel
		cp.DisableParallel = &v
	}
	if c.AllowedTools != nil {
		cp.AllowedTools = cloneTools(c.AllowedTools)
	}
	return &cp
}

// IROutputKind identifies structured output constraints on CanonicalRequest.
type IROutputKind string

const (
	OutputText       IROutputKind = "text"
	OutputJSONObject IROutputKind = "json_object"
	OutputJSONSchema IROutputKind = "json_schema"
)

// IRDecisionCriterion describes one scored rubric dimension for POST /v1/decisions.
type IRDecisionCriterion struct {
	Name        string  `json:"name"`
	Description string  `json:"description,omitempty"`
	MaxScore    float64 `json:"max_score"`
	Weight      float64 `json:"weight"`
}

// IRDecisionSpec captures calibrated decision semantics for POST /v1/decisions.
type IRDecisionSpec struct {
	Mode     string
	Input    string
	Context  string
	Options  []string
	Rubric   []IRDecisionCriterion
	Provider any
}

func (d *IRDecisionSpec) Clone() *IRDecisionSpec {
	if d == nil {
		return nil
	}
	cp := *d
	if d.Options != nil {
		cp.Options = slices.Clone(d.Options)
	}
	if d.Rubric != nil {
		cp.Rubric = slices.Clone(d.Rubric)
	}
	return &cp
}

// IROutputContract represents structured output formatting or decision projection.
type IROutputContract struct {
	Kind              IROutputKind
	SchemaName        string
	SchemaDescription string
	Schema            map[string]any
	Strict            *bool
	Verbosity         string
	Decision          *IRDecisionSpec
}

func (o *IROutputContract) Clone() *IROutputContract {
	if o == nil {
		return nil
	}
	cp := *o
	if o.Schema != nil {
		cp.Schema = DeepCopyBody(o.Schema)
	}
	if o.Strict != nil {
		v := *o.Strict
		cp.Strict = &v
	}
	cp.Decision = o.Decision.Clone()
	return &cp
}

// IRReasoningConfig represents cross-protocol thinking/reasoning budget & effort controls.
type IRReasoningConfig struct {
	Mode             string // "enabled", "adaptive", "disabled", "effort"
	Effort           string // "none", "minimal", "low", "medium", "high", "xhigh"
	BudgetTokens     *int
	Summary          string // "auto", "concise", "detailed"
	IncludeThoughts  *bool
	IncludeEncrypted bool
}

func (r *IRReasoningConfig) Clone() *IRReasoningConfig {
	if r == nil {
		return nil
	}
	cp := *r
	if r.BudgetTokens != nil {
		v := *r.BudgetTokens
		cp.BudgetTokens = &v
	}
	if r.IncludeThoughts != nil {
		v := *r.IncludeThoughts
		cp.IncludeThoughts = &v
	}
	return &cp
}

// IRSampling holds canonical generation & sampling controls.
type IRSampling struct {
	MaxOutputTokens   *int
	Temperature       *float64
	TopP              *float64
	TopK              *int
	StopSequences     []string
	ParallelToolCalls *bool
	PresencePenalty   *float64
	FrequencyPenalty  *float64
	Seed              *int64
	Reasoning         *IRReasoningConfig
}

func (s IRSampling) Clone() IRSampling {
	cp := s
	if s.MaxOutputTokens != nil {
		v := *s.MaxOutputTokens
		cp.MaxOutputTokens = &v
	}
	if s.Temperature != nil {
		v := *s.Temperature
		cp.Temperature = &v
	}
	if s.TopP != nil {
		v := *s.TopP
		cp.TopP = &v
	}
	if s.TopK != nil {
		v := *s.TopK
		cp.TopK = &v
	}
	if s.StopSequences != nil {
		cp.StopSequences = slices.Clone(s.StopSequences)
	}
	if s.ParallelToolCalls != nil {
		v := *s.ParallelToolCalls
		cp.ParallelToolCalls = &v
	}
	if s.PresencePenalty != nil {
		v := *s.PresencePenalty
		cp.PresencePenalty = &v
	}
	if s.FrequencyPenalty != nil {
		v := *s.FrequencyPenalty
		cp.FrequencyPenalty = &v
	}
	if s.Seed != nil {
		v := *s.Seed
		cp.Seed = &v
	}
	cp.Reasoning = s.Reasoning.Clone()
	return cp
}

// IRStrictField marks a dialect-specific semantic attribute that is safe on
// same-dialect targets (Origin == Target) but MUST fail closed with
// ErrRequestTranslation on cross-dialect targets (Origin != Target).
type IRStrictField struct {
	Name    string
	Feature string
	Code    string
	Reason  string
}

// DialectExt is the dialect-scoped lossless extension bag (.agents/rules/protocol.md P6).
type DialectExt struct {
	Origin           Protocol
	OriginVendor     string
	Headers          map[string]string
	SafeFields       map[string]any
	VendorFields     map[string]any
	StrictFields     []IRStrictField
	CosmeticWarnings []string
}

func (e DialectExt) Clone() DialectExt {
	cp := DialectExt{
		Origin:       e.Origin,
		OriginVendor: e.OriginVendor,
	}
	if e.Headers != nil {
		cp.Headers = maps.Clone(e.Headers)
	}
	if e.SafeFields != nil {
		cp.SafeFields = DeepCopyBody(e.SafeFields)
	}
	if e.VendorFields != nil {
		cp.VendorFields = DeepCopyBody(e.VendorFields)
	}
	if e.StrictFields != nil {
		cp.StrictFields = slices.Clone(e.StrictFields)
	}
	if e.CosmeticWarnings != nil {
		cp.CosmeticWarnings = slices.Clone(e.CosmeticWarnings)
	}
	return cp
}

// CanonicalRequest is the single intermediate representation for all generation
// protocols and POST /v1/decisions.
type CanonicalRequest struct {
	OriginProtocol     Protocol
	PublicModel        string
	Stream             bool
	IncludeStreamUsage bool

	System     []IRPart
	Turns      []IRTurn
	Tools      []IRTool
	ToolChoice *IRToolChoice
	Output     *IROutputContract
	Sampling   IRSampling
	TopCache   *IRCacheHint

	User     string
	Metadata map[string]string

	// Security & replayability flags extracted deterministically at decode time.
	ProhibitedStateRefs []string
	HasServerStateItems bool
	HasHostedTools      bool

	Ext DialectExt
}

// Clone returns a deep copy of CanonicalRequest safe for candidate-scoped mutation.
func (r *CanonicalRequest) Clone() *CanonicalRequest {
	if r == nil {
		return nil
	}
	cp := *r
	cp.System = cloneParts(r.System)
	if r.Turns != nil {
		cp.Turns = make([]IRTurn, len(r.Turns))
		for i, t := range r.Turns {
			cp.Turns[i] = t.Clone()
		}
	}
	cp.Tools = cloneTools(r.Tools)
	cp.ToolChoice = r.ToolChoice.Clone()
	cp.Output = r.Output.Clone()
	cp.Sampling = r.Sampling.Clone()
	cp.TopCache = r.TopCache.Clone()
	if r.Metadata != nil {
		cp.Metadata = maps.Clone(r.Metadata)
	}
	if r.ProhibitedStateRefs != nil {
		cp.ProhibitedStateRefs = slices.Clone(r.ProhibitedStateRefs)
	}
	cp.Ext = r.Ext.Clone()
	return &cp
}

// IRStopReason normalizes completion finish/stop reasons across all four protocols.
type IRStopReason string

const (
	StopEndTurn       IRStopReason = "end_turn"
	StopMaxTokens     IRStopReason = "max_tokens"
	StopToolCalls     IRStopReason = "tool_calls"
	StopContentFilter IRStopReason = "content_filter"
	StopPauseTurn     IRStopReason = "pause_turn"
	StopIncomplete    IRStopReason = "incomplete"
	StopFailed        IRStopReason = "failed"
	StopCancelled     IRStopReason = "cancelled"
)

// CanonicalResponse is the unified non-streaming response representation.
type CanonicalResponse struct {
	OriginProtocol   Protocol
	ID               string
	Model            string
	CreatedAt        int64
	Parts            []IRPart
	StopReason       IRStopReason
	StopSequence     string
	IncompleteReason string
	Usage            pricing.Usage
	ReasoningTokens  *float64
	RawUsage         map[string]any
	RawBytes         []byte
	Ext              DialectExt
}

// AssistantText concatenates all non-refusal PartText segments in Parts.
func (r *CanonicalResponse) AssistantText() string {
	if r == nil {
		return ""
	}
	var b strings.Builder
	for _, p := range r.Parts {
		if p.Kind == PartText && !p.Refusal {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// IRDecodeOptions 为协议解码提供可选的供应商上下文与声明式无状态参数白名单。
type IRDecodeOptions struct {
	OriginVendor     string
	AllowedParams    []string
	VendorOnlyParams []string
}

// ProtocolCodecWithDecodeOptions 支持接收声明式扩展参数配置的解码器可选接口。
type ProtocolCodecWithDecodeOptions interface {
	ProtocolCodec
	DecodeRequestWithOptions(body map[string]any, headers http.Header, opts IRDecodeOptions) (*CanonicalRequest, error)
}

// DecodeCanonicalRequest 按协议解析入口请求体；若解码器实现了选项接口则注入声明式参数规则。
func DecodeCanonicalRequest(proto Protocol, body map[string]any, headers http.Header, opts IRDecodeOptions) (*CanonicalRequest, error) {
	codec, ok := LookupProtocolCodec(proto)
	if !ok {
		return nil, NewTranslationError("unsupported protocol " + string(proto))
	}
	if extCodec, hasOpts := codec.(ProtocolCodecWithDecodeOptions); hasOpts {
		return extCodec.DecodeRequestWithOptions(body, headers, opts)
	}
	return codec.DecodeRequest(body, headers)
}

// IREncodeOptions supplies target candidate context when encoding a CanonicalRequest.
type IREncodeOptions struct {
	UpstreamModel           string
	UpstreamVendor          string
	AllowedParams           []string
	VendorOnlyParams        []string
	FallbackMaxTokens       int
	AutoCacheBreakpoints    *bool
	ReasoningScope          ReasoningScope
	OmitFailureResponse     bool
	RestoreReasoningHistory bool
}

// IRCodecState holds per-attempt reversible bijections (ToolCallID and Namespace
// tool flattening) shared between outbound request encoding and inbound response decoding.
type IRCodecState struct {
	OriginProtocol      Protocol
	TargetProtocol      Protocol
	OriginVendor        string
	TargetVendor        string
	PublicModel         string
	UpstreamModel       string
	Stream              bool
	IncludeUsage        bool
	OmitFailureResponse bool
	CustomTools         map[string]bool
	ToolIDs             *ToolIDCodec
	Namespaces          *NamespaceToolCodec
}

func (s *IRCodecState) modelName() string {
	if s != nil && s.PublicModel != "" {
		return s.PublicModel
	}
	if s != nil {
		return s.UpstreamModel
	}
	return ""
}

func (s *IRCodecState) sealFamily(defaultFamily string) string {
	if s != nil && s.TargetVendor != "" {
		return s.TargetVendor
	}
	return defaultFamily
}

// IREncodedPlan bundles the encoded upstream wire payload, headers, and reversible codec state.
type IREncodedPlan struct {
	Body     map[string]any
	Headers  http.Header
	State    *IRCodecState
	Warnings []string
}

// ProtocolCodec is the symmetric codec contract implemented once per wire protocol (2N + 1).
type ProtocolCodec interface {
	Protocol() Protocol
	DecodeRequest(body map[string]any, headers http.Header) (*CanonicalRequest, error)
	EncodeRequest(ir *CanonicalRequest, opts IREncodeOptions) (*IREncodedPlan, error)
	DecodeResponse(ctx context.Context, raw []byte, state *IRCodecState) (*CanonicalResponse, error)
	EncodeResponse(resp *CanonicalResponse, state *IRCodecState) ([]byte, error)
	DecodeStream(ctx context.Context, r io.Reader, state *IRCodecState, emit func(CanonicalStreamEvent) error) (pricing.Usage, error)
	NewStreamEncoder(w http.ResponseWriter, state *IRCodecState) IRStreamEncoder
}

var (
	codecRegistryMu sync.RWMutex
	codecRegistry   = map[Protocol]ProtocolCodec{}
)

// RegisterProtocolCodec registers a symmetric ProtocolCodec in the canonical hub.
func RegisterProtocolCodec(c ProtocolCodec) {
	if c == nil {
		return
	}
	codecRegistryMu.Lock()
	codecRegistry[c.Protocol()] = c
	codecRegistryMu.Unlock()
}

// LookupProtocolCodec resolves a registered ProtocolCodec by protocol name.
func LookupProtocolCodec(proto Protocol) (ProtocolCodec, bool) {
	norm := NormalizeProtocol(string(proto))
	if norm == ProtocolMock {
		norm = ProtocolChat
	}
	codecRegistryMu.RLock()
	c, ok := codecRegistry[norm]
	codecRegistryMu.RUnlock()
	return c, ok
}
