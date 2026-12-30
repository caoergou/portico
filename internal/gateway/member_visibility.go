package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

const (
	memberVisibilityKind        = "member_visibility"
	memberVisibilityTarget      = "gateway"
	memberVisibilityAuditAction = "settings.member_visibility.update"
)

// errMemberVisibilityNoStore 表示未挂载持久化存储，无法写入也无法审计。
var errMemberVisibilityNoStore = fmt.Errorf("%w: member visibility store not attached", errLedgerUnavailable)

// memberVisibilityState 保存全网关成员可见供应商开关的缓存与修订号；开关与 revision 共用同一把锁。
type memberVisibilityState struct {
	mu          sync.RWMutex
	show        bool
	revision    int64
	loadedStore access.ConfigRepository
}

type memberVisibilityDoc struct {
	ShowProviders bool `json:"show_providers"`
}

type memberVisibilityResponse struct {
	ShowProviders bool  `json:"show_providers"`
	Revision      int64 `json:"revision"`
}

func (g *Gateway) visibilityStore() access.ConfigRepository {
	return g.configRepo()
}

// visibility 在同一把读锁下返回开关与 revision。已挂库但尚未成功加载时按隐藏处理（fail closed），
// 且不缓存失败结果，下次调用重试。
func (g *Gateway) visibility() (bool, int64) {
	if g == nil {
		return true, 0
	}
	if store := g.visibilityStore(); store != nil {
		g.memberVisibility.mu.RLock()
		loaded := g.memberVisibility.loadedStore == store
		g.memberVisibility.mu.RUnlock()
		if !loaded {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			show, rev, err := readMemberVisibilityTx(ctx, store)
			if err != nil {
				slog.Warn("读取成员可见供应商配置失败，按隐藏处理", "error", err)
				return false, 0
			}
			g.setVisibilityCache(store, show, rev)
		}
	}
	g.memberVisibility.mu.RLock()
	defer g.memberVisibility.mu.RUnlock()
	return g.memberVisibility.show, g.memberVisibility.revision
}

// showProviders 返回当前成员是否可见上游供应商。
func (g *Gateway) showProviders() bool {
	show, _ := g.visibility()
	return show
}

func (g *Gateway) setVisibilityCache(store access.ConfigRepository, show bool, rev int64) {
	g.memberVisibility.mu.Lock()
	defer g.memberVisibility.mu.Unlock()
	if g.memberVisibility.loadedStore != store || rev >= g.memberVisibility.revision {
		g.memberVisibility.revision = rev
		g.memberVisibility.show = show
		g.memberVisibility.loadedStore = store
	}
}

// readMemberVisibilityTx 读取持久化开关；已有行但缺少 show_providers 字段按读取失败处理，不落回默认值。
func readMemberVisibilityTx(ctx context.Context, store access.ConfigRepository) (bool, int64, error) {
	var doc struct {
		ShowProviders *bool `json:"show_providers"`
	}
	rev, err := store.ReadSetting(ctx, memberVisibilityKind, memberVisibilityTarget, &doc)
	if err != nil {
		return false, 0, err
	}
	if rev == 0 {
		return true, 0, nil
	}
	if doc.ShowProviders == nil {
		return false, 0, errors.New("member visibility setting is missing show_providers")
	}
	return *doc.ShowProviders, rev, nil
}

func (g *Gateway) readMemberVisibility(ctx context.Context) (bool, int64, error) {
	store := g.visibilityStore()
	if store == nil {
		show, rev := g.visibility()
		return show, rev, nil
	}
	show, rev, err := readMemberVisibilityTx(ctx, store)
	if err != nil {
		return false, 0, err
	}
	g.setVisibilityCache(store, show, rev)
	return show, rev, nil
}

