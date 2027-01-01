package meter

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/db"
	"github.com/caoergou/tollarch/internal/quota/cost"
	"github.com/caoergou/tollarch/internal/quota/hold"
)

const (
	sqliteFixedTimeLayout = "2006-01-02T15:04:05.000000000Z"
)

var (
	// ErrAttemptNotFound indicates no ledger row exists for the given attempt ID.
	ErrAttemptNotFound = errors.New("ledger attempt not found")
	// ErrAttemptAlreadySettled indicates SettleAttempt targeted a row no longer in pending state (INV-05).
	ErrAttemptAlreadySettled = errors.New("ledger attempt is already settled")
	// ErrInvalidSettlementStatus indicates a settlement status outside the permitted outcome set.
	ErrInvalidSettlementStatus = errors.New("invalid settlement status")
)

// LedgerStore abstracts transactional SQLite persistence so internal/meter avoids
// a circular import with internal/access. *access.SQLiteStore and access.Store
// satisfy LedgerStore directly.
type LedgerStore interface {
	WithTx(ctx context.Context, fn func(*sql.Tx) error) error
}

// AttemptIntent describes a pre-egress attempt row written before contacting any upstream.
type AttemptIntent struct {
	ID             string
	RequestID      string
	UserID         string
	KeyID          string
	KeyName        string
	Client         string
	Capability     string
	Plugin         string
	ChannelID      string
	DeploymentID   string
	RequestedModel string
	SlotRevision   int64  `json:"slot_revision,omitempty"`
	SessionKeyHash string `json:"session_key_hash,omitempty"`
	SessionSource  string `json:"session_source,omitempty"`
	UpstreamModel  string
	Protocol       string
	QuotaExempt    bool
	PrincipalKind  *string
	BillingGroupID *string
	RunID          *string
	CreatedAt      time.Time
}

// AttemptSettlement completes a pending attempt intent after the upstream call finishes.
type AttemptSettlement struct {
	ID     string
	Status string // succeeded | ok | failed | error | aborted | unknown
	// 可选的最终应答候选归属字段；切备后用于覆盖预出站意图记录的首选部署归属。
	Capability       string
	Plugin           string
	ChannelID        string
	DeploymentID     string
	UpstreamModel    string
	Protocol         string
	HTTPStatus       *int
	InputTokens      *int64
	OutputTokens     *int64
	CacheReadTokens  *int64
	CacheWriteTokens *int64
	Microdollars     *int64
	Currency         string
	PriceSource      string // see KnownPriceSource; unknown without a price
	CostPending      bool
	CostEstimated    bool
	LatencyMS        int64
	ErrorCode        string
	Refusal          *cost.Refusal `json:"-"`
	Dims             []Dim
	Attempts         []Attempt
	Skipped          []SkippedChannel
	SettledAt        time.Time

	PricingVersion       string
	BilledServiceTier    string
	ContextTierApplied   int
	NativeCurrency       string
	NativeCostMicros     int64
	FXRateBps            int64
	SettledCostMicros    int64
	OrgShareBps          int
	ExplicitZeroOrgShare bool
	// UserID is an optional member-lock hint for PostgreSQL SettleAttempt; when
	// empty, SettleAttempt falls back to WithAttemptTx to look up user_id first.
	UserID string
}

// LedgerEvent represents a persisted row in ledger_events.
type LedgerEvent struct {
	ID               string     `json:"id"`
	RequestID        string     `json:"request_id"`
	UserID           string     `json:"user_id"`
	KeyID            string     `json:"key_id,omitempty"`
	KeyName          string     `json:"key_name,omitempty"`
	Client           string     `json:"client,omitempty"`
	Capability       string     `json:"capability,omitempty"`
	Plugin           string     `json:"plugin,omitempty"`
	ChannelID        string     `json:"channel_id,omitempty"`
	DeploymentID     string     `json:"deployment_id,omitempty"`
	RequestedModel   string     `json:"requested_model,omitempty"`
	SlotRevision     int64      `json:"slot_revision,omitempty"`
	SessionKeyHash   string     `json:"session_key_hash,omitempty"`
	SessionSource    string     `json:"session_source,omitempty"`
	UpstreamModel    string     `json:"upstream_model,omitempty"`
	Protocol         string     `json:"protocol,omitempty"`
	Status           string     `json:"status"`
	HTTPStatus       *int       `json:"http_status,omitempty"`
	InputTokens      *int64     `json:"input_tokens,omitempty"`
	OutputTokens     *int64     `json:"output_tokens,omitempty"`
	CacheReadTokens  *int64     `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens *int64     `json:"cache_write_tokens,omitempty"`
	Microdollars     *int64     `json:"microdollars,omitempty"`
	Currency         string     `json:"currency,omitempty"`
	PriceSource      string     `json:"price_source"`
	CostPending      bool       `json:"cost_pending"`
	CostEstimated    bool       `json:"cost_estimated,omitempty"`
	QuotaExempt      bool       `json:"quota_exempt,omitempty"`
	LatencyMS        int64      `json:"latency_ms"`
	ErrorCode        string     `json:"error_code,omitempty"`
	DimsJSON         string     `json:"dims_json"`
	AttemptsJSON     string     `json:"attempts_json"`
	SkippedJSON      string     `json:"skipped_json"`
	PrincipalKind    *string    `json:"principal_kind,omitempty"`
	BillingGroupID   *string    `json:"billing_group_id,omitempty"`
	RunID            *string    `json:"run_id,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	SettledAt        *time.Time `json:"settled_at,omitempty"`

	Refusal *cost.Refusal `json:"-"`

	PricingVersion     string `json:"pricing_version,omitempty"`
	BilledServiceTier  string `json:"billed_service_tier,omitempty"`
	ContextTierApplied int    `json:"context_tier_applied,omitempty"`
	NativeCurrency     string `json:"native_currency,omitempty"`
	NativeCostMicros   int64  `json:"native_cost_micros,omitempty"`
	FXRateBps          int64  `json:"fx_rate_bps,omitempty"`
	SettledCostMicros  int64  `json:"settled_cost_micros,omitempty"`
	OrgShareBps        int    `json:"org_share_bps,omitempty"`
}

// A later candidate can refuse after an attempt. The existing intent then
// carries both the outcome of the attempt and the refusal.
func refusalFor(status string, r *cost.Refusal) *cost.Refusal {
	if !r.Valid() {
		return nil
	}
	switch status {
	case "denied", "error", "failed", "aborted", "unknown":
		return copyRefusal(r)
	default:
		return nil
	}
}

// Only a budget refusal uses raw_json now. Select this envelope alone so
// old copies of entire rows stay out of memory.
const refusalPrefix = `{"tollarch_budget_refusal_v1":`

func encodeRefusal(r *cost.Refusal) string {
	if !r.Valid() {
		return ""
	}
	b, err := json.Marshal(r)
	if err != nil {
		return ""
	}
	return refusalPrefix + string(b) + "}"
}

func decodeRefusal(raw string) *cost.Refusal {
	if !strings.HasPrefix(raw, refusalPrefix) || !strings.HasSuffix(raw, "}") {
		return nil
	}
	// Require the exact representation we write. This rejects duplicate
	// fields, extra keys and invalid facts even if Unmarshal accepts them.
	var r cost.Refusal
	if json.Unmarshal([]byte(raw[len(refusalPrefix):len(raw)-1]), &r) != nil || encodeRefusal(&r) != raw {
		return nil
	}
	return &r
}

// The in-memory ledger must keep its own copy of the amounts even when
// the caller subsequently edits a limit or a reader redacts a snapshot.
func copyRefusal(r *cost.Refusal) *cost.Refusal {
	if r == nil {
		return nil
	}
	out := *r
	out.SpentMicros = copyInt64Ptr(r.SpentMicros)
	out.HeldMicros = copyInt64Ptr(r.HeldMicros)
	out.NeededMicros = copyInt64Ptr(r.NeededMicros)
	out.LimitMicros = copyInt64Ptr(r.LimitMicros)
	return &out
}

// UsageFilter filters persisted ledger events.
type UsageFilter struct {
	UserID         string
	UserIDs        []string // optional principal allowlist
	KeyID          string   // one personal key's rows
	Key            string   // matches key_id or key_name
	SessionKeyHash string
	RequestID      string
	EventIDs       []string // rows by their own ID
	Capability     string
	DeploymentID   string
	ChannelID      string
	Model          string // matches requested_model or upstream_model
	Status         string
	BillingGroupID string
	RunID          string
	From           time.Time
	To             time.Time
	AfterCreatedAt time.Time // exclusive lower bound for ascending keyset cursor
	AfterID        string    // tie-breaker for AfterCreatedAt
	Limit          int       // <= 0 returns all matching rows
	Personal       bool      // leaves out provider tests
	CostPending    bool      // only finished, not exempt rows without a settled cost: those that a spending limit can miss. EachOutline then reads less, see there
	Unsettled      bool      // incomplete costs, including running rows and excluded fees
	Evidence       bool      // no filter: EachOutline also reads what a verdict on the cost or on a provider needs
}

// requestStore lets the writes of requests run beside each other on PostgreSQL.
// The callbacks must use the context that they get.
type requestStore interface {
	WithUnorderedTx(ctx context.Context, fn func(context.Context, *sql.Tx) error) error
	WithAttemptTx(ctx context.Context, attemptID string, fn func(context.Context, *sql.Tx) error) error
}

// beginTx records an uncharged attempt. On PostgreSQL its shared store lock
// keeps the binding stable until the intent is visible to a slot writer,
// which takes that lock exclusively. It reads nothing of other requests.
func beginTx(ctx context.Context, st LedgerStore, fn func(context.Context, *sql.Tx) error) error {
	if rs, ok := st.(requestStore); ok && storeDialect(st) == db.DialectPostgres {
		return rs.WithUnorderedTx(ctx, fn)
	}
	return st.WithTx(ctx, func(tx *sql.Tx) error { return fn(ctx, tx) })
}

// settleTx runs the write that ends an attempt and its hold.
func settleTx(ctx context.Context, st LedgerStore, attemptID string, fn func(context.Context, *sql.Tx) error) error {
	if rs, ok := st.(requestStore); ok && storeDialect(st) == db.DialectPostgres {
		return rs.WithAttemptTx(ctx, attemptID, fn)
	}
	return st.WithTx(ctx, func(tx *sql.Tx) error { return fn(ctx, tx) })
}

func storeDialect(st LedgerStore) db.Dialect {
	if dp, ok := st.(interface{ Dialect() db.Dialect }); ok {
		if d := dp.Dialect(); d.Valid() {
			return d
		}
	}
	return db.DialectSQLite
}

func isNilStore(st LedgerStore) bool {
	if st == nil {
		return true
	}
	v := reflect.ValueOf(st)
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Slice, reflect.Map, reflect.Func, reflect.Chan:
		return v.IsNil()
	default:
		return false
	}
}

// NewWithStore creates a ledger backed by st (such as g.Access.Store()).
// When st is nil, it returns an in-memory ledger via New().
func NewWithStore(st LedgerStore) (*Ledger, error) {
	l := New()
	if isNilStore(st) {
		return l, nil
	}
	if err := l.AttachStore(st); err != nil {
		return nil, err
	}
	return l, nil
}

