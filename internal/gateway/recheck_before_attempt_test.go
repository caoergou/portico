package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/manifest"
)

func limitedReply(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }

// A session that ends while a request waits for the first provider sends nothing to the next one.
func TestEndedSessionStopsTheNextAttempt(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(e *env, admin, bob *http.Cookie, id string) *httptest.ResponseRecorder // nil: the session goes on
	}{
		{name: "session goes on"},
		{"signed out", func(e *env, _, bob *http.Cookie, _ string) *httptest.ResponseRecorder {
			return browse(e, "POST", "/auth/logout", bob)
		}},
		{"ended by an administrator", func(e *env, admin, _ *http.Cookie, id string) *httptest.ResponseRecorder {
			return browse(e, "POST", bobSignIns+"/"+id+"/end", admin)
		}},
		{"signed out everywhere", func(e *env, admin, _ *http.Cookie, _ string) *httptest.ResponseRecorder {
			return browse(e, "POST", "/admin/api/people/bob/sign-out", admin)
		}},
	} {
		for path, body := range map[string]string{
			"/portal/api/try/chat/completions": poolChat,
			"/portal/api/try":                  `{"model":"pool","prompt":"hi"}`,
		} {
			t.Run(tc.name+path, func(t *testing.T) {
				eachStore(t, func(t *testing.T, e *env) {
					useSessions(t, e)
					admin, bob := signInFrom(t, e, "alice", "10.0.0.2", chromeOnWindows), signInFrom(t, e, "bob", "192.0.2.40", chromeOnWindows)
					id := signInsOf(t, e, ownSignIns, bob).Browsers[0].ID
					quiet := time.Now().Add(-2 * access.SignInActivityInterval).UnixMilli()
					_, first := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, r *http.Request) {
						if tc.end != nil {
							if got := tc.end(e, admin, bob, id); got.Code/100 != 2 {
								t.Errorf("end: %d %s", got.Code, got.Body)
							}
						} else if _, err := e.g.Access.SQLiteStore().DB().Exec(rebindFor(e, `UPDATE sign_ins SET active_ms = ? WHERE user_id = 'bob'`), quiet); err != nil {
							t.Error(err)
						}
						limitedReply(w, r)
					})
					_, next := addPoolDeployment(t, e, "b", chatAPI, 5, poolReply(chatAPI))
					r := httptest.NewRequest("POST", path, strings.NewReader(body))
					r.Header.Set("Content-Type", "application/json")
					r.Header.Set("Origin", e.g.Cfg.PublicURL)
					r.AddCookie(bob)
					w := httptest.NewRecorder()
					e.requestHandler().ServeHTTP(w, r)
					e.g.Bus.Wait()
					want := int32(0)
					if tc.end == nil {
						want = 1
					}
					if first.Load() != 1 || next.Load() != want || (w.Code == 200) != (tc.end == nil) {
						t.Fatalf("%d, sent %d and %d, want 1 and %d: %s", w.Code, first.Load(), next.Load(), want, w.Body)
					}
					if tc.end != nil {
						return
					}
					// Checking again is a read: it does not record another use of the session.
					var active int64
					if err := e.g.Access.SQLiteStore().DB().QueryRow(`SELECT active_ms FROM sign_ins WHERE user_id = 'bob'`).Scan(&active); err != nil || active != quiet {
						t.Errorf("last activity %d, want %d (%v)", active, quiet, err)
					}
				})
			})
		}
	}
}

