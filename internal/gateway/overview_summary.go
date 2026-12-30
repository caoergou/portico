package gateway

import (
	"context"
	"net/http"
	"os"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

// overviewChannel 为概览页提供的轻量路由投影，仅包含故障判定、状态行、启动引导与实时条所需字段。
type overviewChannel struct {
	ID           string `json:"id"`
	Name         string `json:"name,omitempty"`
	PublicModel  string `json:"public_model,omitempty"`
	Model        string `json:"model,omitempty"`
	Enabled      bool   `json:"enabled"`
	ConnectionID string `json:"connection_id,omitempty"`
}

// overviewChannelStatus 为概览页提供的单条路由实时状态投影（不触发任何账本扫描）。
type overviewChannelStatus struct {
	ConnectionID  string     `json:"connection_id,omitempty"`
	State         string     `json:"state"`
	Failing       bool       `json:"failing,omitempty"` // see failingRoutes
	Reason        string     `json:"reason,omitempty"`
	CooldownUntil *time.Time `json:"cooldown_until,omitempty"`
}

// overviewDeployment 为概览页账号投影中的轻量部署条目。
type overviewDeployment struct {
	ID          string `json:"id"`
	PublicModel string `json:"public_model"`
	Enabled     bool   `json:"enabled"`
}

// overviewAccount 为概览页提供的轻量供应商账号投影（不含上游同步模型列表、价目表或密文）。
type overviewAccount struct {
	ID            string               `json:"id"`
	Name          string               `json:"name"`
	HasSecret     bool                 `json:"has_secret"`
	CredentialEnv string               `json:"credential_env,omitempty"`
	Deployments   []overviewDeployment `json:"deployments"`
}

// overviewPerson 为概览页成员消费卡片提供的轻量成员投影（含归属组与月度限额，不扫描账本历史）。
type overviewPerson struct {
	User   string   `json:"user"`
	Name   string   `json:"name"`
	Groups []string `json:"groups,omitempty"`
	// GroupsUnknown reports that Groups holds only the ones that could be read.
	GroupsUnknown bool               `json:"groups_unknown,omitempty"`
	MonthlyBudget map[string]float64 `json:"monthly_budget,omitempty"`
	// MonthlyBudgetUnknown reports that the limit depends on groups that could not be read.
	MonthlyBudgetUnknown bool `json:"monthly_budget_unknown,omitempty"`
}

// overviewGroup 为概览页成员消费卡片提供的轻量组限额映射。
type overviewGroup struct {
	Name        string             `json:"name"`
	DisplayName string             `json:"display_name,omitempty"`
	Admin       bool               `json:"admin,omitempty"`
	Budget      map[string]float64 `json:"budget,omitempty"`
}

// overviewStatusResponse 聚合概览首屏所需的轻量状态与目录投影，替代 6 个全量目录请求。
type overviewStatusResponse struct {
	Channels          []overviewChannel                `json:"channels"`
	ChannelStatus     map[string]overviewChannelStatus `json:"channel_status"`
	PresetCredentials map[string]bool                  `json:"preset_credentials"`
	Accounts          []overviewAccount                `json:"accounts"`
	People            []overviewPerson                 `json:"people"`
	Groups            []overviewGroup                  `json:"groups"`
	PendingRequests   *int                             `json:"pending_requests,omitempty"` // absent when it could not be read
	DriftedCount      *int                             `json:"drifted_count,omitempty"`    // absent when it could not be read
	GuardrailAlert    *guardrailPolicyAlert            `json:"guardrail_alert,omitempty"`
}

// handleOverviewStatus 返回概览页首屏所需的轻量状态投影：
// 不执行 /channels 的 30d+24h 账本扫描，也不执行 /people 的账本费用/最近调用扫描。
func (g *Gateway) handleOverviewStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ensureRequestID(w)

	rows := g.channels.snapshot()
	health := g.RouterHealth()
	now := g.router().nowTime()
	routes := channelRoutes(rows)
	reach := newRouteReach(routes, health, g.slotList())

	channels := make([]overviewChannel, 0, len(rows))
	channelStatus := make(map[string]overviewChannelStatus, len(rows))
	for i, c := range rows {
		entry := currentRouteStatus(reach, routes[i], now)
		if problem := c.configurationProblem(); !c.Enabled && problem != "" {
			entry.State = problem
		}
		channelStatus[c.ID] = overviewChannelStatus{
			ConnectionID:  c.ConnectionID,
			State:         entry.State,
			Reason:        entry.Reason,
			CooldownUntil: entry.CooldownUntil,
		}
		channels = append(channels, overviewChannel{
			ID:           c.ID,
			Name:         c.Name,
			PublicModel:  c.PublicModel,
			Model:        c.UpstreamModel,
			Enabled:      c.Enabled,
			ConnectionID: c.ConnectionID,
		})
	}

	for _, id := range failingRoutes(rows, func(id string) string { return channelStatus[id].State }) {
		entry := channelStatus[id]
		entry.Failing = true
		channelStatus[id] = entry
	}

	// 仅返回内置预设环境变量是否存在（布尔值），绝不暴露凭证值或任意环境变量名。
	presetCredentials := make(map[string]bool, len(channelPresets))
	for _, preset := range channelPresets {
		presetCredentials[preset.CredentialEnv] = os.Getenv(preset.CredentialEnv) != ""
	}

	conns := g.listConnections()
	accounts := make([]overviewAccount, 0, len(conns))
	for _, c := range conns {
		deps := make([]overviewDeployment, 0, len(c.Deployments))
		for _, d := range c.Deployments {
			if d.archivedAt != nil {
				continue
			}
			deps = append(deps, overviewDeployment{
				ID:          d.ID,
				PublicModel: d.PublicModel,
				Enabled:     d.Enabled,
			})
		}
		accounts = append(accounts, overviewAccount{
			ID:            c.ID,
			Name:          c.Name,
			HasSecret:     c.sealedSecret != "",
			CredentialEnv: c.CredentialEnv,
			Deployments:   deps,
		})
	}

	directory := g.Access.People()
	groupList, err := g.Access.GroupListWithNames(r.Context(), directory)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	monthlyByUser, budgetUnknown, err := g.overviewMonthlyBudgets(r.Context(), directory)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}

	people := make([]overviewPerson, 0, len(directory))
	for _, p := range directory {
		people = append(people, overviewPerson{
			User:                 p.User,
			Name:                 p.Name,
			Groups:               p.Groups,
			GroupsUnknown:        p.GroupsUnknown,
			MonthlyBudget:        monthlyByUser[p.User],
			MonthlyBudgetUnknown: budgetUnknown[p.User],
		})
	}

	groups := make([]overviewGroup, 0, len(groupList))
	for _, grp := range groupList {
		groups = append(groups, overviewGroup{
			Name:        grp.Name,
			DisplayName: grp.DisplayName,
			Admin:       grp.Admin,
			Budget:      grp.Budget,
		})
	}

	waiting := g.readWaitingWork(r.Context())
	resp := overviewStatusResponse{
		Channels:          channels,
		ChannelStatus:     channelStatus,
		PresetCredentials: presetCredentials,
		Accounts:          accounts,
		People:            people,
		Groups:            groups,
		PendingRequests:   waiting.requests,
		DriftedCount:      waiting.drifted,
		GuardrailAlert:    g.GuardrailAlert(r.Context()),
	}
	writeJSON(w, http.StatusOK, resp)
}

// overviewMonthlyBudgets 由全体成员共用的一次限额读取得出月度生效限额，零账本扫描。
// A member whose groups could not be read, without a personal monthly entry, is in unknown.
func (g *Gateway) overviewMonthlyBudgets(
	ctx context.Context, directory []access.Person,
) (out map[string]map[string]float64, unknown map[string]bool, err error) {
	out, unknown = make(map[string]map[string]float64, len(directory)), map[string]bool{}
	policies := g.readMemberPolicies(ctx, directory)
	for _, p := range directory {
		own := policies[p.User]
		if own.err != nil {
			return nil, nil, own.err
		}
		budgets, _, open := own.monthlyBudgets(p.GroupsUnknown)
		if open {
			unknown[p.User] = true
		} else if budgets != nil {
			out[p.User] = budgets
		}
	}
	return out, unknown, nil
}