// AttachStore binds the SQLite/PostgreSQL store at startup, drops any prior
// in-memory mirror, and recovers interrupted intents.
func (l *Ledger) AttachStore(st LedgerStore) error {
	if isNilStore(st) {
		l.mu.Lock()
		l.store, l.exchanges = nil, nil
		l.mu.Unlock()
		return nil
	}

	l.mu.Lock()
	l.store = st
	l.rows, l.exchanges = nil, nil
	l.spend = map[string]Spend{}
	l.memEvents = map[string]LedgerEvent{}
	l.memOrder, l.memSources = nil, nil
	l.mu.Unlock()

	ctx := context.Background()
	// 独占存储在启动时没有在途请求，遗留意图的上游结果无法确认。
	// PostgreSQL 可能有多副本：别的副本此刻可能有在途的 pending 行，不能无条件把它们打成
	// unknown（会让对方结算失败、真实花费漏记）。只回收早于预留期且预留已不再生效的陈旧行；
	// 在途超过 24 小时的请求会续期其预留，新近的 pending 行可能属于别的副本，都不动。
	d := storeDialect(st)
	where := `WHERE status = 'pending'`
	args := []any{formatTimeRFC3339Nano(time.Now())}
	if d == db.DialectPostgres {
		where += ` AND created_at < ? AND NOT EXISTS (
			SELECT 1 FROM quota_reservations r WHERE r.request_id = ledger_events.request_id AND r.` + hold.Live + `)`
		args = append(args, hold.Timestamp(time.Now().Add(-hold.Duration)), hold.Timestamp(time.Now()))
	}
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, db.Rebind(d, `
			UPDATE ledger_events
			SET status = 'unknown', microdollars = NULL, currency = '',
			    price_source = 'unknown', cost_pending = 1, cost_estimated = 0,
			    error_code = 'settlement_interrupted', settled_at = ?
			`+where), args...)
		return err
	}); err != nil {
		return fmt.Errorf("recover interrupted ledger intents: %w", err)
	}
	return nil
}

func (l *Ledger) attachedStore() LedgerStore {
	l.mu.RLock()
	st := l.store
	l.mu.RUnlock()
	return st
}

// HasStore reports whether an external LedgerStore is currently bound to the ledger.
func (l *Ledger) HasStore() bool {
	return l != nil && l.attachedStore() != nil
}

type billingGroupKey struct{}

func WithBillingGroup(ctx context.Context, group string) context.Context {
	if group == "" {
		return ctx
	}
	return context.WithValue(ctx, billingGroupKey{}, group)
}

// BillingAttribution supplies the request snapshot and opaque task correlation ID.
func BillingAttribution(ctx context.Context, taskHash string) (billingGroupID, runID *string) {
	if group, ok := ctx.Value(billingGroupKey{}).(string); ok {
		billingGroupID = &group
	}
	if taskHash != "" {
		runID = &taskHash
	}
	return billingGroupID, runID
}

var errAttemptUserMismatch = errors.New("ledger attempt belongs to another user")

type memberAttemptStore interface {
	WithMemberAttemptTx(ctx context.Context, userID string, fn func(context.Context, *sql.Tx) error) error
}

type settledReservationDeductor interface {
	DeductSettledReservation(ctx context.Context, tx *sql.Tx, o hold.SettledOutcome) error
}

// SharesStore reports whether l is attached to the exact same underlying store
// instance as st, so callers can safely fold BeginAttemptTx into an open tx.
// Wrapped stores (such as test counters or error injectors) return false.
func (l *Ledger) SharesStore(st LedgerStore) bool {
	if l == nil || isNilStore(st) {
		return false
	}
	attached := l.attachedStore()
	if isNilStore(attached) {
		return false
	}
	rt := reflect.TypeOf(st)
	if reflect.TypeOf(attached) != rt || rt.Kind() != reflect.Pointer {
		return false
	}
	return attached == st
}

func sanitizeTokenInput(next *int64) (has int, val int64, bad bool) {
	if next == nil {
		return 0, 0, false
	}
	if *next < 0 {
		return 0, 0, true
	}
	return 1, *next, false
}

func prepareAttemptEvent(ctx context.Context, intent AttemptIntent) (LedgerEvent, error) {
	if strings.TrimSpace(intent.RequestID) == "" {
		return LedgerEvent{}, errors.New("request_id is required for attempt intent")
	}
	if intent.ID == "" {
		intent.ID = "att_" + randomHexID(8)
	}
	if intent.CreatedAt.IsZero() {
		intent.CreatedAt = time.Now().UTC()
	} else {
		intent.CreatedAt = intent.CreatedAt.UTC()
	}

	billingGroupID, runID := BillingAttribution(ctx, intent.SessionKeyHash)
	if intent.BillingGroupID == nil {
		intent.BillingGroupID = billingGroupID
	}
	if intent.RunID == nil {
		intent.RunID = runID
	}

	return LedgerEvent{
		ID:             intent.ID,
		RequestID:      intent.RequestID,
		UserID:         intent.UserID,
		KeyID:          intent.KeyID,
		KeyName:        intent.KeyName,
		Client:         intent.Client,
		Capability:     intent.Capability,
		Plugin:         intent.Plugin,
		ChannelID:      intent.ChannelID,
		DeploymentID:   intent.DeploymentID,
		RequestedModel: intent.RequestedModel,
		SlotRevision:   intent.SlotRevision,
		SessionKeyHash: intent.SessionKeyHash,
		SessionSource:  intent.SessionSource,
		UpstreamModel:  intent.UpstreamModel,
		Protocol:       intent.Protocol,
		Status:         "pending",
		PriceSource:    "unknown",
		CostPending:    true,
		QuotaExempt:    intent.QuotaExempt,
		DimsJSON:       "[]",
		AttemptsJSON:   "[]",
		SkippedJSON:    "[]",
		PrincipalKind:  copyStringPtr(intent.PrincipalKind),
		BillingGroupID: copyStringPtr(intent.BillingGroupID),
		RunID:          copyStringPtr(intent.RunID),
		CreatedAt:      intent.CreatedAt,
	}, nil
}

func beginAttemptInTx(ctx context.Context, st LedgerStore, tx *sql.Tx, ev LedgerEvent, upload *Upload, source Source) error {
	if ev.SlotRevision != 0 {
		slots, ok := st.(interface {
			CheckSlotRevisionTx(context.Context, *sql.Tx, string, int64) error
		})
		if !ok {
			return errors.New("cannot verify model slot revision")
		}
		if err := slots.CheckSlotRevisionTx(ctx, tx, ev.RequestedModel, ev.SlotRevision); err != nil {
			return err
		}
	}
	d := storeDialect(st)
	at := formatTimeRFC3339Nano(ev.CreatedAt)
	if d == db.DialectPostgres {
		var uploadBytes, uploadMS int64
		hasUpload := upload != nil
		if hasUpload {
			uploadBytes, uploadMS = upload.Bytes, upload.MS
		}
		_, err := tx.ExecContext(ctx, `
			WITH ev AS (
				INSERT INTO ledger_events (
					id, request_id, user_id, key_id, key_name, client, capability, plugin,
					channel_id, deployment_id, requested_model, slot_revision, session_key_hash, session_source, upstream_model, protocol,
					status, microdollars, price_source, cost_pending,
					principal_kind, billing_group_id, run_id, created_at, quota_exempt
				) VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), $7, $8, $9, $10, $11, $12, NULLIF($13, ''), NULLIF($14, ''), $15, $16, 'pending', NULL, 'unknown', 1, $17, $18, $19, $20, $21)
			), org AS (
				INSERT INTO request_origins (request_id, origin, tested, created_at)
				SELECT $2, $22, '', $20 WHERE $22 <> ''
				ON CONFLICT(request_id) DO NOTHING
			), src AS (
				INSERT INTO request_sources (request_id, client_ip, client_version, created_at)
				SELECT $2, NULLIF($23, ''), $24, $20 WHERE $23 <> '' OR $24 <> ''
				ON CONFLICT(request_id) DO NOTHING
			)
			INSERT INTO request_uploads (request_id, body_bytes, body_ms, created_at)
			SELECT $2, $25, $26, $20 WHERE $27
			ON CONFLICT(request_id) DO NOTHING
		`,
			ev.ID, ev.RequestID, ev.UserID, ev.KeyID, ev.KeyName, ev.Client, ev.Capability, ev.Plugin,
			ev.ChannelID, ev.DeploymentID, ev.RequestedModel, ev.SlotRevision, ev.SessionKeyHash, ev.SessionSource, ev.UpstreamModel, ev.Protocol,
			ev.PrincipalKind, ev.BillingGroupID, ev.RunID, at, boolToInt(ev.QuotaExempt),
			source.Origin, source.IP, source.Version, uploadBytes, uploadMS, hasUpload,
		)
		return err
	}
	_, err := tx.ExecContext(ctx, db.Rebind(d, `
		INSERT INTO ledger_events (
			id, request_id, user_id, key_id, key_name, client, capability, plugin,
			channel_id, deployment_id, requested_model, slot_revision, session_key_hash, session_source, upstream_model, protocol,
			status, microdollars, price_source, cost_pending,
			principal_kind, billing_group_id, run_id, created_at, quota_exempt
		) VALUES (?, ?, ?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?, ?, 'pending', NULL, 'unknown', 1, ?, ?, ?, ?, ?)
	`),
		ev.ID, ev.RequestID, ev.UserID, ev.KeyID, ev.KeyName, ev.Client, ev.Capability, ev.Plugin,
		ev.ChannelID, ev.DeploymentID, ev.RequestedModel, ev.SlotRevision, ev.SessionKeyHash, ev.SessionSource, ev.UpstreamModel, ev.Protocol,
		ev.PrincipalKind, ev.BillingGroupID, ev.RunID, at, boolToInt(ev.QuotaExempt),
	)
	if err != nil {
		return err
	}
	if err := insertSourceTx(ctx, d, tx, ev, source, ""); err != nil {
		return err
	}
	return insertUploadTx(ctx, d, tx, ev, upload)
}

// BeginAttemptTx records a pre-egress attempt intent inside the caller's open
// database transaction on the same store attached to l.
func (l *Ledger) BeginAttemptTx(ctx context.Context, tx *sql.Tx, intent AttemptIntent) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	st := l.attachedStore()
	if st == nil || tx == nil {
		return "", errors.New("ledger store transaction is required")
	}
	ev, err := prepareAttemptEvent(ctx, intent)
	if err != nil {
		return "", err
	}
	if err := beginAttemptInTx(ctx, st, tx, ev, UploadFrom(ctx), SourceFrom(ctx)); err != nil {
		return "", err
	}
	return ev.ID, nil
}

// BeginAttempt records a pre-egress attempt intent with status "pending" and NULL microdollars.
func (l *Ledger) BeginAttempt(ctx context.Context, intent AttemptIntent) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ev, err := prepareAttemptEvent(ctx, intent)
	if err != nil {
		return "", err
	}

	upload, source := UploadFrom(ctx), SourceFrom(ctx)
	if st := l.attachedStore(); st != nil {
		err := beginTx(ctx, st, func(ctx context.Context, tx *sql.Tx) error {
			return beginAttemptInTx(ctx, st, tx, ev, upload, source)
		})
		if err != nil {
			return "", err
		}
		return ev.ID, nil
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.memEvents == nil {
		l.memEvents = map[string]LedgerEvent{}
	}
	if _, exists := l.memEvents[ev.ID]; exists {
		return "", fmt.Errorf("duplicate attempt intent id %q", ev.ID)
	}
	l.memEvents[ev.ID] = ev
	l.memOrder = append(l.memOrder, ev.ID)
	l.keepSource(ev.RequestID, source, ev.CreatedAt)
	if upload != nil {
		if l.memUploads == nil {
			l.memUploads = map[string]*Upload{}
		}
		l.memUploads[ev.RequestID] = upload
	}
	return ev.ID, nil
}

