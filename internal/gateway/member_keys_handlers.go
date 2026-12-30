package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/iplocation"
	"github.com/caoergou/tollarch/internal/meter"
)

func ensureRequestID(w http.ResponseWriter) {
	if strings.TrimSpace(w.Header().Get("X-Tollarch-Request-Id")) == "" {
		w.Header().Set("X-Tollarch-Request-Id", newID())
	}
}

// memberKeysAdmin 仅允许管理员浏览器会话访问，任意 profile 下均直接拒绝 API 密钥头，
// 并在最外层统一写入请求 ID 与 Cache-Control: no-store，覆盖全部 401/403/415 拒绝分支。
func (g *Gateway) memberKeysAdmin(next http.HandlerFunc) http.HandlerFunc {
	check := g.channelAdmin(next)
	return func(w http.ResponseWriter, r *http.Request) {
		ensureRequestID(w)
		w.Header().Set("Cache-Control", "no-store")
		if hasKeyHeader(r) {
			writeErr(w, fmt.Errorf("%w: sign in as an administrator", access.ErrNotEntitled))
			return
		}
		check(w, r)
	}
}

// portalSessionOnly 仅允许有效浏览器会话访问门户会话写操作，在进入 portalAuth 前即拒绝 API 密钥头，
// 避免非 selfhost 模式下触发数据面密钥鉴权污染 last_client 与 last_used_at，并确保全分支带 no-store。
func (g *Gateway) portalSessionOnly(next http.HandlerFunc) http.HandlerFunc {
	check := g.portalAuth(next)
	return func(w http.ResponseWriter, r *http.Request) {
		ensureRequestID(w)
		w.Header().Set("Cache-Control", "no-store")
		if hasKeyHeader(r) {
			writeErr(w, fmt.Errorf("%w: sign in with a browser session", access.ErrNotEntitled))
			return
		}
		check(w, r)
	}
}

// memberReadAuth allows browser sessions and stored personal member keys (tla_...)
// on read-only member status/limits/models/usage endpoints while rejecting mixed
// cookie+key requests, service-account keys, and static data-plane keys.
func (g *Gateway) memberReadAuth(strictPersonalOnly bool, next http.HandlerFunc) http.HandlerFunc {
	check := g.portalAuth(next)
	return func(w http.ResponseWriter, r *http.Request) {
		ensureRequestID(w)
		w.Header().Set("Cache-Control", "no-store")
		if hasKeyHeader(r) {
			if g.Auth != nil && g.Auth.SessionUser(r) != "" {
				writeErr(w, fmt.Errorf("%w: sign in with a browser session", access.ErrNotEntitled))
				return
			}
			rawKey := access.BearerKey(r)
			if access.HasPersonalKeyPrefix(rawKey) {
				p, err := g.Access.AuthenticatePersonalRead(r)
				if err != nil {
					writeErr(w, err)
					return
				}
				next(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, p)))
				return
			}
			if strictPersonalOnly || g.Cfg.Profile == "selfhost" {
				writeErr(w, fmt.Errorf("%w: sign in with your organization account", access.ErrNotEntitled))
				return
			}
		}
		check(w, r)
	}
}

// dataPlaneMethodAuth 为保留方法与响应头契约的数据面只读端点统一接入 AuthenticateRequest，
// 非允许方法透传给原 handler 返回 405，鉴权失败时保持原 Cache-Control 与 Vary 契约。
func (g *Gateway) dataPlaneMethodAuth(allowHead bool, vary string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ensureRequestID(w)
		if r.Method != http.MethodGet && (!allowHead || r.Method != http.MethodHead) {
			next(w, r)
			return
		}
		p, err := g.Access.AuthenticateRequest(r)
		if err != nil {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Vary", vary)
			writeErr(w, err)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, p)))
	}
}

