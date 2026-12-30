package gateway

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/pricing"
)

// A limit that cannot be read is unknown. The key must not work without it, and
// no list may show the key as one without limits.
func checkDamagedKeyLimits(t *testing.T, e *env, damages map[string]string) {
	t.Helper()
	_, sent := addPoolDeployment(t, e, "a", chatAPI, 0, poolReply(chatAPI))
	price := int64(1_000_000) // a budget needs one
	e.g.channels.rows[0].RateCard = &pricing.RateCard{InputMicrodollarsPer1M: &price, OutputMicrodollarsPer1M: &price}
	budget, later := int64(5_000_000), time.Now().Add(24*time.Hour)
	db := e.g.Access.SQLiteStore().DB()
	for name, set := range damages {
		t.Run(name, func(t *testing.T) {
			key, meta, err := e.g.Access.CreateScopedKey(t.Context(), "bob", name, access.ScopedKeyOptions{
				ExpiresAt: &later, AllowedModels: []string{"pool"}, SubBudgetMicros: &budget, SubBudgetCurrency: "USD", IPAllowlistCIDR: "192.0.2.0/24"})
			if err != nil {
				t.Fatal(err)
			}
			send := func() (int, string) {
				w := limitsResponse(e, "POST", "/v1/chat/completions", "", key, poolChat)
				if w.Code == 503 {
					unreadableAnswer(t, w)
					checkRetryHeaders(t, w, "true", "")
				}
				return w.Code, w.Body.String()
			}
			listed := func() map[string]any {
				var got struct{ Keys []map[string]any }
				w := limitsRequest(t, e, "GET", "/portal/api/keys", "bob", "", "", 200)
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				for _, k := range got.Keys {
					if k["id"] == meta.ID {
						return k
					}
				}
				t.Fatalf("the key is missing: %s", w.Body)
				return nil
			}
			if code, body := send(); code != 200 {
				t.Fatalf("before: HTTP %d %s", code, body)
			}
			if k := listed(); k["limits_unreadable"] != nil || k["allowed_models"] == nil {
				t.Fatalf("before: %v", k)
			}

			before := sent.Load()
			if _, err := db.Exec(`UPDATE api_keys SET ` + set + ` WHERE id = '` + meta.ID + `'`); err != nil {
				t.Fatal(err)
			}
			if code, body := send(); code != 503 || sent.Load() != before {
				t.Errorf("HTTP %d, %d requests sent: %s", code, sent.Load()-before, body)
			}
			k := listed()
			if k["limits_unreadable"] != true {
				t.Errorf("the list shows a key without limits: %v", k)
			}
			for _, field := range []string{"allowed_models", "sub_budget_micros", "expires_at", "ip_allowlist_cidr"} {
				if k[field] != nil {
					t.Errorf("the list shows %s of a key whose limits are not known: %v", field, k[field])
				}
			}

			// A key that has ended stays ended.
			if _, err := e.g.Access.RevokeKey("bob", meta.ID); err != nil {
				t.Fatal(err)
			}
			if code, body := send(); code != 401 {
				t.Errorf("revoked: HTTP %d %s", code, body)
			}
		})
	}
}

var damagedKeyLimits = map[string]string{
	"models cut off":      `allowed_models_json = '["pool'`,
	"models of old shape": `allowed_models_json = '{"pool":true}'`,
	"models null":         `allowed_models_json = 'null'`,
	"models empty":        `allowed_models_json = '[]'`,
	"models blank":        `allowed_models_json = ''`,
	"nameless model":      `allowed_models_json = '[" "]'`,
	"negative budget":     `sub_budget_micros = -1`,
	"unknown currency":    `sub_budget_currency = '?'`,
	"expiry":              `expires_at = 'tomorrow'`,
	"blank expiry":        `expires_at = ''`,
	"addresses":           `ip_allowlist_cidr = '192.0.2.0/99'`,
	"blank addresses":     `ip_allowlist_cidr = ' '`,
}

func TestDamagedKeyLimitsAreUnknown(t *testing.T) {
	e := setup(t)
	statsSession(t, e)
	attachTempSQLiteStore(t, e, true)
	damages := map[string]string{"budget is no number": `sub_budget_micros = 'five'`}
	for name, set := range damagedKeyLimits {
		damages[name] = set
	}
	checkDamagedKeyLimits(t, e, damages)
}

func TestPostgresDamagedKeyLimitsAreUnknown(t *testing.T) {
	checkDamagedKeyLimits(t, postgresFixture(t, postgresTestDSN(t)), damagedKeyLimits)
}

// The groups decide what a caller may do and which limits apply.
func TestDamagedGroupsAreUnknown(t *testing.T) {
	e := alertReplica(t, filepath.Join(t.TempDir(), "groups.db"), RoleAll)
	if _, err := e.g.Access.EnsureUser("erin", "Erin", "erin@example.com", []string{"eng"}); err != nil {
		t.Fatal(err)
	}
	personal, _, err := e.g.Access.CreateKey("erin", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	account, err := e.g.Access.SaveServiceAccount(t.Context(), "", access.ServiceAccountChange{Revision: new(uint64), Name: "ci", Owner: "alice", Groups: []string{"eng"}}, access.AuditEvent{Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	_, _, service, err := e.g.Access.IssueServiceKey(t.Context(), account.ID, access.ServiceAccountChange{Revision: &account.Revision, Name: "ci"}, access.AuditEvent{Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{"personal": personal, "service": service}
	for name, key := range keys {
		if w := limitsResponse(e, "POST", "/v1/chat/completions", "", key, poolChat); w.Code != 200 {
			t.Fatalf("%s before: HTTP %d %s", name, w.Code, w.Body)
		}
	}
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`UPDATE principals SET groups_json = '["eng'`); err != nil {
		t.Fatal(err)
	}
	for name, key := range keys {
		w := limitsResponse(e, "POST", "/v1/chat/completions", "", key, poolChat)
		unreadableAnswer(t, w)
		if strings.Contains(w.Body.String(), "eng") {
			t.Errorf("%s: the answer has the saved text: %s", name, w.Body)
		}
	}
}