// SettleAttempt synchronously settles a previously created pending attempt intent.
// Unknown prices, aborted/unknown outcomes, or invalid/negative token counts keep
// microdollars as nil/NULL and cost_pending=true (INV-03, INV-04). Duplicate
// settlements are rejected with ErrAttemptAlreadySettled (INV-05).
func (l *Ledger) SettleAttempt(ctx context.Context, s AttemptSettlement) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(s.ID) == "" {
		return ErrAttemptNotFound
	}
	if !isValidSettlementStatus(s.Status) {
		return fmt.Errorf("%w: %q", ErrInvalidSettlementStatus, s.Status)
	}
	s.Refusal = refusalFor(s.Status, s.Refusal)
	if s.SettledAt.IsZero() {
		s.SettledAt = time.Now().UTC()
	} else {
		s.SettledAt = s.SettledAt.UTC()
	}

	dims := s.Dims
	if dims == nil {
		dims = []Dim{}
	}
	dimsJSON, err := json.Marshal(dims)
	if err != nil {
		return err
	}
	attempts := s.Attempts
	if attempts == nil {
		attempts = []Attempt{}
	}
	attemptsJSON, err := json.Marshal(attempts)
	if err != nil {
		return err
	}
	skipped := s.Skipped
	if skipped == nil {
		skipped = []SkippedChannel{}
	}
	skippedJSON, err := json.Marshal(skipped)
	if err != nil {
		return err
	}

	if st := l.attachedStore(); st != nil {
		d := storeDialect(st)
		hasIn, inVal, inBad := sanitizeTokenInput(s.InputTokens)
		hasOut, outVal, outBad := sanitizeTokenInput(s.OutputTokens)
		hasCR, crVal, crBad := sanitizeTokenInput(s.CacheReadTokens)
		hasCW, cwVal, cwBad := sanitizeTokenInput(s.CacheWriteTokens)
		hasInvalidToken := inBad || outBad || crBad || cwBad

		microPtr, currency, priceSource, costPending := resolveSettlementCost(s, hasInvalidToken)
		snap := (FinancialSnapshot{
			PricingVersion:       s.PricingVersion,
			BilledServiceTier:    s.BilledServiceTier,
			ContextTierApplied:   s.ContextTierApplied,
			NativeCurrency:       s.NativeCurrency,
			NativeCostMicros:     s.NativeCostMicros,
			FXRateBps:            s.FXRateBps,
			SettledCostMicros:    s.SettledCostMicros,
			OrgShareBps:          s.OrgShareBps,
			ExplicitZeroOrgShare: s.ExplicitZeroOrgShare,
		}).Normalized(currency, microPtr, costPending)

		hasHTTP, httpVal := 0, 0
		if s.HTTPStatus != nil {
			hasHTTP, httpVal = 1, *s.HTTPStatus
		}
		settledAtStr := formatTimeRFC3339Nano(s.SettledAt)
		refusalEnc := encodeRefusal(s.Refusal)

		requestID := ""
		settleInTx := func(ctx context.Context, tx *sql.Tx, expectedUserID string) error {
			where := `WHERE id = ? AND status = 'pending'`
			// New pending rows have no estimate. Leave the column out of
			// the ordinary settlement write, including on SQLite where
			// each updated column requires an authorization callback.
			mark := ""
			if s.markEstimate(microPtr, costPending) {
				mark = ", cost_estimated = 1"
			}
			args := []any{
				s.Capability, s.Capability,
				s.Plugin, s.Plugin,
				s.ChannelID, s.ChannelID, s.DeploymentID, s.DeploymentID,
				s.DeploymentID, s.DeploymentID,
				s.UpstreamModel, s.UpstreamModel,
				s.Protocol, s.Protocol,
				s.Status,
				hasHTTP, httpVal,
				hasIn, inVal, inVal,
				hasOut, outVal, outVal,
				hasCR, crVal, crVal,
				hasCW, cwVal, cwVal,
				microPtr, currency, priceSource, boolToInt(costPending),
				s.LatencyMS, s.ErrorCode,
				string(dimsJSON), string(attemptsJSON), string(skippedJSON),
				refusalEnc,
				settledAtStr,
				snap.PricingVersion, snap.BilledServiceTier, snap.ContextTierApplied,
				snap.NativeCurrency, snap.NativeCostMicros, snap.FXRateBps, snap.SettledCostMicros, snap.OrgShareBps,
				s.ID,
			}
			if expectedUserID != "" {
				where += ` AND user_id = ?`
				args = append(args, expectedUserID)
			}
			var (
				cur               LedgerEvent
				curCreatedRaw     string
				curQuotaExemptInt int
				finalIn, finalOut sql.NullInt64
			)
			err := tx.QueryRowContext(ctx, db.Rebind(d, `
				UPDATE ledger_events
				SET capability = CASE WHEN ? <> '' THEN ? ELSE capability END,
				    plugin = CASE WHEN ? <> '' THEN ? ELSE plugin END,
				    channel_id = CASE WHEN ? <> '' THEN ? WHEN ? <> '' AND ? <> COALESCE(deployment_id, '') THEN '' ELSE channel_id END,
				    deployment_id = CASE WHEN ? <> '' THEN ? ELSE deployment_id END,
				    upstream_model = CASE WHEN ? <> '' THEN ? ELSE upstream_model END,
				    protocol = CASE WHEN ? <> '' THEN ? ELSE protocol END,
				    status = ?,
				    http_status = CASE WHEN ? = 1 THEN ? ELSE http_status END,
				    input_tokens = CASE WHEN ? = 1 THEN CASE WHEN input_tokens IS NULL OR ? > input_tokens THEN ? ELSE input_tokens END ELSE input_tokens END,
				    output_tokens = CASE WHEN ? = 1 THEN CASE WHEN output_tokens IS NULL OR ? > output_tokens THEN ? ELSE output_tokens END ELSE output_tokens END,
				    cache_read_tokens = CASE WHEN ? = 1 THEN CASE WHEN cache_read_tokens IS NULL OR ? > cache_read_tokens THEN ? ELSE cache_read_tokens END ELSE cache_read_tokens END,
				    cache_write_tokens = CASE WHEN ? = 1 THEN CASE WHEN cache_write_tokens IS NULL OR ? > cache_write_tokens THEN ? ELSE cache_write_tokens END ELSE cache_write_tokens END,
				    microdollars = ?,
				    currency = ?,
				    price_source = ?,
				    cost_pending = ?`+mark+`,
				    latency_ms = ?,
				    error_code = ?,
				    dims_json = ?,
				    attempts_json = ?,
				    skipped_json = ?,
				    raw_json = ?,
				    settled_at = ?,
				    pricing_version = ?,
				    billed_service_tier = ?,
				    context_tier_applied = ?,
				    native_currency = ?,
				    native_cost_micros = ?,
				    fx_rate_bps = ?,
				    settled_cost_micros = ?,
				    org_share_bps = ?
				`+where+`
				RETURNING request_id, user_id, created_at, quota_exempt, capability, input_tokens, output_tokens
			`), args...).Scan(&cur.RequestID, &cur.UserID, &curCreatedRaw, &curQuotaExemptInt, &cur.Capability, &finalIn, &finalOut)
			if errors.Is(err, sql.ErrNoRows) {
				var actualUserID, actualStatus string
				qerr := tx.QueryRowContext(ctx, db.Rebind(d, `SELECT user_id, status FROM ledger_events WHERE id = ?`), s.ID).Scan(&actualUserID, &actualStatus)
				if errors.Is(qerr, sql.ErrNoRows) {
					return ErrAttemptNotFound
				}
				if qerr != nil {
					return qerr
				}
				if actualStatus != "pending" {
					return ErrAttemptAlreadySettled
				}
				if expectedUserID != "" && actualUserID != expectedUserID {
					return errAttemptUserMismatch
				}
				return ErrAttemptAlreadySettled
			}
			if err != nil {
				return err
			}
			cur.QuotaExempt = curQuotaExemptInt != 0
			if parsed, perr := parseTimeFlexible(curCreatedRaw); perr == nil {
				cur.CreatedAt = parsed
			}

			outcome := hold.SettledOutcome{
				RequestID:       cur.RequestID,
				UserID:          cur.UserID,
				Status:          s.Status,
				PriceSource:     priceSource,
				HasMicros:       microPtr != nil,
				CostPending:     costPending,
				HasInputTokens:  finalIn.Valid,
				HasOutputTokens: finalOut.Valid,
				HasDims:         len(dims) > 0,
				SettledAt:       s.SettledAt,
			}
			shouldRollup := shouldRollupSettlement(cur.UserID, cur.Capability, s.Status, priceSource, costPending, cur.QuotaExempt, microPtr)
			rollupCur, rollupMicros := currency, int64(0)
			if microPtr != nil {
				rollupMicros = *microPtr
			}
			if snap.NativeCurrency != "" && snap.NativeCostMicros > 0 {
				rollupCur, rollupMicros = snap.NativeCurrency, snap.NativeCostMicros
			}
			settledDeductor, hasSettledDeductor := st.(settledReservationDeductor)
			if d == db.DialectPostgres && hasSettledDeductor && shouldRollup && rollupCur != "" && !cur.CreatedAt.IsZero() && outcome.ClearsHold() && outcome.RequestID != "" {
				if _, err := tx.ExecContext(ctx, `
					WITH rollup AS (
						INSERT INTO usage_window_rollups (scope_kind, scope_id, bucket_start, currency, settled_micros, request_count)
						VALUES ($1, $2, $3, $4, $5, 1)
						ON CONFLICT (scope_kind, scope_id, bucket_start, currency) DO UPDATE SET
							settled_micros = CASE WHEN usage_window_rollups.settled_micros < 0 OR usage_window_rollups.settled_micros <> CAST(usage_window_rollups.settled_micros AS BIGINT)
								THEN usage_window_rollups.settled_micros -- a damaged total must stay visible
								ELSE usage_window_rollups.settled_micros + excluded.settled_micros END,
							request_count = usage_window_rollups.request_count + 1
					)
					DELETE FROM quota_reservations
					WHERE request_id = $6 OR (expires_at <= $7 AND user_id = $8)
				`, "user", cur.UserID, RollupBucketStart(cur.CreatedAt), rollupCur, rollupMicros, outcome.RequestID, hold.Timestamp(time.Now()), outcome.UserID); err != nil {
					return err
				}
			} else {
				if shouldRollup {
					if err := upsertUsageRollupTx(ctx, d, tx, "user", cur.UserID, cur.CreatedAt, rollupCur, rollupMicros); err != nil {
						return err
					}
				}
				if hasSettledDeductor {
					if err := settledDeductor.DeductSettledReservation(ctx, tx, outcome); err != nil {
						return err
					}
				} else if reservations, ok := st.(interface {
					DeductReservation(context.Context, *sql.Tx, string) error
				}); ok {
					if err := reservations.DeductReservation(ctx, tx, s.ID); err != nil {
						return err
					}
				}
			}
			requestID = cur.RequestID
			return nil
		}

		var txErr error
		if s.UserID != "" && d == db.DialectPostgres {
			if ms, ok := st.(memberAttemptStore); ok {
				txErr = ms.WithMemberAttemptTx(ctx, s.UserID, func(ctx context.Context, tx *sql.Tx) error {
					return settleInTx(ctx, tx, s.UserID)
				})
				if errors.Is(txErr, errAttemptUserMismatch) {
					txErr = settleTx(ctx, st, s.ID, func(ctx context.Context, tx *sql.Tx) error {
						return settleInTx(ctx, tx, "")
					})
				}
			} else {
				txErr = settleTx(ctx, st, s.ID, func(ctx context.Context, tx *sql.Tx) error {
					return settleInTx(ctx, tx, "")
				})
			}
		} else {
			txErr = settleTx(ctx, st, s.ID, func(ctx context.Context, tx *sql.Tx) error {
				return settleInTx(ctx, tx, "")
			})
		}
		if txErr != nil {
			return txErr
		}
		l.storeExchanges(st, s.ID, requestID, s.Attempts)
		return nil
	}

	// Standalone in-memory mode (no SQLite store attached).
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.memEvents == nil {
		return ErrAttemptNotFound
	}
	cur, ok := l.memEvents[s.ID]
	if !ok {
		return ErrAttemptNotFound
	}
	if cur.Status != "pending" {
		return ErrAttemptAlreadySettled
	}
	inTok, inBad := monotonicTokenPtr(cur.InputTokens, s.InputTokens)
	outTok, outBad := monotonicTokenPtr(cur.OutputTokens, s.OutputTokens)
	crTok, crBad := monotonicTokenPtr(cur.CacheReadTokens, s.CacheReadTokens)
	cwTok, cwBad := monotonicTokenPtr(cur.CacheWriteTokens, s.CacheWriteTokens)
	microPtr, currency, priceSource, costPending := resolveSettlementCost(s, inBad || outBad || crBad || cwBad)
	snap := (FinancialSnapshot{
		PricingVersion:       s.PricingVersion,
		BilledServiceTier:    s.BilledServiceTier,
		ContextTierApplied:   s.ContextTierApplied,
		NativeCurrency:       s.NativeCurrency,
		NativeCostMicros:     s.NativeCostMicros,
		FXRateBps:            s.FXRateBps,
		SettledCostMicros:    s.SettledCostMicros,
		OrgShareBps:          s.OrgShareBps,
		ExplicitZeroOrgShare: s.ExplicitZeroOrgShare,
	}).Normalized(currency, microPtr, costPending)
	applySettlementAttribution(&cur, s)

	cur.Status = s.Status
	cur.PricingVersion = snap.PricingVersion
	cur.BilledServiceTier = snap.BilledServiceTier
	cur.ContextTierApplied = snap.ContextTierApplied
	cur.NativeCurrency = snap.NativeCurrency
	cur.NativeCostMicros = snap.NativeCostMicros
	cur.FXRateBps = snap.FXRateBps
	cur.SettledCostMicros = snap.SettledCostMicros
	cur.OrgShareBps = snap.OrgShareBps
	if s.HTTPStatus != nil {
		v := *s.HTTPStatus
		cur.HTTPStatus = &v
	}
	cur.InputTokens = inTok
	cur.OutputTokens = outTok
	cur.CacheReadTokens = crTok
	cur.CacheWriteTokens = cwTok
	cur.Microdollars = copyInt64Ptr(microPtr)
	cur.Currency = currency
	cur.PriceSource = priceSource
	cur.CostPending = costPending
	cur.CostEstimated = s.markEstimate(microPtr, costPending)
	cur.LatencyMS = s.LatencyMS
	cur.ErrorCode = s.ErrorCode
	cur.Refusal = s.Refusal
	cur.DimsJSON = string(dimsJSON)
	cur.AttemptsJSON = string(attemptsJSON)
	cur.SkippedJSON = string(skippedJSON)
	settledCopy := s.SettledAt
	cur.SettledAt = &settledCopy
	l.memEvents[s.ID] = cur
	row := eventToRow(cur)
	row.Origin = originOf(row.Capability, l.memSources[row.RequestID].Origin)
	l.keep(row)
	l.keepExchanges(cur.RequestID, s.Attempts)
	return nil
}