// Every attempt is reserved against the limits that hold when it is sent.
func TestNextAttemptUsesCurrentLimits(t *testing.T) {
	const big = int64(1_000_000_000)
	var account access.ServiceAccount
	service := func(t *testing.T, e *env) (string, string) {
		var err error
		account, err = e.g.Access.SaveServiceAccount(t.Context(), "", access.ServiceAccountChange{Name: "ci", Owner: "alice", Groups: []string{"eng"}, Revision: new(uint64)}, access.AuditEvent{Actor: "alice", RequestID: "account"})
		if err != nil {
			t.Fatal(err)
		}
		var meta access.ServiceKey
		var plain string
		account.Revision, meta, plain, err = e.g.Access.IssueServiceKey(t.Context(), account.ID, access.ServiceAccountChange{Name: "ci", Revision: &account.Revision}, access.AuditEvent{Actor: "alice", RequestID: "key"})
		if err != nil {
			t.Fatal(err)
		}
		return plain, meta.ID
	}
	personal := func(t *testing.T, e *env) (string, string) {
		plain, p := cappedKey(t, e, "bob", "capped", big)
		return plain, p.KeyID
	}
	set := func(micros int64) func(*testing.T, *env, string) {
		return func(t *testing.T, e *env, id string) {
			if _, err := e.g.Access.SQLiteStore().DB().Exec(rebindFor(e, `UPDATE api_keys SET sub_budget_micros=?, sub_budget_currency='USD' WHERE id=?`), micros, id); err != nil {
				t.Error(err)
			}
		}
	}
	replace := func(graceHours int) func(*testing.T, *env, string) {
		return func(t *testing.T, e *env, id string) {
			for _, k := range e.g.Access.ListKeys("bob") {
				if k.ID == id {
					if _, err := e.g.Access.ReplacePersonalKey(t.Context(), "bob", id, k.Prefix, graceHours, access.AuditEvent{Actor: "bob", RequestID: "replace"}); err != nil {
						t.Error(err)
					}
				}
			}
		}
	}
	none := func(*testing.T, *env, string) {}
	for _, tc := range []struct {
		name   string
		key    func(*testing.T, *env) (plain, id string)
		change func(*testing.T, *env, string)
		sent   int32 // to the second provider
	}{
		{"nothing changed", personal, none, 1},
		{"amount lowered", personal, set(1), 0},
		{"amount lowered, service account", service, set(1), 0},
		{"service account", service, none, 1},
		{"service account moved to a group with a limit", service, func(t *testing.T, e *env, _ string) {
			if _, err := e.g.Access.SaveServiceAccount(t.Context(), account.ID, access.ServiceAccountChange{Name: account.Name, Owner: account.Owner, Groups: []string{"frugal"}, Revision: &account.Revision}, access.AuditEvent{Actor: "alice", RequestID: "move"}); err != nil {
				t.Error(err)
			}
		}, 0},
		{"configured key", func(*testing.T, *env) (string, string) { return "kb", "" }, none, 1},
		{"key replaced, old one still valid", personal, replace(1), 1},
		{"key replaced at once", personal, replace(0), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachStore(t, func(t *testing.T, e *env) {
				limitsRequest(t, e, "PUT", limitsGroup+"frugal", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1}]}`, 200)
				plain, id := tc.key(t, e)
				first := pricedPoolDeployment(t, e, "a", 20, func(w http.ResponseWriter, r *http.Request) {
					tc.change(t, e, id)
					limitedReply(w, r)
				})
				next := pricedPoolDeployment(t, e, "b", 5, poolReply(chatAPI))
				w := limitsResponse(e, "POST", "/v1/chat/completions", "", plain, `{"model":"pool","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)
				if first.Load() != 1 || next.Load() != tc.sent || (w.Code == 200) != (tc.sent == 1) {
					t.Fatalf("%d, sent %d and %d, want 1 and %d: %s", w.Code, first.Load(), next.Load(), tc.sent, w.Body)
				}
			})
		})
	}
}

// A sign-in on another browser can move a member to other groups while a request
// from the console waits for the first provider.
func TestNextAttemptUsesCurrentGroupsOfASession(t *testing.T) {
	for _, limited := range []bool{true, false} {
		eachStore(t, func(t *testing.T, e *env) {
			useSessions(t, e)
			e.g.Cfg.OIDC = &config.OIDC{GroupsClaim: "groups", GroupMap: map[string]string{"frugal": "frugal"}}
			e.g.Cfg.Groups["frugal"] = config.Group{Allow: []string{"model:*"}, Budget: map[string]float64{"USD": 0.00001}}
			amount := 1_000_000
			if limited {
				amount = 1
			}
			limitsRequest(t, e, "PUT", limitsGroup+"frugal", "alice", "", fmt.Sprintf(`{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":%d}]}`, amount), 200)
			bob := signInFrom(t, e, "bob", "192.0.2.40", chromeOnWindows)
			first := pricedPoolDeployment(t, e, "a", 20, func(w http.ResponseWriter, r *http.Request) {
				if ok, err := e.g.Access.SyncOIDCIdentity(t.Context(), "bob", "", "", nil, []string{"frugal"}, "sign-in"); !ok || err != nil {
					t.Errorf("move: %v %v", ok, err)
				}
				limitedReply(w, r)
			})
			next := pricedPoolDeployment(t, e, "b", 5, poolReply(chatAPI))
			r := fromBrowser("POST", "/portal/api/try/chat/completions", "192.0.2.40", chromeOnWindows)
			r.Body = io.NopCloser(strings.NewReader(poolChat))
			r.Header.Set("Origin", e.g.Cfg.PublicURL)
			r.AddCookie(bob)
			w := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(w, r)
			e.g.Bus.Wait()
			want := int32(1)
			if limited {
				want = 0
			}
			if first.Load() != 1 || next.Load() != want || (w.Code == 200) == limited {
				t.Fatalf("limited %v: %d, sent %d and %d: %s", limited, w.Code, first.Load(), next.Load(), w.Body)
			}
			if limited {
				return
			}
			metrics := httptest.NewRecorder()
			e.g.metrics.ServeHTTP(metrics, httptest.NewRequest("GET", "/metrics", nil))
			if !strings.Contains(metrics.Body.String(), `tollarch_soft_budget_alerts_total{scope="user"`) {
				t.Error("the budget of the current group was not checked")
			}
		})
	}
}

