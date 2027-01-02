package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/hooks"
)

func cutoverRoutes(t *testing.T, e *env) (*atomic.Int32, *atomic.Int32) {
	t.Helper()
	a := slotRoute(t, e, "alpha", 1_000_000, poolReply(chatAPI))
	b := slotRoute(t, e, "beta", 2_000_000, func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "beta" {
			t.Errorf("model sent to replacement = %q, %v", body.Model, err)
		}
		poolReply(chatAPI)(w, r)
	})
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", createCoding, 200)
	return a, b
}

func checkCutoverRequest(t *testing.T, e *env, a, b *atomic.Int32) {
	t.Helper()
	w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", slotChat, 200)
	ev := limitsLedgerEvent(t, e, w)
	if a.Load() != 0 || b.Load() != 1 || ev.UserID != "bob" || ev.RequestedModel != "tollarch/coding" ||
		ev.SlotRevision != 2 || ev.Capability != "model:managed/beta" || ev.UpstreamModel != "beta" ||
		ev.Microdollars == nil || *ev.Microdollars != 36 || ev.CostPending {
		t.Fatalf("expected one call priced at the replacement rate, hits %d/%d, row %+v", a.Load(), b.Load(), ev)
	}
}

// The independent proxy has not run its next revision poll.
func TestPostgresSlotCutover(t *testing.T) {
	dsn := postgresTestDSN(t)
	admin := postgresFixture(t, dsn)
	a, b := cutoverRoutes(t, admin)
	proxy := postgresFixture(t, dsn)
	saveReviewedSlot(t, admin, updateCoding, getSlotDecision(t, admin, updateCoding), 200)
	if cached, ok := proxy.g.lookupSlot("tollarch/coding"); !ok || cached.Revision != 1 || cached.PrimaryModel != "alpha" {
		t.Fatal("the proxy must still have the old binding")
	}
	checkCutoverRequest(t, proxy, a, b)

	key, _, err := proxy.g.Access.CreateScopedKey(t.Context(), "bob", "only-alpha", access.ScopedKeyOptions{AllowedModels: []string{"alpha"}})
	if err != nil {
		t.Fatal(err)
	}
	w := limitsRequest(t, proxy, "POST", "/v1/chat/completions", "", key, slotChat, 403)
	if ev := limitsLedgerEvent(t, proxy, w); ev.SlotRevision != 2 || ev.Status != "denied" || a.Load() != 0 || b.Load() != 1 {
		t.Fatalf("old target's grant crossed the switch, hits %d/%d, row %+v", a.Load(), b.Load(), ev)
	}
}

// Race the binding change after the request has chosen alpha but before the
// store commits the first intent. Only a fresh request may call beta.
func TestSlotCutoverBeforeIntent(t *testing.T) {
	for _, tc := range []struct {
		name, path, body string
	}{
		{"chat", "/v1/chat/completions", slotChat},
		{"held", "/v1/chat/completions", slotChat},
		{"embedding", "/v1/embeddings", `{"model":"tollarch/coding","input":"hello"}`},
		{"speech", "/v1/audio/speech", `{"model":"tollarch/coding","input":"hello","voice":"alloy"}`},
		{"transcription", "/v1/audio/transcriptions", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := limitsFixture(t)
			a, b := cutoverRoutes(t, e)
			if tc.name == "held" {
				limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":5000000}]}`, 200)
			}
			changed := false
			e.g.Bus.On(hooks.QuotaReserve, "test/switch", 0, func(context.Context, any) (any, error) {
				if !changed {
					changed = true
					saveReviewedSlot(t, e, updateCoding, getSlotDecision(t, e, updateCoding), 200)
				}
				return nil, nil
			})
			body, contentType := []byte(tc.body), "application/json"
			if tc.name == "transcription" {
				body, contentType = makeMultipartBody(t, map[string]string{"model": "tollarch/coding"}, "file", "sample.wav", []byte("RIFFmock"))
			}
			r := httptest.NewRequest("POST", tc.path, bytes.NewReader(body))
			r.Header.Set("Authorization", "Bearer kb")
			r.Header.Set("Content-Type", contentType)
			w := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(w, r)
			e.g.Bus.Wait()
			if !changed || a.Load() != 0 || b.Load() != 0 {
				t.Fatalf("switch = %v, hits %d/%d, status %d", changed, a.Load(), b.Load(), w.Code)
			}
			detail := readActionable(t, w, 503, "no_vendor")
			if w.Header().Get(retryHeader) != "true" || !strings.Contains(detail["message"].(string), "changed") ||
				strings.Contains(w.Body.String(), "alpha") || strings.Contains(w.Body.String(), "beta") {
				t.Fatalf("expected a safe retry without target details, got %s, %s", w.Header().Get(retryHeader), w.Body)
			}
			ev := limitsLedgerEvent(t, e, w)
			if ev.Status != "denied" || ev.RequestedModel != "tollarch/coding" || ev.SlotRevision != 1 || ev.UserID != "bob" ||
				ev.AttemptsJSON != "[]" || !strings.Contains(ev.ErrorCode, "binding changed") {
				t.Fatalf("missing binding change refusal: %+v", ev)
			}
			var holds int
			if err := e.g.Access.SQLiteStore().DB().QueryRowContext(t.Context(), `SELECT count(*) FROM quota_reservations WHERE user_id='bob'`).Scan(&holds); err != nil || holds != 0 {
				t.Fatalf("left %d holds: %v", holds, err)
			}
			checkCutoverRequest(t, e, a, b)
		})
	}
}