func (s AttemptSettlement) markEstimate(micros *int64, pending bool) bool {
	return s.CostEstimated && !pending && micros != nil && canMarkEstimate(*micros, s.Status, s.PriceSource, s.Dims, s.Attempts)
}

func isValidSettlementStatus(status string) bool {
	switch status {
	case "succeeded", "ok", "failed", "error", "aborted", "unknown":
		return true
	default:
		return false
	}
}

func resolveSettlementCost(s AttemptSettlement, hasInvalidToken bool) (micro *int64, currency, priceSource string, costPending bool) {
	microIn := s.Microdollars
	if microIn == nil && s.SettledCostMicros > 0 && !s.CostPending && !hasInvalidToken {
		v := s.SettledCostMicros
		microIn = &v
	}
	return cost.Resolve(s.Status, microIn, s.Currency, s.PriceSource, s.CostPending || hasInvalidToken)
}

// 解析结算时的最终归属列：用非空结算归属覆盖预出站意图中的首选部署信息；
// 当部署发生切换且新部署无父连接时清空旧 channel_id，未传入归属变更时保留初始归属。
func applySettlementAttribution(cur *LedgerEvent, s AttemptSettlement) {
	if s.Capability != "" {
		cur.Capability = s.Capability
	}
	if s.Plugin != "" {
		cur.Plugin = s.Plugin
	}
	if s.ChannelID != "" {
		cur.ChannelID = s.ChannelID
	} else if s.DeploymentID != "" && s.DeploymentID != cur.DeploymentID {
		cur.ChannelID = ""
	}
	if s.DeploymentID != "" {
		cur.DeploymentID = s.DeploymentID
	}
	if s.UpstreamModel != "" {
		cur.UpstreamModel = s.UpstreamModel
	}
	if s.Protocol != "" {
		cur.Protocol = s.Protocol
	}
}

// QueryHistory returns ledger events matching filter, ordered newest first.
// When a SQLite store is attached, full persisted history beyond the in-memory ring is queried.
func (l *Ledger) QueryHistory(ctx context.Context, filter UsageFilter) ([]LedgerEvent, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if st := l.attachedStore(); st != nil {
		return queryEventsFromStore(ctx, st, filter, false)
	}

	l.mu.RLock()
	defer l.mu.RUnlock()

	seenMemReq := map[string]struct{}{}
	var all []LedgerEvent
	for i := len(l.memOrder) - 1; i >= 0; i-- {
		ev := l.memEvents[l.memOrder[i]]
		if ev.RequestID != "" {
			seenMemReq[ev.RequestID] = struct{}{}
		}
		if matchesFilter(ev, filter) {
			ev.Refusal = copyRefusal(ev.Refusal)
			all = append(all, ev)
		}
	}
	for i := len(l.rows) - 1; i >= 0; i-- {
		r := l.rows[i]
		if r.RequestID != "" {
			if _, ok := seenMemReq[r.RequestID]; ok {
				continue
			}
		}
		ev := rowToEvent("", r)
		if matchesFilter(ev, filter) {
			all = append(all, ev)
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		ti := formatTimeRFC3339Nano(all[i].CreatedAt)
		tj := formatTimeRFC3339Nano(all[j].CreatedAt)
		if ti != tj {
			return ti > tj
		}
		return all[i].ID > all[j].ID
	})
	if filter.Limit > 0 && len(all) > filter.Limit {
		all = all[:filter.Limit]
	}
	return all, nil
}

// QueryHistoryAsc returns ledger events matching filter ordered oldest first
// by (created_at, id). It supports keyset pagination via AfterCreatedAt/AfterID.
func (l *Ledger) QueryHistoryAsc(ctx context.Context, filter UsageFilter) ([]LedgerEvent, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if st := l.attachedStore(); st != nil {
		return queryEventsFromStore(ctx, st, filter, true)
	}

	l.mu.RLock()
	defer l.mu.RUnlock()

	seenMemReq := map[string]struct{}{}
	var all []LedgerEvent
	for _, id := range l.memOrder {
		ev := l.memEvents[id]
		if ev.RequestID != "" {
			seenMemReq[ev.RequestID] = struct{}{}
		}
		if matchesFilter(ev, filter) {
			ev.Refusal = copyRefusal(ev.Refusal)
			all = append(all, ev)
		}
	}
	for _, r := range l.rows {
		if r.RequestID != "" {
			if _, ok := seenMemReq[r.RequestID]; ok {
				continue
			}
		}
		ev := rowToEvent("", r)
		if matchesFilter(ev, filter) {
			all = append(all, ev)
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		ti := formatTimeRFC3339Nano(all[i].CreatedAt)
		tj := formatTimeRFC3339Nano(all[j].CreatedAt)
		if ti != tj {
			return ti < tj
		}
		return all[i].ID < all[j].ID
	})
	if filter.Limit > 0 && len(all) > filter.Limit {
		all = all[:filter.Limit]
	}
	return all, nil
}

// UsageAggregateBucket holds aggregated usage counts, tokens, and per-currency microdollar totals.
type UsageAggregateBucket struct {
	Key               string
	RequestCount      int64
	SettledCount      int64
	PendingCount      int64
	CostPendingCount  int64
	EstimatedRequests int64
	InputTokens       int64
	OutputTokens      int64
	CacheReadTokens   int64
	CacheWriteTokens  int64
	MicrosByCurrency  map[string]int64
}

// UsageAggregateSummary holds overall and grouped usage aggregations.
type UsageAggregateSummary struct {
	Total       UsageAggregateBucket
	ByPrincipal map[string]*UsageAggregateBucket
	ByModel     map[string]*UsageAggregateBucket
	ByChannel   map[string]*UsageAggregateBucket
}

func (b *UsageAggregateBucket) addGroup(reqCnt, settledCnt, pendingCnt, costPendingCnt, estimatedCnt, inTok, outTok, crTok, cwTok int64, cur string, micros int64) {
	b.RequestCount += reqCnt
	b.SettledCount += settledCnt
	b.PendingCount += pendingCnt
	b.CostPendingCount += costPendingCnt
	b.EstimatedRequests += estimatedCnt
	b.InputTokens += inTok
	b.OutputTokens += outTok
	b.CacheReadTokens += crTok
	b.CacheWriteTokens += cwTok
	if cur != "" {
		if b.MicrosByCurrency == nil {
			b.MicrosByCurrency = map[string]int64{}
		}
		b.MicrosByCurrency[cur] = saturatingAddInt64(b.MicrosByCurrency[cur], micros)
	}
}