func (g *Gateway) updateMemberVisibility(ctx context.Context, next bool, expected int64, actor auditActorContext) (int64, error) {
	store := g.visibilityStore()
	if store == nil {
		return 0, errMemberVisibilityNoStore
	}
	newRev, err := store.UpdateSetting(ctx, memberVisibilityKind, memberVisibilityTarget, func(_ int64, decodePrev func(any) error) (int64, any, access.AuditEvent, error) {
		prev := memberVisibilityDoc{ShowProviders: true}
		if err := decodePrev(&prev); err != nil {
			return 0, nil, access.AuditEvent{}, err
		}
		event := access.AuditEvent{
			Action: memberVisibilityAuditAction, TargetKind: memberVisibilityKind, TargetID: memberVisibilityTarget,
			Actor: actor.actor, AuthMethod: actor.authMethod, RequestID: actor.requestID,
			ChangedFields: []string{"show_providers"},
			Changes:       []access.AuditChange{{Field: "show_providers", From: strconv.FormatBool(prev.ShowProviders), To: strconv.FormatBool(next)}},
			Summary:       fmt.Sprintf("show_providers: %t -> %t", prev.ShowProviders, next),
		}
		return expected, memberVisibilityDoc{ShowProviders: next}, event, nil
	})
	if err != nil {
		return 0, err
	}
	g.setVisibilityCache(store, next, newRev)
	return newRev, nil
}

// memberVisibilityAdmin 复用管理员浏览器会话鉴权包装，拒绝任意 API 密钥头并统一写入请求 ID 与 no-store。
func (g *Gateway) memberVisibilityAdmin(next http.HandlerFunc) http.HandlerFunc {
	return g.memberKeysAdmin(next)
}

func (g *Gateway) handleGetMemberVisibility(w http.ResponseWriter, r *http.Request) {
	show, rev, err := g.readMemberVisibility(r.Context())
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, memberVisibilityResponse{ShowProviders: show, Revision: rev})
}

func (g *Gateway) handlePutMemberVisibility(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ShowProviders *bool  `json:"show_providers"`
		Revision      *int64 `json:"revision"`
	}
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 4<<10), &in); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeErr(w, err)
			return
		}
		writeErr(w, errBadRequest)
		return
	}
	if in.ShowProviders == nil || in.Revision == nil || *in.Revision < 0 {
		writeErr(w, errBadRequest)
		return
	}
	rev, err := g.updateMemberVisibility(r.Context(), *in.ShowProviders, *in.Revision, g.auditActor(w, r))
	if err != nil {
		if !errors.Is(err, access.ErrQuotaSettingsConflict) {
			err = errLedgerUnavailable
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, memberVisibilityResponse{ShowProviders: *in.ShowProviders, Revision: rev})
}

// memberCapabilities 返回面向成员侧脱敏后的能力列表；隐藏模式下屏蔽供应商字段并保留 data_leaves_region。
func (g *Gateway) memberCapabilities(ctx context.Context, p *access.Principal) []Capability {
	return g.memberCapabilitiesFor(ctx, p, g.showProviders())
}

// memberCapabilitiesFor 使用调用方已读取的开关值，让同一响应的字段与能力列表保持一致。
// ctx is the request's context; the unpriced-model filter reads the quota store with it.
func (g *Gateway) memberCapabilitiesFor(ctx context.Context, p *access.Principal, show bool) []Capability {
	caps, registered := g.slotSafeCapabilities(ctx, p, show)
	caps = g.withoutUnpricedRefusals(ctx, p, caps)
	slots := g.visibleSlots(p, caps, registered)
	if show {
		return appendSlotModels(caps, slots)
	}
	out := make([]Capability, 0, len(caps))
	staticIdx := make(map[string]int)
	for _, c := range caps {
		if c.Request != nil {
			r := g.projectMemberRequest(*c.Request, false)
			c.Request = &r
		}
		switch c.Kind {
		case "model":
			c.Provider, c.Vendors, c.Egress = "", nil, ""
			c.ID = g.publicCapabilityID(c.ID, false)
			c.Name = g.memberModelName(c, false)
			if c.Plugin != "managed" {
				c.Plugin, c.Missing = "managed", nil
				if idx, dup := staticIdx[c.Name]; dup {
					mergeHiddenCapability(&out[idx], c)
					continue
				}
				staticIdx[c.Name] = len(out)
			}
			out = append(out, c)
		case "tool":
			c.Plugin, c.Provider, c.Vendors, c.Description, c.Egress = "managed", "", nil, "", ""
			out = append(out, c)
		default:
			out = append(out, c)
		}
	}
	return appendSlotModels(out, slots)
}