// Without access no other route is tried, so the caller is not looked up for each of them.
func TestLostAccessEndsTheBatch(t *testing.T) {
	for _, lost := range []error{access.ErrUnauthenticated, access.ErrStoreUnreadable} {
		e := limitsFixture(t)
		useSessions(t, e)
		bob := signInFrom(t, e, "bob", "192.0.2.40", chromeOnWindows)
		sent, reads := new(atomic.Int32), new(atomic.Int32)
		session := e.g.Access.SQLiteStore().Session
		e.g.Auth.UseSessions(func(ctx context.Context, user, id string) (string, time.Time, error) {
			if user == "bob" && sent.Load() > 0 {
				reads.Add(1)
				return "", time.Time{}, lost
			}
			return session(ctx, user, id)
		})
		for _, id := range []string{"a", "b", "c", "d"} {
			addPoolDeployment(t, e, id, chatAPI, 20, func(w http.ResponseWriter, r *http.Request) {
				sent.Add(1)
				limitedReply(w, r)
			})
		}
		r := fromBrowser("POST", "/portal/api/try/chat/completions", "192.0.2.40", chromeOnWindows)
		r.Body = io.NopCloser(strings.NewReader(poolChat))
		r.Header.Set("Origin", e.g.Cfg.PublicURL)
		r.AddCookie(bob)
		w := httptest.NewRecorder()
		e.g.Handler().ServeHTTP(w, r)
		e.g.Bus.Wait()
		if sent.Load() != 1 || reads.Load() != 1 || w.Code != http.StatusTooManyRequests {
			t.Errorf("%v: %d, sent %d, looked up %d times: %s", lost, w.Code, sent.Load(), reads.Load(), w.Body)
		}
	}
}

func TestRecheckRefusesAnotherCaller(t *testing.T) {
	e := useSessions(t, limitsFixture(t))
	check := func(name string, start access.Principal, cookie *http.Cookie, key string, want error) {
		t.Helper()
		r := httptest.NewRequest("POST", "/portal/api/try/chat/completions", nil)
		if cookie != nil {
			r.AddCookie(cookie)
		} else {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, &start))
		if p, err := e.g.currentModelPrincipal(r); !errors.Is(err, want) || (p == nil) != (want != nil) {
			t.Errorf("%s: %+v %v", name, p, err)
		}
	}
	bob := signInFrom(t, e, "bob", "192.0.2.40", chromeOnWindows)
	check("same member", access.Principal{User: "bob"}, bob, "", nil)
	check("another member", access.Principal{User: "alice"}, bob, "", access.ErrUnauthenticated)
	check("another kind", access.Principal{User: "bob", Kind: access.PrincipalKindService}, nil, "kb", access.ErrUnauthenticated)
}

// The record of a request that loses access between two attempts is complete.
func TestLostAccessSettlesTheRecord(t *testing.T) {
	audio := func(add func(*multipart.Writer)) (string, string) {
		var body strings.Builder
		form := multipart.NewWriter(&body)
		add(form)
		_ = form.Close()
		return body.String(), form.FormDataContentType()
	}
	upload, uploadType := audio(func(form *multipart.Writer) {
		_ = form.WriteField("model", "m")
		file, _ := form.CreateFormFile("file", "a.wav")
		_, _ = file.Write([]byte("RIFF"))
	})
	for _, tc := range []struct{ path, contentType, body string }{
		{"/v1/embeddings", "application/json", `{"model":"m","input":"x"}`},
		{"/v1/rerank", "application/json", `{"model":"m","query":"x","documents":["y"]}`},
		{"/v1/audio/speech", "application/json", `{"model":"m","input":"x","voice":"alloy"}`},
		{"/v1/audio/transcriptions", uploadType, upload},
	} {
		t.Run(tc.path, func(t *testing.T) {
			var e *retrievalTestEnv
			var sent [2]atomic.Int32
			var plugins []*manifest.Manifest
			for i := range sent {
				provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					sent[i].Add(1)
					e.g.Cfg.Groups["retrieval"] = config.Group{}
					w.WriteHeader(http.StatusServiceUnavailable)
				}))
				t.Cleanup(provider.Close)
				id := []string{"embed-primary", "embed-backup"}[i]
				plugins = append(plugins, &manifest.Manifest{ID: id, Kind: "model", Catalog: &manifest.Catalog{Provider: "embed-primary"},
					Models: []string{"m"}, Priority: 10 - i, Upstream: manifest.Upstream{URL: provider.URL + "/v1", Protocol: "openai-chat"}})
			}
			e = newRetrievalTestEnv(t, plugins)
			e.g.Access.UseStore(filepath.Join(t.TempDir(), "state.json"))
			t.Cleanup(func() { _ = e.g.Access.Close() })
			if err := e.ledger.AttachStore(e.g.Access.Store()); err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
			r.Header.Set("Content-Type", tc.contentType)
			r.Header.Set("Authorization", "Bearer "+e.aliceKey)
			w := httptest.NewRecorder()
			e.srv.Config.Handler.ServeHTTP(w, r)
			e.g.Bus.Wait()
			if w.Code != http.StatusForbidden || sent[0].Load() != 1 || sent[1].Load() != 0 {
				t.Fatalf("%d, sent %d and %d: %s", w.Code, sent[0].Load(), sent[1].Load(), w.Body)
			}
			rows, err := e.ledger.Recent("alice", 10)
			if err != nil || len(rows) != 1 || rows[0].Status != "error" || len(rows[0].Attempts) != 1 {
				t.Errorf("record: %+v %v", rows, err)
			}
		})
	}
}