// AggregateUsage computes aggregated usage totals and dimensional breakdowns in SQL
// over the read-only pool without loading JSON blobs or holding the SQLite write lock.
func (l *Ledger) AggregateUsage(ctx context.Context, filter UsageFilter) (UsageAggregateSummary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	sum := UsageAggregateSummary{
		Total:       UsageAggregateBucket{MicrosByCurrency: map[string]int64{}},
		ByPrincipal: map[string]*UsageAggregateBucket{},
		ByModel:     map[string]*UsageAggregateBucket{},
		ByChannel:   map[string]*UsageAggregateBucket{},
	}
	applyGroup := func(userID, model, channelID string, reqCnt, settledCnt, pendingCnt, costPendingCnt, estimatedCnt, inTok, outTok, crTok, cwTok int64, cur string, micros int64) {
		sum.Total.addGroup(reqCnt, settledCnt, pendingCnt, costPendingCnt, estimatedCnt, inTok, outTok, crTok, cwTok, cur, micros)
		if sum.ByPrincipal[userID] == nil {
			sum.ByPrincipal[userID] = &UsageAggregateBucket{Key: userID, MicrosByCurrency: map[string]int64{}}
		}
		sum.ByPrincipal[userID].addGroup(reqCnt, settledCnt, pendingCnt, costPendingCnt, estimatedCnt, inTok, outTok, crTok, cwTok, cur, micros)
		if model != "" {
			if sum.ByModel[model] == nil {
				sum.ByModel[model] = &UsageAggregateBucket{Key: model, MicrosByCurrency: map[string]int64{}}
			}
			sum.ByModel[model].addGroup(reqCnt, settledCnt, pendingCnt, costPendingCnt, estimatedCnt, inTok, outTok, crTok, cwTok, cur, micros)
		}
		if channelID != "" {
			if sum.ByChannel[channelID] == nil {
				sum.ByChannel[channelID] = &UsageAggregateBucket{Key: channelID, MicrosByCurrency: map[string]int64{}}
			}
			sum.ByChannel[channelID].addGroup(reqCnt, settledCnt, pendingCnt, costPendingCnt, estimatedCnt, inTok, outTok, crTok, cwTok, cur, micros)
		}
	}

	if st := l.attachedStore(); st != nil {
		conds, args := buildUsageFilterWhere(filter)
		q := `
			SELECT
				user_id,
				CASE WHEN requested_model <> '' THEN requested_model ELSE upstream_model END AS eff_model,
				channel_id,
				CASE WHEN ` + hold.KnownSQL + ` THEN currency END AS settled_cur,
				COUNT(*),
				SUM(CASE WHEN status = 'pending' THEN 0 ELSE 1 END),
				SUM(CASE WHEN status = 'pending' THEN 1 ELSE 0 END),
				SUM(CASE WHEN ` + unsettledCostSQL + ` THEN 1 ELSE 0 END),
				SUM(CASE WHEN ` + estimatedCostSQL + ` THEN 1 ELSE 0 END),
				COALESCE(SUM(COALESCE(input_tokens, 0)), 0),
				COALESCE(SUM(COALESCE(output_tokens, 0)), 0),
				COALESCE(SUM(COALESCE(cache_read_tokens, 0)), 0),
				COALESCE(SUM(COALESCE(cache_write_tokens, 0)), 0),
				CAST(COALESCE(SUM(CASE WHEN ` + hold.KnownSQL + ` THEN microdollars ELSE 0 END), 0) AS BIGINT),
				MIN(CASE WHEN ` + hold.KnownSQL + ` AND (microdollars < 0 OR microdollars <> CAST(microdollars AS BIGINT)) THEN request_id END)
			FROM ledger_events`
		if len(conds) > 0 {
			q += " WHERE " + strings.Join(conds, " AND ")
		}
		q += " GROUP BY user_id, eff_model, channel_id, settled_cur"

		d := storeDialect(st)
		rebound := db.Rebind(d, q)
		scanRows := func(rows *sql.Rows) error {
			defer rows.Close()
			for rows.Next() {
				var (
					userID, effModel, channelID                                  string
					reqCnt, settledCnt, pendingCnt, costPendingCnt, estimatedCnt int64
					inTok, outTok, crTok, cwTok, settledMicros                   int64
					settledCur, damaged                                          sql.NullString
				)
				if err := rows.Scan(&userID, &effModel, &channelID, &settledCur,
					&reqCnt, &settledCnt, &pendingCnt, &costPendingCnt, &estimatedCnt,
					&inTok, &outTok, &crTok, &cwTok, &settledMicros, &damaged); err != nil {
					return err
				}
				if damaged.Valid { // SQLite adds up a text as 0
					return fmt.Errorf("the amount of request %s cannot be counted", damaged.String)
				}
				cur := ""
				if settledCur.Valid {
					cur = cost.SettlementCurrency(settledCur.String)
				}
				applyGroup(userID, effModel, channelID, reqCnt, settledCnt, pendingCnt, costPendingCnt, estimatedCnt, inTok, outTok, crTok, cwTok, cur, settledMicros)
			}
			return rows.Err()
		}

		if rs, ok := st.(interface{ ReadDB() *sql.DB }); ok && rs.ReadDB() != nil {
			rows, err := rs.ReadDB().QueryContext(ctx, rebound, args...)
			if err != nil {
				return UsageAggregateSummary{}, err
			}
			if err := scanRows(rows); err != nil {
				return UsageAggregateSummary{}, err
			}
			return sum, nil
		}
		err := st.WithTx(ctx, func(tx *sql.Tx) error {
			rows, err := tx.QueryContext(ctx, rebound, args...)
			if err != nil {
				return err
			}
			return scanRows(rows)
		})
		if err != nil {
			return UsageAggregateSummary{}, err
		}
		return sum, nil
	}

	fCopy := filter
	fCopy.Limit = 0
	events, err := l.QueryHistoryAsc(ctx, fCopy)
	if err != nil {
		return UsageAggregateSummary{}, err
	}
	for _, ev := range events {
		var settledCnt, pendingCnt, costPendingCnt, estimatedCnt, inTok, outTok, crTok, cwTok, micros int64
		if ev.Status == "pending" {
			pendingCnt = 1
		} else {
			settledCnt = 1
		}
		if ev.CostPending || ev.Status == "pending" || ev.hasUnpricedSearch() {
			costPendingCnt = 1
		}
		if ev.InputTokens != nil {
			inTok = *ev.InputTokens
		}
		if ev.OutputTokens != nil {
			outTok = *ev.OutputTokens
		}
		if ev.CacheReadTokens != nil {
			crTok = *ev.CacheReadTokens
		}
		if ev.CacheWriteTokens != nil {
			cwTok = *ev.CacheWriteTokens
		}
		cur := ""
		if ev.Status != "pending" && !ev.CostPending && ev.Microdollars != nil && ev.PriceSource != "unknown" {
			cur = cost.SettlementCurrency(ev.Currency)
			micros = *ev.Microdollars
			if ev.CostEstimated && costPendingCnt == 0 {
				estimatedCnt = 1
			}
		}
		model := ev.RequestedModel
		if model == "" {
			model = ev.UpstreamModel
		}
		applyGroup(ev.UserID, model, ev.ChannelID, 1, settledCnt, pendingCnt, costPendingCnt, estimatedCnt, inTok, outTok, crTok, cwTok, cur, micros)
	}
	return sum, nil
}

func (l *Ledger) insertRowToStore(ctx context.Context, st LedgerStore, r Row) error {
	ev := rowToEvent("rec_"+randomHexID(8), r)
	d := storeDialect(st)
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		if err := insertLedgerEventDialectTx(ctx, d, tx, ev); err != nil {
			return err
		}
		if err := insertSourceTx(ctx, d, tx, ev, Source{IP: r.ClientIP, Version: r.ClientVersion, Origin: r.Origin}, r.Tested); err != nil {
			return err
		}
		return insertUploadTx(ctx, d, tx, ev, r.Upload)
	}); err != nil {
		return err
	}
	l.storeExchanges(st, ev.ID, r.RequestID, r.Attempts)
	return nil
}

// Most rows are successes at a known amount. No verdict on a cost reads the
// lists of such a row, so EachCost leaves them in the database.
const (
	excludedFeeMarker = `"dim":"` + UnpricedSearchFee + `"`
	excludedFeeSQL    = `dims_json LIKE '%` + excludedFeeMarker + `%'`
	unsettledCostSQL  = "(cost_pending <> 0 OR status = 'pending' OR " + cost.InvalidCurrencySQL + " OR " + excludedFeeSQL + ")"
	estimatedCostSQL  = `cost_estimated = 1 AND status <> 'unknown' AND microdollars >= 0 AND TRIM(price_source) <> 'unknown' AND ` + hold.KnownSQL + ` AND NOT (` + excludedFeeSQL + `)`
	knownSuccessSQL   = `cost_pending = 0 AND status IN ('ok', 'succeeded') AND NOT ` + cost.InvalidCurrencySQL
	ownAmountSQL      = `microdollars IS NOT NULL AND price_source NOT IN ('unknown', 'dims')`
)

// EachCost visits the matching rows, oldest first, with only what totals are
// made of: time, user, kind of principal, billing group, capability, plugin,
// requested model, fixed-name revision, status, error, latency and cost. Attempts,
// skipped channels and dims are present when the row is not a success at a known
// amount; with quantities the dims are always present. The rules of Each apply to
// fn and to an error, and as in Each only a store has the rows of running requests.
func (l *Ledger) EachCost(ctx context.Context, filter UsageFilter, quantities bool, fn func(Row)) error {
	return l.EachCostRef(ctx, filter, quantities, func(_ RowRef, row Row) { fn(row) })
}

// EachCostRef also identifies the original event so a filtered report can
// read a bounded page of complete rows from the same selection.
func (l *Ledger) EachCostRef(ctx context.Context, filter UsageFilter, quantities bool, fn func(RowRef, Row)) error {
	st := l.attachedStore()
	if st == nil {
		return l.Each(func(r Row) {
			ev := LedgerEvent{
				RequestID: r.RequestID, UserID: r.User, KeyID: r.KeyID, KeyName: r.Key, SessionKeyHash: r.SessionKeyHash,
				Capability: r.Capability, DeploymentID: r.DeploymentID, ChannelID: r.ChannelID, RequestedModel: r.RequestedModel,
				UpstreamModel: r.UpstreamModel, Status: r.Status, BillingGroupID: r.BillingGroupID, RunID: r.RunID, CreatedAt: r.Time, CostPending: r.CostPending,
				QuotaExempt: r.QuotaExempt,
			}
			if matchesCostFilter(ev, filter, r.HasUnpricedSearch) {
				fn(RowRef{row: &r}, r)
			}
		})
	}
	dimsColumn := "dims_json"
	if !quantities {
		dimsColumn = "CASE WHEN " + knownSuccessSQL + " AND " + ownAmountSQL + " AND NOT (" + excludedFeeSQL + ") THEN '[]' ELSE dims_json END"
	}
	// A row without a plugin takes it from its last attempt.
	evidence := func(column string) string {
		if filter.Evidence && column == "attempts_json" {
			return column
		}
		return "CASE WHEN " + knownSuccessSQL + " AND plugin <> '' THEN '[]' ELSE " + column + " END"
	}
	q := `SELECT id, user_id, principal_kind, billing_group_id, capability, plugin, channel_id, deployment_id, requested_model, slot_revision,
		status, error_code, latency_ms, cost_pending, cost_estimated, microdollars, currency, price_source, created_at,
		` + dimsColumn + `, ` + evidence("attempts_json") + `, ` + evidence("skipped_json") + ` FROM ledger_events`
	conds, args := buildUsageFilterWhere(filter)
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q = db.Rebind(storeDialect(st), q+" ORDER BY created_at ASC, id ASC")
	return readStore(ctx, st, q, args, func(rows *sql.Rows) error {
		var created, dims, attempts, skipped sql.RawBytes
		for rows.Next() {
			var r Row
			var ref RowRef
			var billingGroupID sql.NullString
			var channelID, deploymentID string
			var pending int
			// The latency is read although no total needs it: a row with a damaged
			// number fails the page, as it does for the readers of whole rows.
			if err := rows.Scan(&ref.id, &r.User, &r.PrincipalKind, &billingGroupID, &r.Capability, &r.Plugin, &channelID, &deploymentID, &r.RequestedModel, &r.SlotRevision,
				&r.Status, &r.Error, &r.LatencyMS, &pending, &r.CostEstimated, &r.Microdollars, &r.Currency, &r.PriceSource, &created,
				&dims, &attempts, &skipped); err != nil {
				return err
			}
			r.BillingGroupID = nullStringPtr(billingGroupID)
			if at, err := parseTimeFlexible(string(created)); err == nil {
				r.Time = at.UTC()
			}
			r.Currency, r.CostPending, r.CostEstimated = recordedCost(r.Currency, r.Microdollars, r.PriceSource, r.Status, pending != 0, r.CostEstimated)
			readList(dims, &r.Dims)
			r.Attempts, r.AttemptsUnknown = readAttempts(attempts)
			readList(skipped, &r.Skipped)
			r.Plugin, _, _, _, _ = fillAttributionFromAttempts(r.Plugin, channelID, deploymentID, "", "", r.Attempts)
			fn(ref, r)
		}
		return rows.Err()
	})
}

