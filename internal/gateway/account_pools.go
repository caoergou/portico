package gateway

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

// Pools organize the provider list only. They are not route candidates, grants,
// or shared budgets. Only the account ID and creation time survive a save, so
// a later account reusing an ID cannot silently take its place.
const accountPoolTarget = "account_pools"

type accountPool struct {
	ID      string               `json:"id"`
	Name    string               `json:"name"`
	Members map[string]time.Time `json:"members"`
}

type accountPoolView struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	AccountIDs []string `json:"account_ids"`
	Missing    int      `json:"missing"`
}

type accountPoolInput struct {
	Revision *int64 `json:"revision"`
	Name     string `json:"name"`
	Accounts []struct {
		ID       string `json:"id"`
		Revision uint64 `json:"revision"`
	} `json:"accounts"`
}

type poolAccounts map[string]*access.ChannelRecord

func (p accountPool) view(accounts poolAccounts) accountPoolView {
	v := accountPoolView{ID: p.ID, Name: p.Name, AccountIDs: []string{}}
	for id, created := range p.Members {
		if a := accounts[id]; a != nil && a.CreatedAt.Equal(created) {
			v.AccountIDs = append(v.AccountIDs, id)
		} else {
			v.Missing++
		}
	}
	slices.Sort(v.AccountIDs)
	return v
}

func (in accountPoolInput) pool(method, id string, accounts poolAccounts) (accountPool, error) {
	p := accountPool{ID: id, Name: strings.TrimSpace(in.Name), Members: map[string]time.Time{}}
	if method == http.MethodDelete {
		if in.Accounts != nil || in.Name != "" {
			return p, errBadRequest
		}
		return p, nil
	}
	if p.Name == "" || !validAccountDisplayName(p.Name) || in.Accounts == nil {
		return p, errBadRequest
	}
	if method == http.MethodPost {
		p.ID = newID()
	}
	for _, ref := range in.Accounts {
		if _, dup := p.Members[ref.ID]; dup || ref.ID == "" || ref.Revision == 0 {
			return p, errBadRequest
		}
		a := accounts[ref.ID]
		if a == nil || a.Revision != ref.Revision {
			return p, access.ErrQuotaSettingsConflict
		}
		p.Members[ref.ID] = a.CreatedAt
	}
	return p, nil
}

func (g *Gateway) handleAccountPools(w http.ResponseWriter, r *http.Request) {
	repo := g.configRepo()
	if repo == nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	rows, err := repo.ListChannels(r.Context())
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	accounts := make(poolAccounts, len(rows))
	for i := range rows {
		if rows[i].ArchivedAt == nil {
			accounts[rows[i].ID] = &rows[i]
		}
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		var pools []accountPool
		rev, err := repo.ReadSetting(r.Context(), "gateway", accountPoolTarget, &pools)
		if err != nil || (rev > 0 && pools == nil) {
			writeErr(w, errLedgerUnavailable)
			return
		}
		views := make([]accountPoolView, 0, len(pools))
		for _, pool := range pools {
			views = append(views, pool.view(accounts))
		}
		writeJSON(w, http.StatusOK, map[string]any{"revision": rev, "pools": views})
		return
	}

	var in accountPoolInput
	if err := decodeChannelJSON(r.Body, &in); err != nil || in.Revision == nil || *in.Revision < 0 {
		writeErr(w, errBadRequest)
		return
	}
	next, err := in.pool(r.Method, r.PathValue("id"), accounts)
	if err != nil {
		writeErr(w, err)
		return
	}
	actor := g.auditActor(w, r)
	refs := make(poolAccounts)
	if r.Method != http.MethodDelete {
		for _, ref := range in.Accounts {
			if a := accounts[ref.ID]; a != nil {
				refs[ref.ID] = a
			}
		}
	}
	rev, err := access.UpdateAccountSetting(r.Context(), repo, refs, accountPoolTarget, func(cur int64, decode func(any) error) (int64, any, access.AuditEvent, error) {
		if cur != *in.Revision {
			return 0, nil, access.AuditEvent{}, access.ErrQuotaSettingsConflict
		}
		var pools []accountPool
		if err := decode(&pools); err != nil || cur > 0 && pools == nil {
			return 0, nil, access.AuditEvent{}, errLedgerUnavailable
		}
		index := -1
		var old accountPool
		for i, p := range pools {
			if p.ID == next.ID {
				index, old = i, p
			} else if strings.EqualFold(p.Name, next.Name) {
				return 0, nil, access.AuditEvent{}, errBadRequest
			}
		}
		action := "account_pool.update"
		switch {
		case r.Method == http.MethodPost && index < 0:
			action = "account_pool.create"
			pools = append(pools, next)
		case index < 0 || r.Method == http.MethodPost:
			return 0, nil, access.AuditEvent{}, access.ErrQuotaSettingsConflict
		case r.Method == http.MethodDelete:
			action = "account_pool.delete"
			pools = slices.Delete(pools, index, index+1)
		default:
			for id, created := range old.Members {
				// A stale editor may still have the old ID checked.
				if replacement, ok := next.Members[id]; ok && !created.Equal(replacement) {
					return 0, nil, access.AuditEvent{}, access.ErrQuotaSettingsConflict
				}
			}
			pools[index] = next
		}
		ev := accountPoolAudit(actor, action, old, next, accounts)
		return cur, pools, ev, nil
	})
	if err != nil {
		if !errors.Is(err, access.ErrQuotaSettingsConflict) && !errors.Is(err, errBadRequest) {
			err = errLedgerUnavailable
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": next.ID, "revision": rev})
}

func accountPoolAudit(actor auditActorContext, action string, old, next accountPool, accounts poolAccounts) access.AuditEvent {
	var changes access.AuditChanges
	changes.Add("", "name", old.Name, next.Name)
	prev := old.view(accounts)
	for _, id := range prev.AccountIDs {
		if _, kept := next.Members[id]; !kept {
			changes.Add(accounts[id].Name, "in_account_pool", "true", "false")
		}
	}
	for _, id := range next.view(accounts).AccountIDs {
		if _, kept := old.Members[id]; !kept {
			changes.Add(accounts[id].Name, "in_account_pool", "false", "true")
		}
	}
	if missing := prev.Missing; missing > 0 {
		changes.Add("", "missing_accounts", strconv.Itoa(missing), "0")
	}
	name := next.Name
	if name == "" {
		name = old.Name
	}
	return routeAudit(actor, action, "gateway", accountPoolTarget, name, "", changes)
}