func writeMemberKeyStoreError(w http.ResponseWriter, err error, notFoundMsg string) {
	switch {
	case errors.Is(err, access.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": map[string]string{"type": "not_found", "message": notFoundMsg},
		})
	case errors.Is(err, access.ErrUnauthenticated):
		writeErr(w, access.ErrUnauthenticated)
	case errors.Is(err, access.ErrNoStore):
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": map[string]string{"type": "store_unavailable", "message": "Persistent storage is unavailable."},
		})
	default:
		writeAccessStoreError(w, err)
	}
}

// handleAdminPersonKeys 返回指定成员的全部有效个人密钥及归属其名下的服务账号密钥（仅白名单字段）。
func (g *Gateway) handleAdminPersonKeys(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	keys, err := g.Access.ListMemberKeysForAdmin(r.Context(), r.PathValue("user"))
	if err != nil {
		writeMemberKeyStoreError(w, err, "no such person")
		return
	}
	type adminKey struct {
		access.AdminMemberKey
		LastUsedIPLocation *iplocation.Place `json:"last_used_ip_location,omitempty"`
	}
	out := make([]adminKey, 0, len(keys))
	for _, k := range keys {
		out = append(out, adminKey{k, iplocation.Describe(k.LastUsedIP)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": out})
}

// handleAdminRevokePersonKey 吊销指定成员名下单把有效密钥，并在同事务记录一条审计。
func (g *Gateway) handleAdminRevokePersonKey(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user, id := r.PathValue("user"), r.PathValue("id")
	actor := g.auditActor(w, r)
	ev := access.AuditEvent{
		RequestID:  actor.requestID,
		Actor:      actor.actor,
		AuthMethod: actor.authMethod,
	}
	if err := g.Access.RevokeMemberKeyForAdmin(r.Context(), user, id, ev); err != nil {
		writeMemberKeyStoreError(w, err, "no such person or key")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revoked": true, "id": id})
}

// handleAdminSignOutPerson 推进目标成员的会话版本号并清理未使用接入码，不影响 API 密钥。
func (g *Gateway) handleAdminSignOutPerson(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user := r.PathValue("user")
	actor := g.auditActor(w, r)
	ev := access.AuditEvent{
		RequestID:  actor.requestID,
		Actor:      actor.actor,
		AuthMethod: actor.authMethod,
	}
	if err := g.Access.SignOutUser(r.Context(), user, ev); err != nil {
		writeEndSessionError(w, err, "no such person")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": user, "signed_out": true})
}

// handleSignOutOthers 推进当前成员的会话版本号并按原绝对过期时间戳重签发当前浏览器 Cookie，使其他设备会话失效。
func (g *Gateway) handleSignOutOthers(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	session, err := g.session(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	actor := g.auditActor(w, r)
	ev := access.AuditEvent{
		RequestID:  actor.requestID,
		Actor:      actor.actor,
		AuthMethod: actor.authMethod,
	}
	version, err := g.Access.RotateSessionVersion(r.Context(), session.User, session.ID, session.Version, ev)
	if err != nil {
		writeEndSessionError(w, err, "no such person")
		return
	}
	session.Version = version
	if !g.Auth.IssueSession(w, session) {
		writeErr(w, access.ErrUnauthenticated)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"signed_out_others": true})
}

// memberKey is the allowlist a member sees for one of their own keys.
type memberKey struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Prefix     string    `json:"prefix"`
	Created    time.Time `json:"created"`
	LastUse    time.Time `json:"last_used,omitzero"`
	LastClient string    `json:"last_client,omitempty"`
	LastUsedIP string    `json:"last_used_ip,omitempty"`
	// LastUsedIPLocation is looked up for this answer and never stored.
	LastUsedIPLocation *iplocation.Place `json:"last_used_ip_location,omitempty"`
	LastUsedUA         string            `json:"last_used_ua,omitempty"`
	ExpiresAt          *time.Time        `json:"expires_at,omitempty"`
	AllowedModels      []string          `json:"allowed_models,omitempty"`
	SubBudgetMicros    *int64            `json:"sub_budget_micros,omitempty"`
	SubBudgetCurrency  string            `json:"sub_budget_currency,omitempty"`
	IPAllowlistCIDR    string            `json:"ip_allowlist_cidr,omitempty"`
	// LimitsUnreadable: the limits above are unknown, not absent.
	LimitsUnreadable bool `json:"limits_unreadable,omitempty"`
	// Month is absent when the ledger could not be read: unknown, not zero.
	Month *keyMonth `json:"month,omitempty"`
}

// keyMonth is one key's personal use in the current UTC month, the window
// the member's monthly spend uses. Each request counts as My usage counts it
// (memberCost): a request never sent adds no cost, an unpriced one is counted
// in UnpricedRows, and one whose cost is not known yet in PendingCostRows.
type keyMonth struct {
	Calls int `json:"calls"`
	// Unsuccessful counts requests whose status is not ok, as My usage does.
	Unsuccessful int `json:"unsuccessful"`
	meter.CostSummary
	UnpricedRows int `json:"unpriced_rows,omitempty"`
}

// add counts one request the way My usage counts it.
func (m *keyMonth) add(row meter.Row) {
	m.Calls++
	if row.Status != "ok" {
		m.Unsuccessful++
	}
	cost, unpriced := memberCost(row)
	m.Add(cost)
	if unpriced {
		m.UnpricedRows++
	}
}

func newKeyMonth() *keyMonth {
	return &keyMonth{CostSummary: meter.CostSummary{Cost: map[string]float64{}}}
}

// keyMonthWindow is the UTC calendar month both the key list and My usage
// filtered by a key count.
func keyMonthWindow(now time.Time) (from, to time.Time) {
	n := now.UTC()
	from = time.Date(n.Year(), n.Month(), 1, 0, 0, 0, 0, time.UTC)
	return from, from.AddDate(0, 1, 0)
}

// memberKeyList builds the member key list with this month's use per key.
func (g *Gateway) memberKeyList(ctx context.Context, user string, keys []access.StoredKey, now time.Time) map[string]any {
	month := now.UTC().Format("2006-01")
	totals, err := g.keyMonthTotals(ctx, user, "", now, nil)
	out := make([]memberKey, 0, len(keys))
	for _, k := range keys {
		row := memberKey{
			ID: k.ID, Name: k.Name, Prefix: k.Prefix, Created: k.Created, LastUse: k.LastUse,
			LastClient: k.LastClient, LastUsedIP: k.LastUsedIP, LastUsedIPLocation: iplocation.Describe(k.LastUsedIP), LastUsedUA: k.LastUsedUA,
			ExpiresAt: k.ExpiresAt, AllowedModels: k.AllowedModels, SubBudgetMicros: k.SubBudgetMicros,
			SubBudgetCurrency: k.SubBudgetCurrency, IPAllowlistCIDR: k.IPAllowlistCIDR, LimitsUnreadable: k.LimitsUnreadable,
		}
		if err == nil {
			m := totals[k.ID]
			if m == nil {
				m = newKeyMonth()
			}
			row.Month = m
		}
		out = append(out, row)
	}
	resp := map[string]any{"keys": out, "month": month}
	if err != nil {
		resp["month_unavailable"] = true
	}
	return resp
}

// keyMonthTotals sums the member's own ledger rows of the current UTC month by
// key, or of one key when key is set. Provider tests are not personal use.
// visit, when set, sees every counted row.
func (g *Gateway) keyMonthTotals(ctx context.Context, user, key string, now time.Time, visit func(meter.Row)) (map[string]*keyMonth, error) {
	if g.Ledger == nil {
		return nil, errLedgerUnavailable
	}
	from, to := keyMonthWindow(now)
	totals := map[string]*keyMonth{}
	err := g.Ledger.EachPersonalKey(ctx, user, key, from, to, func(row meter.Row) {
		if row.KeyID == "" {
			return
		}
		m := totals[row.KeyID]
		if m == nil {
			m = newKeyMonth()
			totals[row.KeyID] = m
		}
		m.add(row)
		if visit != nil {
			visit(row)
		}
	})
	if err != nil {
		return nil, err
	}
	return totals, nil
}