// readList reads a damaged list as empty, as in eventToRow.
func readList[T any](raw []byte, into *[]T) (damaged bool) {
	if len(raw) > 0 && string(raw) != "[]" {
		if json.Unmarshal(raw, into) != nil {
			*into = nil
			return true
		}
	}
	return false
}

// readAttempts keeps the same decoded evidence for attribution and costs.
// A malformed list cannot prove that a call was made or ruled out. The JSON
// decoder also accepts a null element as a zero-valued Attempt. Check just
// the outer slots in that case: a null field inside an attempt is valid.
func readAttempts(raw []byte) (attempts []Attempt, damaged bool) {
	if readList(raw, &attempts) {
		return nil, true
	}
	if len(attempts) != 0 && bytes.Contains(raw, []byte("null")) {
		var slots []*struct{}
		return attempts, json.Unmarshal(raw, &slots) != nil || slices.Contains(slots, nil)
	}
	return attempts, false
}

// HasRequestOutside reports whether a personal key of the member ever succeeded
// from a client other than the given one. Provider tests do not count.
func (l *Ledger) HasRequestOutside(ctx context.Context, user, client string) (bool, error) {
	found := false
	st := l.attachedStore()
	if st == nil {
		err := l.Each(func(r Row) {
			succeeded := r.Status == "ok" || r.Status == "succeeded" || r.Status == "success"
			found = found || r.User == user && !IsProbe(r.Capability) && r.KeyID != "" && r.Client != client && succeeded
		})
		return found, err
	}
	q := db.Rebind(storeDialect(st), `SELECT 1 FROM ledger_events
		WHERE user_id = ? AND capability NOT LIKE ? AND key_id <> '' AND COALESCE(client, '') <> ?
		AND status IN ('ok', 'succeeded', 'success') LIMIT 1`)
	err := readStore(ctx, st, q, []any{user, ProbeCapability + "%", client}, func(rows *sql.Rows) error {
		found = rows.Next()
		return rows.Err()
	})
	return found, err
}

// LastRequest is when a member last sent a request, from which client, and how it ended.
type LastRequest struct {
	Time   time.Time
	Client string
	// As in Row.
	RequestID, Status, Error string
	Called                   bool // a provider was called
	AttemptsUnknown          bool // a failed request has unreadable attempt evidence
}

// LastRequests reads the newest request of each user, provider tests left out.
// A user without one has no entry.
func (l *Ledger) LastRequests(ctx context.Context, users []string) (map[string]LastRequest, error) {
	out := make(map[string]LastRequest, len(users))
	st := l.attachedStore()
	if st == nil {
		if len(users) == 0 {
			return out, nil
		}
		wanted := make(map[string]struct{}, len(users))
		for _, user := range users {
			wanted[user] = struct{}{}
		}
		err := l.Each(func(r Row) {
			if _, ok := wanted[r.User]; !ok {
				return
			}
			if !IsProbe(r.Capability) && r.Time.After(out[r.User].Time) {
				out[r.User] = LastRequest{
					Time: r.Time.UTC(), Client: r.Client, RequestID: r.RequestID, Status: r.Status, Error: r.Error,
					Called: len(r.Attempts) > 0 && !r.AttemptsUnknown, AttemptsUnknown: r.AttemptsUnknown,
				}
			}
		})
		return out, err
	}
	const batch = 500 // SQL parameters in one statement
	for len(users) > 0 {
		part := users[:min(batch, len(users))]
		users = users[len(part):]
		args := make([]any, 0, len(part)+1)
		for _, user := range part {
			args = append(args, user)
		}
		// One index lookup per user, however long the history is. Only
		// failed requests need the attempt list to classify a refusal.
		q := db.Rebind(storeDialect(st), `WITH wanted(user_id) AS (VALUES (?)`+strings.Repeat(", (?)", len(part)-1)+`)
			SELECT e.user_id, e.created_at, COALESCE(e.client, ''), e.request_id, e.status, COALESCE(e.error_code, ''),
				CASE WHEN COALESCE(e.attempts_json, '') IN ('', '[]', 'null') THEN 0 ELSE 1 END,
				CASE WHEN e.status NOT IN ('ok', 'succeeded', 'success', 'pending', 'inflight') THEN e.attempts_json END
			FROM wanted JOIN ledger_events e ON e.id = (
				SELECT newest.id FROM ledger_events newest WHERE newest.user_id = wanted.user_id AND newest.capability NOT LIKE ?
				ORDER BY newest.created_at DESC, newest.id ASC LIMIT 1)`)
		if err := readStore(ctx, st, q, append(args, ProbeCapability+"%"), func(rows *sql.Rows) error {
			for rows.Next() {
				var user, created string
				var last LastRequest
				var raw []byte
				if err := rows.Scan(&user, &created, &last.Client, &last.RequestID, &last.Status, &last.Error, &last.Called, &raw); err != nil {
					return err
				}
				at, err := parseTimeFlexible(created)
				if err != nil {
					return err
				}
				last.Time = at.UTC()
				if last.Called && len(raw) != 0 {
					var attempts []Attempt
					attempts, last.AttemptsUnknown = readAttempts(raw)
					last.Called = !last.AttemptsUnknown && len(attempts) > 0
				}
				out[user] = last
			}
			return rows.Err()
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (l *Ledger) recentFromStore(ctx context.Context, st LedgerStore, user, key string, n int) ([]Row, error) {
	if n <= 0 {
		return nil, nil
	}
	events, err := queryEventsFromStore(ctx, st, UsageFilter{UserID: user, KeyID: key, Limit: n, Personal: user != ""}, false)
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(events))
	for _, ev := range events {
		out = append(out, eventToRow(ev))
	}
	return out, nil
}

// eachRowFromStore visits the matching rows, oldest first.
func eachRowFromStore(ctx context.Context, st LedgerStore, filter UsageFilter, fn func(Row)) error {
	return visitEventsFromStore(ctx, st, filter, true, func(ev LedgerEvent) { fn(eventToRow(ev)) })
}

func insertLedgerEventTx(ctx context.Context, tx *sql.Tx, ev LedgerEvent) error {
	return insertLedgerEventDialectTx(ctx, db.DialectSQLite, tx, ev)
}

func insertLedgerEventDialectTx(ctx context.Context, d db.Dialect, tx *sql.Tx, ev LedgerEvent) error {
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	settledStr := ""
	if ev.SettledAt != nil && !ev.SettledAt.IsZero() {
		settledStr = formatTimeRFC3339Nano(*ev.SettledAt)
	} else if ev.Status != "pending" {
		settledStr = formatTimeRFC3339Nano(ev.CreatedAt)
	}
	var settledArg any
	if settledStr != "" {
		settledArg = settledStr
	}
	snap := (FinancialSnapshot{
		PricingVersion:     ev.PricingVersion,
		BilledServiceTier:  ev.BilledServiceTier,
		ContextTierApplied: ev.ContextTierApplied,
		NativeCurrency:     ev.NativeCurrency,
		NativeCostMicros:   ev.NativeCostMicros,
		FXRateBps:          ev.FXRateBps,
		SettledCostMicros:  ev.SettledCostMicros,
		OrgShareBps:        ev.OrgShareBps,
	}).Normalized(ev.Currency, ev.Microdollars, ev.CostPending)
	res, err := tx.ExecContext(ctx, db.Rebind(d, `
		INSERT INTO ledger_events (
			id, request_id, user_id, key_id, key_name, client, capability, plugin,
			channel_id, deployment_id, requested_model, slot_revision, session_key_hash, session_source, upstream_model, protocol,
			status, http_status, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
			microdollars, currency, price_source, cost_pending, cost_estimated, latency_ms, error_code,
			dims_json, attempts_json, skipped_json, raw_json,
			principal_kind, billing_group_id, run_id, created_at, settled_at, quota_exempt,
			pricing_version, billed_service_tier, context_tier_applied, native_currency,
			native_cost_micros, fx_rate_bps, settled_cost_micros, org_share_bps
		) VALUES (?, ?, ?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO NOTHING
	`),
		ev.ID, ev.RequestID, ev.UserID, ev.KeyID, ev.KeyName, ev.Client, ev.Capability, ev.Plugin,
		ev.ChannelID, ev.DeploymentID, ev.RequestedModel, ev.SlotRevision, ev.SessionKeyHash, ev.SessionSource, ev.UpstreamModel, ev.Protocol,
		ev.Status, ev.HTTPStatus, ev.InputTokens, ev.OutputTokens, ev.CacheReadTokens, ev.CacheWriteTokens,
		ev.Microdollars, ev.Currency, ev.PriceSource, boolToInt(ev.CostPending), boolToInt(ev.CostEstimated), ev.LatencyMS, ev.ErrorCode,
		ev.DimsJSON, ev.AttemptsJSON, ev.SkippedJSON, encodeRefusal(ev.Refusal),
		ev.PrincipalKind, ev.BillingGroupID, ev.RunID, formatTimeRFC3339Nano(ev.CreatedAt), settledArg, boolToInt(ev.QuotaExempt),
		snap.PricingVersion, snap.BilledServiceTier, snap.ContextTierApplied, snap.NativeCurrency,
		snap.NativeCostMicros, snap.FXRateBps, snap.SettledCostMicros, snap.OrgShareBps,
	)
	if err != nil {
		return err
	}
	if n, affErr := res.RowsAffected(); affErr == nil && n > 0 &&
		shouldRollupSettlement(ev.UserID, ev.Capability, ev.Status, ev.PriceSource, ev.CostPending, ev.QuotaExempt, ev.Microdollars) {
		rollupCur, rollupMicros := ev.Currency, *ev.Microdollars
		if snap.NativeCurrency != "" && snap.NativeCostMicros > 0 {
			rollupCur, rollupMicros = snap.NativeCurrency, snap.NativeCostMicros
		}
		if err := upsertUsageRollupTx(ctx, d, tx, "user", ev.UserID, ev.CreatedAt, rollupCur, rollupMicros); err != nil {
			return err
		}
	}
	return nil
}

func buildUsageFilterWhere(filter UsageFilter) ([]string, []any) {
	var conds []string
	var args []any
	if filter.UserID != "" {
		conds = append(conds, "user_id = ?")
		args = append(args, filter.UserID)
	}
	if len(filter.UserIDs) > 0 {
		ph := make([]string, len(filter.UserIDs))
		for i, uid := range filter.UserIDs {
			ph[i] = "?"
			args = append(args, uid)
		}
		conds = append(conds, "user_id IN ("+strings.Join(ph, ", ")+")")
	}
	if filter.KeyID != "" {
		conds = append(conds, "key_id = ?")
		args = append(args, filter.KeyID)
	}
	if filter.Key != "" {
		conds = append(conds, "(key_id = ? OR key_name = ?)")
		args = append(args, filter.Key, filter.Key)
	}
	if filter.SessionKeyHash != "" {
		conds = append(conds, "session_key_hash = ?")
		args = append(args, filter.SessionKeyHash)
	}
	if filter.RequestID != "" {
		conds = append(conds, "request_id = ?")
		args = append(args, filter.RequestID)
	}
	if len(filter.EventIDs) > 0 {
		conds = append(conds, "id IN (?"+strings.Repeat(", ?", len(filter.EventIDs)-1)+")")
		for _, id := range filter.EventIDs {
			args = append(args, id)
		}
	}
	if filter.Capability != "" {
		conds = append(conds, "capability LIKE ?")
		args = append(args, "%"+filter.Capability+"%")
	}
	if filter.DeploymentID != "" {
		conds = append(conds, "deployment_id = ?")
		args = append(args, filter.DeploymentID)
	}
	if filter.ChannelID != "" {
		conds = append(conds, "channel_id = ?")
		args = append(args, filter.ChannelID)
	}
	if filter.Model != "" {
		conds = append(conds, "(requested_model = ? OR upstream_model = ?)")
		args = append(args, filter.Model, filter.Model)
	}
	if filter.Status != "" {
		conds = append(conds, "status = ?")
		args = append(args, filter.Status)
	}
	if filter.BillingGroupID != "" {
		conds = append(conds, "billing_group_id = ?")
		args = append(args, filter.BillingGroupID)
	}
	if filter.RunID != "" {
		conds = append(conds, "run_id = ?")
		args = append(args, filter.RunID)
	}
	if !filter.From.IsZero() {
		conds = append(conds, "created_at >= ?")
		args = append(args, formatTimeRFC3339Nano(filter.From))
	}
	// Times are compared as text, so a five-digit year would sort before every row.
	if !filter.To.IsZero() && filter.To.UTC().Year() <= 9999 {
		conds = append(conds, "created_at < ?")
		args = append(args, formatTimeRFC3339Nano(filter.To))
	}
	if !filter.AfterCreatedAt.IsZero() {
		cursorTime := formatTimeRFC3339Nano(filter.AfterCreatedAt)
		conds = append(conds, "(created_at > ? OR (created_at = ? AND id > ?))")
		args = append(args, cursorTime, cursorTime, filter.AfterID)
	}
	if filter.Unsettled {
		conds = append(conds, unsettledCostSQL)
	}
	if filter.Personal {
		conds = append(conds, "capability NOT LIKE ?")
		args = append(args, ProbeCapability+"%")
	}
	if filter.CostPending {
		conds = append(conds, unsettledCostSQL+" AND status <> 'pending' AND quota_exempt = 0")
	}
	return conds, args
}

// queryEventsFromStore keeps every matching row in memory. A reader that only
// adds up uses visitEventsFromStore.
func queryEventsFromStore(ctx context.Context, st LedgerStore, filter UsageFilter, asc bool) ([]LedgerEvent, error) {
	var out []LedgerEvent
	if err := visitEventsFromStore(ctx, st, filter, asc, func(ev LedgerEvent) { out = append(out, ev) }); err != nil {
		return nil, err
	}
	return out, nil
}

// visitEventsFromStore reads the matching rows one at a time, so the memory it
// needs does not grow with their number. A read can fail after some rows: the
// caller must discard its results on error. visit must not use the store.
func visitEventsFromStore(ctx context.Context, st LedgerStore, filter UsageFilter, asc bool, visit func(LedgerEvent)) error {
	if ctx == nil {
		ctx = context.Background()
	}
	conds, args := buildUsageFilterWhere(filter)

	q := `
		SELECT id, request_id, user_id, key_id, key_name, COALESCE(client, ''), capability, plugin,
		       channel_id, deployment_id, requested_model, slot_revision, COALESCE(session_key_hash, ''), COALESCE(session_source, ''), upstream_model, protocol,
		       status, http_status, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
		       microdollars, currency, price_source, cost_pending, cost_estimated, latency_ms, error_code,
		       dims_json, attempts_json, skipped_json,
		       CASE WHEN status IN ('denied', 'error', 'failed', 'aborted', 'unknown')
		             AND substr(raw_json, 1, length('` + refusalPrefix + `')) = '` + refusalPrefix + `'
		            THEN raw_json ELSE '' END,
		       principal_kind, billing_group_id, run_id, created_at, settled_at, quota_exempt,
		       COALESCE(pricing_version, ''), COALESCE(billed_service_tier, 'standard'), COALESCE(context_tier_applied, 0),
		       COALESCE(native_currency, 'USD'), COALESCE(native_cost_micros, 0), COALESCE(fx_rate_bps, 10000),
		       COALESCE(settled_cost_micros, 0), COALESCE(org_share_bps, 10000)
		FROM ledger_events`
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	if asc {
		q += " ORDER BY created_at ASC, id ASC"
	} else {
		q += " ORDER BY created_at DESC, id DESC"
	}
	if filter.Limit > 0 {
		q += " LIMIT ?"
		args = append(args, filter.Limit)
	}

	return readStore(ctx, st, db.Rebind(storeDialect(st), q), args, func(rows *sql.Rows) error {
		for rows.Next() {
			var (
				ev                                             LedgerEvent
				refusal                                        string
				httpStatus                                     sql.NullInt64
				inTok, outTok, crTok, cwTok, micro             sql.NullInt64
				costPending                                    int
				pKind, billingGroupID, runID, created, settled sql.NullString
			)
			if err := rows.Scan(
				&ev.ID, &ev.RequestID, &ev.UserID, &ev.KeyID, &ev.KeyName, &ev.Client, &ev.Capability, &ev.Plugin,
				&ev.ChannelID, &ev.DeploymentID, &ev.RequestedModel, &ev.SlotRevision, &ev.SessionKeyHash, &ev.SessionSource, &ev.UpstreamModel, &ev.Protocol,
				&ev.Status, &httpStatus, &inTok, &outTok, &crTok, &cwTok,
				&micro, &ev.Currency, &ev.PriceSource, &costPending, &ev.CostEstimated, &ev.LatencyMS, &ev.ErrorCode,
				&ev.DimsJSON, &ev.AttemptsJSON, &ev.SkippedJSON, &refusal,
				&pKind, &billingGroupID, &runID, &created, &settled, &ev.QuotaExempt,
				&ev.PricingVersion, &ev.BilledServiceTier, &ev.ContextTierApplied,
				&ev.NativeCurrency, &ev.NativeCostMicros, &ev.FXRateBps,
				&ev.SettledCostMicros, &ev.OrgShareBps,
			); err != nil {
				return err
			}
			ev.HTTPStatus = nullIntPtr(httpStatus)
			ev.Refusal = decodeRefusal(refusal)
			ev.InputTokens = nullInt64Ptr(inTok)
			ev.OutputTokens = nullInt64Ptr(outTok)
			ev.CacheReadTokens = nullInt64Ptr(crTok)
			ev.CacheWriteTokens = nullInt64Ptr(cwTok)
			ev.Microdollars = nullInt64Ptr(micro)
			ev.Currency, ev.CostPending, ev.CostEstimated = recordedCost(ev.Currency, ev.Microdollars, ev.PriceSource, ev.Status, costPending != 0, ev.CostEstimated)
			ev.PrincipalKind = nullStringPtr(pKind)
			ev.BillingGroupID = nullStringPtr(billingGroupID)
			ev.RunID = nullStringPtr(runID)
			if created.Valid && created.String != "" {
				if t, err := parseTimeFlexible(created.String); err == nil {
					ev.CreatedAt = t
				}
			}
			if stTime, err := parseNullTime(settled); err == nil {
				ev.SettledAt = stTime
			}
			visit(ev)
		}
		return rows.Err()
	})
}

func rowToEvent(id string, r Row) LedgerEvent {
	dims := r.Dims
	if dims == nil {
		dims = []Dim{}
	}
	dimsJSON, _ := json.Marshal(dims)
	attempts := r.Attempts
	if attempts == nil {
		attempts = []Attempt{}
	}
	attemptsJSON, _ := json.Marshal(attempts)
	skipped := r.Skipped
	if skipped == nil {
		skipped = []SkippedChannel{}
	}
	skippedJSON, _ := json.Marshal(skipped)

	plugin, channelID, deploymentID, upstreamModel, protocol := fillAttributionFromAttempts(
		r.Plugin, r.ChannelID, r.DeploymentID, r.UpstreamModel, r.Protocol, r.Attempts,
	)
	var httpStatus *int
	if n := len(r.Attempts); n > 0 {
		if st := r.Attempts[n-1].HTTPStatus; st != 0 {
			httpStatus = &st
		}
	}
	inTok, outTok, crTok, cwTok := TokenCounts(r.Dims)

	var microdollars *int64
	var currency, priceSource string
	if r.Microdollars != nil && !r.CostPending && r.PriceSource != "unknown" {
		microdollars, currency, priceSource, _ = cost.Resolve(r.Status, r.Microdollars, r.Currency, r.PriceSource, false)
	} else if !r.CostPending {
		microdollars, currency, priceSource = extractRowDimsCost(r)
	}
	if priceSource == "" {
		priceSource = "unknown"
	}
	costPending := r.CostPending || microdollars == nil || priceSource == "unknown" || r.Status == "pending"
	created := r.Time.UTC()
	if created.IsZero() {
		created = time.Now().UTC()
	}
	var settledAt *time.Time
	if r.Status != "pending" {
		t := created
		settledAt = &t
	}
	return LedgerEvent{
		ID:                 id,
		RequestID:          r.RequestID,
		UserID:             r.User,
		KeyID:              r.KeyID,
		KeyName:            r.Key,
		Client:             r.Client,
		Capability:         r.Capability,
		Plugin:             plugin,
		ChannelID:          channelID,
		DeploymentID:       deploymentID,
		RequestedModel:     r.RequestedModel,
		SlotRevision:       r.SlotRevision,
		SessionKeyHash:     r.SessionKeyHash,
		SessionSource:      r.SessionSource,
		UpstreamModel:      upstreamModel,
		Protocol:           protocol,
		Status:             r.Status,
		HTTPStatus:         httpStatus,
		InputTokens:        inTok,
		OutputTokens:       outTok,
		CacheReadTokens:    crTok,
		CacheWriteTokens:   cwTok,
		Microdollars:       microdollars,
		Currency:           currency,
		PriceSource:        priceSource,
		CostPending:        costPending,
		CostEstimated:      r.CostEstimated && !costPending,
		QuotaExempt:        r.QuotaExempt,
		LatencyMS:          r.LatencyMS,
		ErrorCode:          r.Error,
		Refusal:            copyRefusal(r.Refusal),
		DimsJSON:           string(dimsJSON),
		AttemptsJSON:       string(attemptsJSON),
		SkippedJSON:        string(skippedJSON),
		PrincipalKind:      copyStringPtr(r.PrincipalKind),
		BillingGroupID:     copyStringPtr(r.BillingGroupID),
		RunID:              copyStringPtr(r.RunID),
		CreatedAt:          created,
		SettledAt:          settledAt,
		PricingVersion:     r.PricingVersion,
		BilledServiceTier:  r.BilledServiceTier,
		ContextTierApplied: r.ContextTierApplied,
		NativeCurrency:     r.NativeCurrency,
		NativeCostMicros:   r.NativeCostMicros,
		FXRateBps:          r.FXRateBps,
		SettledCostMicros:  r.SettledCostMicros,
		OrgShareBps:        r.OrgShareBps,
	}
}

// EventRow is the row of a stored event.
func EventRow(ev LedgerEvent) Row { return eventToRow(ev) }

// VerdictRow is the part of a stored event that a verdict on its cost needs.
// lists is false when the amount is enough: then nothing is decoded.
func VerdictRow(ev LedgerEvent, lists bool) Row {
	ev.Currency, ev.CostPending, ev.CostEstimated = recordedCost(ev.Currency, ev.Microdollars, ev.PriceSource, ev.Status, ev.CostPending, ev.CostEstimated)
	r := Row{RequestID: ev.RequestID, Capability: ev.Capability, Status: ev.Status, Error: ev.ErrorCode,
		CostPending: ev.CostPending, CostEstimated: ev.CostEstimated, Microdollars: ev.Microdollars, Currency: ev.Currency, PriceSource: ev.PriceSource}
	if !lists {
		if ev.hasUnpricedSearch() {
			r.Dims = verdictList[Dim](ev.DimsJSON)
		}
		return r
	}
	r.Attempts = verdictAttempts([]byte(ev.AttemptsJSON))
	r.Dims = verdictList[Dim](ev.DimsJSON)
	r.Skipped = verdictList[SkippedChannel](ev.SkippedJSON)
	return r
}

// verdictList reads a damaged list as empty, as eventToRow does.
func verdictList[T any](raw string) (out []T) {
	if raw != "" && raw != "[]" {
		_ = json.Unmarshal([]byte(raw), &out)
	}
	return out
}

func eventToRow(ev LedgerEvent) Row {
	ev.Currency, ev.CostPending, ev.CostEstimated = recordedCost(ev.Currency, ev.Microdollars, ev.PriceSource, ev.Status, ev.CostPending, ev.CostEstimated)
	var dims []Dim
	if ev.DimsJSON != "" && ev.DimsJSON != "[]" {
		_ = json.Unmarshal([]byte(ev.DimsJSON), &dims)
	}
	attempts, attemptsUnknown := readAttempts([]byte(ev.AttemptsJSON))
	var skipped []SkippedChannel
	if ev.SkippedJSON != "" && ev.SkippedJSON != "[]" {
		_ = json.Unmarshal([]byte(ev.SkippedJSON), &skipped)
	}
	plugin, channelID, deploymentID, upstreamModel, protocol := fillAttributionFromAttempts(
		ev.Plugin, ev.ChannelID, ev.DeploymentID, ev.UpstreamModel, ev.Protocol, attempts,
	)
	// 显示名称优先使用 key_name，未记录名称时退回稳定 key_id，避免历史歧义行丢失展示名。
	keyDisplay := ev.KeyName
	if keyDisplay == "" {
		keyDisplay = ev.KeyID
	}
	return Row{
		Time:               ev.CreatedAt.UTC(),
		RequestID:          ev.RequestID,
		User:               ev.UserID,
		Key:                keyDisplay,
		KeyID:              ev.KeyID,
		Client:             ev.Client,
		Origin:             originOf(ev.Capability, ""), // the rest is stored apart, see Ledger.AddSources
		Capability:         ev.Capability,
		Plugin:             plugin,
		ChannelID:          channelID,
		DeploymentID:       deploymentID,
		RequestedModel:     ev.RequestedModel,
		SlotRevision:       ev.SlotRevision,
		SessionKeyHash:     ev.SessionKeyHash,
		SessionSource:      ev.SessionSource,
		UpstreamModel:      upstreamModel,
		Protocol:           protocol,
		Status:             ev.Status,
		CostPending:        ev.CostPending,
		CostEstimated:      ev.CostEstimated,
		QuotaExempt:        ev.QuotaExempt,
		Error:              ev.ErrorCode,
		Refusal:            ev.Refusal,
		LatencyMS:          ev.LatencyMS,
		Microdollars:       copyInt64Ptr(ev.Microdollars),
		Currency:           ev.Currency,
		PriceSource:        ev.PriceSource,
		PrincipalKind:      copyStringPtr(ev.PrincipalKind),
		BillingGroupID:     copyStringPtr(ev.BillingGroupID),
		RunID:              copyStringPtr(ev.RunID),
		Dims:               dims,
		Attempts:           attempts,
		AttemptsUnknown:    attemptsUnknown,
		Skipped:            skipped,
		PricingVersion:     ev.PricingVersion,
		BilledServiceTier:  ev.BilledServiceTier,
		ContextTierApplied: ev.ContextTierApplied,
		NativeCurrency:     ev.NativeCurrency,
		NativeCostMicros:   ev.NativeCostMicros,
		FXRateBps:          ev.FXRateBps,
		SettledCostMicros:  ev.SettledCostMicros,
		OrgShareBps:        ev.OrgShareBps,
	}
}

// TokenCounts extracts the four nullable token columns for both live settlements
// and imported ledger rows. A reported zero is distinct from a missing count.
func TokenCounts(dims []Dim) (input, output, cacheRead, cacheWrite *int64) {
	var counts cost.TokenCounts
	for _, d := range dims {
		counts.Add(d.Dim, d.Quantity)
	}
	return counts.Values()
}

func extractRowDimsCost(r Row) (microdollars *int64, currency, priceSource string) {
	if r.CostPending {
		return nil, "", "unknown"
	}
	var totalCost float64
	var hasKnown bool
	seen := map[string]bool{}
	for _, d := range r.Dims {
		if d.PriceStatus == "unknown" || !d.hasPrice() {
			continue
		}
		code := d.costCurrency()
		if code == "" {
			return nil, "", "unknown"
		}
		seen[code] = true
		if len(seen) > 1 {
			return nil, "", "unknown"
		}
		if currency == "" {
			currency = code
		}
		totalCost += d.Cost
		hasKnown = true
	}
	if !hasKnown {
		return nil, "", "unknown"
	}
	mic := roundedCostMicros(totalCost)
	return &mic, currency, "dims"
}

func (ev LedgerEvent) hasUnpricedSearch() bool {
	return strings.Contains(ev.DimsJSON, excludedFeeMarker)
}

func matchesFilter(ev LedgerEvent, f UsageFilter) bool {
	return matchesCostFilter(ev, f, ev.hasUnpricedSearch)
}

func matchesCostFilter(ev LedgerEvent, f UsageFilter, excluded func() bool) bool {
	if f.Personal && IsProbe(ev.Capability) {
		return false
	}
	if f.Unsettled && !ev.CostPending && ev.Status != "pending" && !excluded() {
		return false
	}
	if f.CostPending && (!ev.CostPending && !excluded() || ev.Status == "pending" || ev.QuotaExempt) {
		return false
	}
	if f.UserID != "" && ev.UserID != f.UserID {
		return false
	}
	if len(f.UserIDs) > 0 {
		found := false
		for _, uid := range f.UserIDs {
			if ev.UserID == uid {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if f.KeyID != "" && ev.KeyID != f.KeyID {
		return false
	}
	if f.Key != "" && ev.KeyID != f.Key && ev.KeyName != f.Key {
		return false
	}
	if f.SessionKeyHash != "" && ev.SessionKeyHash != f.SessionKeyHash {
		return false
	}
	if f.RequestID != "" && ev.RequestID != f.RequestID {
		return false
	}
	if f.Capability != "" && !strings.Contains(ev.Capability, f.Capability) {
		return false
	}
	if f.DeploymentID != "" && ev.DeploymentID != f.DeploymentID {
		return false
	}
	if f.ChannelID != "" && ev.ChannelID != f.ChannelID {
		return false
	}
	if f.Model != "" && ev.RequestedModel != f.Model && ev.UpstreamModel != f.Model {
		return false
	}
	if f.Status != "" && ev.Status != f.Status {
		return false
	}
	if f.BillingGroupID != "" && (ev.BillingGroupID == nil || *ev.BillingGroupID != f.BillingGroupID) {
		return false
	}
	if f.RunID != "" && (ev.RunID == nil || *ev.RunID != f.RunID) {
		return false
	}
	if !f.From.IsZero() && ev.CreatedAt.Before(f.From) {
		return false
	}
	if !f.To.IsZero() && !ev.CreatedAt.Before(f.To) {
		return false
	}
	if !f.AfterCreatedAt.IsZero() {
		evTime := formatTimeRFC3339Nano(ev.CreatedAt)
		curTime := formatTimeRFC3339Nano(f.AfterCreatedAt)
		if evTime < curTime || (evTime == curTime && ev.ID <= f.AfterID) {
			return false
		}
	}
	return true
}

func monotonicTokenCount(cur sql.NullInt64, next *int64) (*int64, bool) {
	if next == nil {
		return nullInt64Ptr(cur), false
	}
	if *next < 0 {
		return nullInt64Ptr(cur), true
	}
	v := *next
	if cur.Valid && cur.Int64 > v {
		v = cur.Int64
	}
	return &v, false
}

func monotonicTokenPtr(cur, next *int64) (*int64, bool) {
	if next == nil {
		return copyInt64Ptr(cur), false
	}
	if *next < 0 {
		return copyInt64Ptr(cur), true
	}
	v := *next
	if cur != nil && *cur > v {
		v = *cur
	}
	return &v, false
}

func randomHexID(numBytes int) string {
	b := make([]byte, numBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func formatTimeRFC3339Nano(t time.Time) string {
	if t.IsZero() {
		t = time.Now().UTC()
	}
	return t.UTC().Format(sqliteFixedTimeLayout)
}

func parseTimeFlexible(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, raw)
}

func parseNullTime(raw sql.NullString) (*time.Time, error) {
	if !raw.Valid || raw.String == "" {
		return nil, nil
	}
	t, err := parseTimeFlexible(raw.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func nullStringPtr(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	v := s.String
	return &v
}

func nullInt64Ptr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	val := v.Int64
	return &val
}

func nullIntPtr(v sql.NullInt64) *int {
	if !v.Valid {
		return nil
	}
	val := int(v.Int64)
	return &val
}

func copyStringPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func copyInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
