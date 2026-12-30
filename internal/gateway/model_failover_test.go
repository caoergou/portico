package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/model"
	"time"
)

func addPoolDeployment(t *testing.T, e *env, id string, protocol modelAPI, priority int32, reply http.HandlerFunc) (Channel, *atomic.Int32) {
	t.Helper()
	name := id
	if len(id) == 1 {
		name = "provider-" + id
	}
	return addNamedPoolDeployment(t, e, id, name, protocol, priority, reply)
}

// addNamedPoolDeployment lets a test keep the deployment ID, account name and
// supplier ID distinct so that assertions can tell them apart.
func addNamedPoolDeployment(t *testing.T, e *env, id, name string, protocol modelAPI, priority int32, reply http.HandlerFunc) (Channel, *atomic.Int32) {
	t.Helper()
	hits := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("X-Request-Id", "up-"+id)
		reply(w, r)
	}))
	t.Cleanup(server.Close)
	base := server.URL
	if protocol != messagesAPI {
		base += "/v1"
	}
	ch := Channel{ID: id, Name: name, Protocol: string(protocol), BaseURL: base, PublicModel: "pool", UpstreamModel: id + "-deployment", Priority: priority, Enabled: true}
	if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != 201 {
		t.Fatalf("create %s: %d %s", id, code, raw)
	}
	ch.Revision = 1
	return ch, hits
}

func poolReply(protocol modelAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if protocol == responsesAPI {
			fmt.Fprint(w, `{"id":"resp-ok","status":"completed","output":[],"usage":{"input_tokens":11,"output_tokens":7}}`)
			return
		}
		writeProtocolReply(w, string(protocol), "completion")
	}
}

func setPoolProviders(t *testing.T, e *env, ids map[string]string) {
	t.Helper()
	for _, conn := range e.g.listConnections() {
		if id, ok := ids[conn.ID]; ok {
			conn.ProviderID = strPtrOrNil(id)
			if _, err := e.g.saveConnection(conn, false); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestManagedFailoverAttemptsShareOneRequestAndUsage(t *testing.T) {
	t.Parallel()
	e := setup(t)
	_, a := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) })
	_, b := addPoolDeployment(t, e, "b", chatAPI, 5, poolReply(chatAPI))
	id, _ := protocolRequest(t, e, string(chatAPI), "pool", "kb", false)
	e.g.Bus.Wait()
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 10)
	if a.Load() != 1 || b.Load() != 1 || len(rows) != 1 || rows[0].RequestID != id || len(rows[0].Attempts) != 2 || rows[0].Status != "ok" {
		t.Fatalf("unexpected request or ledger: %d/%d %+v", a.Load(), b.Load(), rows)
	}
	first, next := rows[0].Attempts[0], rows[0].Attempts[1]
	if first.ID == "" || next.ID == "" || first.ID == next.ID ||
		first.Plugin != "channel-a" || first.UpstreamModel != "a-deployment" || first.ProviderRequestID != "up-a" || first.HTTPStatus != 429 || first.Status != "error" || len(first.Dims) != 0 ||
		next.Plugin != "channel-b" || next.UpstreamModel != "b-deployment" || next.ProviderRequestID != "up-b" || next.HTTPStatus != 200 || next.Status != "ok" {
		t.Fatalf("attempt identity, outcomes or provider attribution: %+v", rows[0])
	}
	totals := mustLedgerTotals(t, e.g.Ledger, "bob", false, false)
	if len(totals) != 1 || totals[0].Calls != 1 || totals[0].Quantities["input_tokens"] != 11 || totals[0].Quantities["output_tokens"] != 7 {
		t.Fatalf("incorrect usage for one member request: %+v", totals)
	}
}

func TestManagedFailoverHonorsErrorUsageAcrossProtocols(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ client, upstream modelAPI }{
		{chatAPI, chatAPI}, {messagesAPI, messagesAPI}, {responsesAPI, responsesAPI},
		{chatAPI, messagesAPI}, {messagesAPI, chatAPI},
	} {
		t.Run(string(tc.client)+"_via_"+string(tc.upstream), func(t *testing.T) {
			e := setup(t)
			_, primary := addPoolDeployment(t, e, "a", tc.upstream, 20, func(w http.ResponseWriter, _ *http.Request) {
				usage := `{"input_tokens":9,"output_tokens":2,"cache_read_input_tokens":4}`
				switch tc.upstream {
				case chatAPI:
					usage = `{"prompt_tokens":13,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":4}}`
				case responsesAPI:
					usage = `{"input_tokens":13,"output_tokens":2,"input_tokens_details":{"cached_tokens":4}}`
				}
				w.WriteHeader(429)
				fmt.Fprintf(w, `{"error":{"message":"private supply detail"},"usage":%s}`, usage)
			})
			_, backup := addPoolDeployment(t, e, "b", tc.upstream, 0, poolReply(tc.upstream))
			e.g.Cfg.Profile = "selfhost"
			path := protocolPath(string(tc.client))
			body := `{"model":"pool","max_tokens":32,"messages":[{"role":"user","content":"hello"}]}`
			if tc.client == responsesAPI {
				path = "/v1/responses"
				body = `{"model":"pool","input":"hello"}`
			}
			request := httptest.NewRequest("POST", path, strings.NewReader(body))
			request.Header.Set("Authorization", "Bearer kb")
			response := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(response, request)
			e.g.Bus.Wait()
			if response.Code != 429 || response.Header().Get("X-Should-Retry") != "false" || strings.Contains(response.Body.String(), "private supply detail") || primary.Load() != 1 || backup.Load() != 0 {
				t.Fatalf("failed to preserve metered rejection: HTTP %d %v, calls %d/%d", response.Code, response.Header(), primary.Load(), backup.Load())
			}
			rows := mustLedgerRecent(t, e.g.Ledger, "bob", 10)
			if len(rows) != 1 || rows[0].RequestID != response.Header().Get("X-Tollarch-Request-Id") || len(rows[0].Attempts) != 1 || rows[0].Attempts[0].HTTPStatus != 429 || rows[0].Attempts[0].DeploymentID != "a" || len(rows[0].Attempts[0].Dims) != 3 {
				t.Fatalf("wrong upstream attempt: %+v", rows)
			}
			totals := mustLedgerTotals(t, e.g.Ledger, "bob", false, false)
			if len(totals) != 1 || !maps.Equal(totals[0].Quantities, map[string]float64{"input_tokens": 9, "output_tokens": 2, "cache_read_tokens": 4}) {
				t.Fatalf("wrong reported usage: %+v", totals)
			}
		})
	}
}

func TestManagedFailoverKeepsInterruptedStreamOnOriginalDeployment(t *testing.T) {
	t.Parallel()
	e := setup(t)
	_, a := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, _ *http.Request) {
		writeProtocolReply(w, string(chatAPI), "interrupted")
	})
	_, b := addPoolDeployment(t, e, "b", chatAPI, 0, poolReply(chatAPI))
	id, raw := protocolRequest(t, e, string(chatAPI), "pool", "kb", true)
	validateProtocolResponse(t, string(chatAPI), "interrupted", raw)
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 10)
	if a.Load() != 1 || b.Load() != 0 || len(rows) != 1 || rows[0].RequestID != id || rows[0].Status != "error" || len(rows[0].Attempts) != 1 {
		t.Fatalf("interrupted stream was retried or recorded as completed: %d/%d %+v", a.Load(), b.Load(), rows)
	}
}

func TestManagedFailoverChecksProtocolBeforeLimitingCandidates(t *testing.T) {
	t.Parallel()
	for _, client := range []modelAPI{chatAPI, messagesAPI, responsesAPI} {
		t.Run(string(client), func(t *testing.T) {
			e := setup(t)
			wrong, path := responsesAPI, protocolPath(string(client))
			body := hi("pool")
			body["max_tokens"] = 32
			switch client {
			case chatAPI:
				body["logprobs"] = true
			case messagesAPI:
				body["top_k"] = 5
			case responsesAPI:
				wrong, path = messagesAPI, "/v1/responses"
				body = map[string]any{"model": "pool", "input": "hello"}
			}
			body["provider"] = map[string]bool{"allow_fallbacks": false}
			_, unsuitable := addPoolDeployment(t, e, "first", wrong, 20, poolReply(wrong))
			_, suitable := addPoolDeployment(t, e, "second", client, 1, poolReply(client))
			code, _, raw := e.do("POST", path, "kb", body)
			rows := mustLedgerRecent(t, e.g.Ledger, "bob", 10)
			if code != 200 || unsuitable.Load() != 0 || suitable.Load() != 1 || len(rows) != 1 || len(rows[0].Attempts) != 1 || rows[0].Plugin != "channel-second" {
				t.Fatalf("status %d body %s; deployment calls %d/%d, rows %+v", code, raw, unsuitable.Load(), suitable.Load(), rows)
			}
		})
	}
}

func TestManagedEligibilityBeforeCooldown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, body  string
		compatible, other modelAPI
	}{
		{"chat", "/v1/chat/completions", `"logprobs":true,"messages":[{"role":"user","content":"hi"}]`, chatAPI, responsesAPI},
		{"messages", "/v1/messages", `"max_tokens":32,"top_k":5,"messages":[{"role":"user","content":"hi"}]`, messagesAPI, responsesAPI},
		{"responses", "/v1/responses", `"input":"hi"`, responsesAPI, messagesAPI},
		{"messages-chat", "/v1/messages", `"max_tokens":32,"top_k":5,"messages":[{"role":"user","content":"hi"}]`, messagesAPI, chatAPI},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
			e.g.SetRouterClock(func() time.Time { return now })
			_, cooling := addPoolDeployment(t, e, "primary", tc.compatible, 20, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "11")
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, `{"error":{"message":"limited"}}`)
			})
			_, incompatible := addPoolDeployment(t, e, "wrong", tc.other, 10, poolReply(tc.other))
			call := func(pin, prefs string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(`{"model":"pool",`+tc.body+prefs+`}`))
				r.Header.Set("Authorization", "Bearer kb")
				if pin != "" {
					r.Header.Set("X-Tollarch-Channel", memberPin(t, e, "kb", "pool", pin))
				}
				w := httptest.NewRecorder()
				e.requestHandler().ServeHTTP(w, r)
				e.g.Bus.Wait()
				return w
			}
			if w := call("primary", ""); w.Code != http.StatusTooManyRequests || cooling.Load() != 1 || incompatible.Load() != 0 {
				t.Fatalf("seed cooldown: status=%d hits=%d/%d", w.Code, cooling.Load(), incompatible.Load())
			}
			now = now.Add(3 * time.Second)
			const noFallback = `,"provider":{"allow_fallbacks":false}`
			assertCooldown := func(t *testing.T, pin, prefs string) {
				t.Helper()
				w := call(pin, prefs)
				id := w.Header().Get("X-Tollarch-Request-Id")
				if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "8" || id == "" || !strings.Contains(w.Body.String(), "rate_limited") || cooling.Load() != 1 || incompatible.Load() != 0 {
					t.Fatalf("want 503, Retry-After=8 and zero new upstream hits: status=%d retry=%q id=%q hits=%d/%d body=%s", w.Code, w.Header().Get("Retry-After"), id, cooling.Load(), incompatible.Load(), w.Body.String())
				}
				rows := mustLedgerRecent(t, e.g.Ledger, "bob", 1)
				if len(rows) != 1 || rows[0].RequestID != id || len(rows[0].Attempts) != 0 || len(rows[0].Skipped) != 1 || rows[0].Skipped[0].DeploymentID != "primary" || rows[0].Skipped[0].Reason != "rate_limited" {
					t.Fatalf("missing cooldown trace: %+v", rows)
				}
				t.Logf("request_id=%s status=503 retry_after=8 upstream_delta=0", id)
			}
			t.Run("unrestricted", func(t *testing.T) { assertCooldown(t, "", "") })
			t.Run("no-fallback", func(t *testing.T) { assertCooldown(t, "", noFallback) })
			_, backup := addNamedPoolDeployment(t, e, "backup-deployment", "Backup Account", tc.compatible, 0, poolReply(tc.compatible))
			setPoolProviders(t, e, map[string]string{"backup-deployment": "standby-relay"})
			t.Run("pinned", func(t *testing.T) {
				assertCooldown(t, "primary", "")
				if backup.Load() != 0 {
					t.Fatalf("pinned call reached backup: hits=%d", backup.Load())
				}
			})
			t.Run("healthy-backup", func(t *testing.T) {
				w := call("", noFallback)
				if w.Code != http.StatusOK || w.Header().Get("X-Tollarch-Provider") != "standby-relay" || w.Header().Get("X-Tollarch-Fallback-From") != "" || cooling.Load() != 1 || incompatible.Load() != 0 || backup.Load() != 1 {
					t.Fatalf("want compatible backup as sole attempt: status=%d provider=%q hits=%d/%d/%d body=%s", w.Code, w.Header().Get("X-Tollarch-Provider"), cooling.Load(), incompatible.Load(), backup.Load(), w.Body.String())
				}
			})
			t.Run("default-fallback", func(t *testing.T) {
				before := backup.Load()
				w := call("", "")
				if w.Code != http.StatusOK || w.Header().Get("X-Tollarch-Provider") != "standby-relay" || w.Header().Get("X-Tollarch-Fallback-From") != "" || cooling.Load() != 1 || incompatible.Load() != 0 || backup.Load() != before+1 {
					t.Fatalf("want compatible healthy backup only: status=%d provider=%q hits=%d/%d/%d body=%s", w.Code, w.Header().Get("X-Tollarch-Provider"), cooling.Load(), incompatible.Load(), backup.Load(), w.Body.String())
				}
			})
		})
	}
}

func TestManagedEligibilityBeforeWRRAuthorization(t *testing.T) {
	t.Parallel()
	e := setup(t)
	_, a := addPoolDeployment(t, e, "a", chatAPI, 10, poolReply(chatAPI))
	_, b := addPoolDeployment(t, e, "b", chatAPI, 10, poolReply(chatAPI))
	var deny atomic.Bool
	deny.Store(true)
	e.g.Bus.On(hooks.Entitle, "test/deny", 0, func(context.Context, any) (any, error) {
		if deny.Load() {
			return nil, access.ErrNotEntitled
		}
		return nil, nil
	})
	path := "/v1/chat/completions"
	if code, _, _ := e.do("POST", path, "kb", hi("pool")); code != http.StatusForbidden || a.Load()+b.Load() != 0 {
		t.Fatalf("denied call: status=%d hits=%d/%d", code, a.Load(), b.Load())
	}
	deny.Store(false)
	if code, _, _ := e.do("POST", path, "kb", hi("pool")); code != http.StatusOK || a.Load() != 1 || b.Load() != 0 {
		t.Fatalf("denied request must not consume first WRR turn: status=%d hits=%d/%d", code, a.Load(), b.Load())
	}
}

func TestManagedLateRevocationDoesNotConsumeWRRTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	const capability = "model:managed/pool"
	_, aHits := addPoolDeployment(t, e, "a", chatAPI, 10, poolReply(chatAPI))
	_, bHits := addPoolDeployment(t, e, "b", chatAPI, 10, poolReply(chatAPI))

	// 为 carol 授予模型权限，以便其通过前置鉴权并在 QuotaReserve 阶段被撤销。
	code, pending, _ := e.do("POST", "/portal/api/requests", "kc", map[string]any{"capability": capability, "reason": "late-revoke"})
	if code != http.StatusCreated {
		t.Fatalf("create access request: %d", code)
	}
	if code, _, _ := e.do("POST", "/admin/api/requests/"+pending["id"].(string), "ka", map[string]bool{"approve": true}); code != http.StatusOK {
		t.Fatalf("grant: %d", code)
	}

	callAs := func(key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"hi"}]}`))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		e.g.Bus.Wait()
		return w
	}

	// 先由 bob 推进两轮（a -> b），此时下一轮应轮到 a。
	if w := callAs("kb"); w.Code != http.StatusOK || w.Header().Get("X-Tollarch-Provider") != "provider-a" {
		t.Fatalf("seed turn 1: status=%d provider=%q", w.Code, w.Header().Get("X-Tollarch-Provider"))
	}
	if w := callAs("kb"); w.Code != http.StatusOK || w.Header().Get("X-Tollarch-Provider") != "provider-b" {
		t.Fatalf("seed turn 2: status=%d provider=%q", w.Code, w.Header().Get("X-Tollarch-Provider"))
	}

	// 在 QuotaReserve 钩子中撤销 carol 的权限，模拟配额预留期间发生的并发撤销。
	e.g.Bus.On(hooks.QuotaReserve, "test/revoke-carol", 0, func(_ context.Context, payload any) (any, error) {
		call, ok := payload.(*Call)
		if ok && call.Principal != nil && call.Principal.User == "carol" {
			if revoked, err := revokeGrant(e, "carol", capability); err != nil || !revoked {
				return nil, fmt.Errorf("revoke grant failed: revoked=%v err=%w", revoked, err)
			}
		}
		return nil, nil
	})

	revokedResp := callAs("kc")
	reqID := revokedResp.Header().Get("X-Tollarch-Request-Id")
	if revokedResp.Code != http.StatusForbidden || reqID == "" || aHits.Load() != 1 || bHits.Load() != 1 {
		t.Fatalf("late revocation want 403 with request id and 0 upstream hits: status=%d id=%q hits=%d/%d body=%s",
			revokedResp.Code, reqID, aHits.Load(), bHits.Load(), revokedResp.Body.String())
	}
	rows := mustLedgerRecent(t, e.g.Ledger, "carol", 1)
	if len(rows) != 1 || rows[0].RequestID != reqID || rows[0].Status != "denied" || len(rows[0].Attempts) != 0 {
		t.Fatalf("missing denied trace for late revocation: %+v", rows)
	}

	// bob 的下一次已授权请求仍应命中未被消耗的 WRR 轮次 a，而不是跳过 a 到 b。
	nextResp := callAs("kb")
	if nextResp.Code != http.StatusOK || nextResp.Header().Get("X-Tollarch-Provider") != "provider-a" || aHits.Load() != 2 || bHits.Load() != 1 {
		t.Fatalf("late revocation consumed WRR turn: status=%d provider=%q hits=%d/%d",
			nextResp.Code, nextResp.Header().Get("X-Tollarch-Provider"), aHits.Load(), bHits.Load())
	}
}

func TestManagedReservePriorityChangeKeepsSnapshotOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		newPriority int32
	}{
		{"promote_other_during_reserve", 30},
		{"promote_to_tie_during_reserve", 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			_, bHits := addPoolDeployment(t, e, "b", chatAPI, 20, poolReply(chatAPI))
			a, aHits := addPoolDeployment(t, e, "a", chatAPI, 10, poolReply(chatAPI))

			// 在 QuotaReserve 阶段修改 a 的优先级并递增 revision，验证排序不会混用新优先级与旧候选版本。
			e.g.Bus.On(hooks.QuotaReserve, "test/promote-a", 0, func(context.Context, any) (any, error) {
				a.Priority = tc.newPriority
				_, err := e.g.saveChannel(a, false)
				return nil, err
			})

			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"hi"}],"provider":{"allow_fallbacks":false}}`))
			req.Header.Set("Authorization", "Bearer kb")
			rec := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(rec, req)
			e.g.Bus.Wait()

			if rec.Code != http.StatusOK || rec.Header().Get("X-Tollarch-Provider") != "provider-b" || bHits.Load() != 1 || aHits.Load() != 0 {
				t.Fatalf("expected original snapshot leader b with 200 and zero hits on stale a: status=%d provider=%q hits_b=%d hits_a=%d body=%s",
					rec.Code, rec.Header().Get("X-Tollarch-Provider"), bHits.Load(), aHits.Load(), rec.Body.String())
			}
		})
	}
}

func TestManagedStalePrimaryDoesNotMaskActiveCooldown(t *testing.T) {
	t.Parallel()
	e := setup(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })

	a, aHits := addPoolDeployment(t, e, "a", chatAPI, 20, poolReply(chatAPI))
	_, bHits := addPoolDeployment(t, e, "b", chatAPI, 10, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "11")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"message":"limited"}}`)
	})

	// 先让低优先级部署 b 进入限流暂避窗口。
	seed := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"hi"}]}`))
	seed.Header.Set("Authorization", "Bearer kb")
	seed.Header.Set("X-Tollarch-Channel", memberPin(t, e, "kb", "pool", "b"))
	seedRec := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(seedRec, seed)
	e.g.Bus.Wait()
	if seedRec.Code != http.StatusTooManyRequests || bHits.Load() != 1 || aHits.Load() != 0 {
		t.Fatalf("seed cooldown on b failed: status=%d hits=%d/%d", seedRec.Code, aHits.Load(), bHits.Load())
	}

	now = now.Add(3 * time.Second)
	// 在 QuotaReserve 期间更新 a 的 revision，使 pre-reserve 候选 a 失效而 b 仍有效但处于冷却中。
	e.g.Bus.On(hooks.QuotaReserve, "test/stale-a-revision", 0, func(context.Context, any) (any, error) {
		a.Name = "a-updated"
		_, err := e.g.saveChannel(a, false)
		return nil, err
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"hi"}],"provider":{"allow_fallbacks":false}}`))
	req.Header.Set("Authorization", "Bearer kb")
	rec := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(rec, req)
	e.g.Bus.Wait()

	id := rec.Header().Get("X-Tollarch-Request-Id")
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "8" || id == "" ||
		!strings.Contains(rec.Body.String(), "rate_limited") || aHits.Load() != 0 || bHits.Load() != 1 {
		t.Fatalf("stale primary masked active cooldown: status=%d retry=%q id=%q hits=%d/%d body=%s",
			rec.Code, rec.Header().Get("Retry-After"), id, aHits.Load(), bHits.Load(), rec.Body.String())
	}
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 1)
	if len(rows) != 1 || rows[0].RequestID != id || len(rows[0].Attempts) != 0 ||
		len(rows[0].Skipped) != 1 || rows[0].Skipped[0].DeploymentID != "b" || rows[0].Skipped[0].Reason != "rate_limited" {
		t.Fatalf("missing active cooldown trace for b: %+v", rows)
	}
}

func TestManagedFailoverRechecksGrantAndStandbyRevision(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"revoke grant", "disable backup", "provider-filtered same-tier revocation", "change backup supplier"} {
		t.Run(scenario, func(t *testing.T) {
			e := setup(t)
			const capability = "model:managed/pool"
			priority := int32(1)
			if scenario == "provider-filtered same-tier revocation" {
				priority = 20
			}
			b, backupHits := addPoolDeployment(t, e, "b", chatAPI, priority, poolReply(chatAPI))
			code, pending, _ := e.do("POST", "/portal/api/requests", "kc", map[string]any{"capability": capability, "reason": "pilot"})
			if code != 201 {
				t.Fatalf("create access request: %d", code)
			}
			if code, _, _ := e.do("POST", "/admin/api/requests/"+pending["id"].(string), "ka", map[string]bool{"approve": true}); code != 200 {
				t.Fatalf("grant: %d", code)
			}
			_, primaryHits := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, _ *http.Request) {
				// Apply the concurrent admin change after dispatch to the primary,
				// before it returns a response that would permit handoff.
				switch scenario {
				case "change backup supplier":
					// The supplier ID lives on the account, so the deployment
					// revision stays the same; only the supplier comparison
					// stops the stale standby.
					for _, conn := range e.g.listConnections() {
						if conn.ID == "b" {
							conn.ProviderID = strPtrOrNil("moved-relay")
							if _, err := e.g.saveConnection(conn, false); err != nil {
								t.Error(err)
							}
						}
					}
					for _, ch := range e.g.channels.snapshot() {
						if ch.ID == "b" && (ch.Revision != b.Revision || ch.providerID != "moved-relay" || !ch.routable()) {
							t.Errorf("fixture must change only the supplier: %+v", ch)
						}
					}
				case "revoke grant", "provider-filtered same-tier revocation":
					if ok, err := revokeGrant(e, "carol", capability); err != nil || !ok {
						t.Errorf("revoke: %v %v", ok, err)
					}
				default:
					b.Enabled = false
					if _, err := e.g.saveChannel(b, false); err != nil {
						t.Error(err)
					}
				}
				w.WriteHeader(429)
			})
			body := hi("pool")
			if scenario == "provider-filtered same-tier revocation" {
				setPoolProviders(t, e, map[string]string{"a": "shared-relay", "b": "shared-relay"})
				body["provider"] = map[string]any{"only": []string{"shared-relay"}}
			}
			code, _, _ = e.do("POST", "/v1/chat/completions", "kc", body)
			rows := mustLedgerRecent(t, e.g.Ledger, "carol", 10)
			if code != 429 || primaryHits.Load() != 1 || backupHits.Load() != 0 || len(rows) != 1 || len(rows[0].Attempts) != 1 || rows[0].Status != "error" {
				t.Fatalf("status %d, calls %d/%d, rows %+v", code, primaryHits.Load(), backupHits.Load(), rows)
			}
		})
	}
}

func TestManagedFailoverDoesNotReplayBoundRequests(t *testing.T) {
	t.Parallel()
	e := setup(t)
	_, a := addPoolDeployment(t, e, "a", messagesAPI, 20, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) })
	_, b := addPoolDeployment(t, e, "b", messagesAPI, 1, poolReply(messagesAPI))
	body := hi("pool")
	body["max_tokens"] = 32
	body["tools"] = []any{map[string]any{"type": "web_search_20250305", "name": "web_search"}}
	if code, _, _ := e.do("POST", "/v1/messages", "kb", body); code != 429 || a.Load() != 1 || b.Load() != 0 {
		t.Fatalf("hosted tool retried: status %d, calls %d/%d", code, a.Load(), b.Load())
	}
	_, r := addPoolDeployment(t, e, "c", responsesAPI, 20, poolReply(responsesAPI))
	_, s := addPoolDeployment(t, e, "d", responsesAPI, 1, poolReply(responsesAPI))
	if code, _, _ := e.do("POST", "/v1/responses", "kb", map[string]any{"model": "pool", "input": "continue", "previous_response_id": "resp-bound"}); code != 400 || r.Load() != 0 || s.Load() != 0 {
		t.Fatalf("provider-bound response reference went upstream: status %d, calls %d/%d", code, r.Load(), s.Load())
	}
}

func TestManagedFailoverDoesNotReplayImplicitHostedTools(t *testing.T) {
	t.Parallel()
	for _, api := range []modelAPI{chatAPI, messagesAPI} {
		t.Run(string(api), func(t *testing.T) {
			e := setup(t)
			_, a := addPoolDeployment(t, e, "a", api, 20, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) })
			_, b := addPoolDeployment(t, e, "b", api, 1, poolReply(api))
			body := hi("pool")
			if api == chatAPI {
				body["web_search_options"] = map[string]any{}
			} else {
				body["max_tokens"] = 32
				body["mcp_servers"] = []any{map[string]any{"type": "url", "url": "https://tools.example.invalid", "name": "lookup"}}
			}
			if code, _, _ := e.do("POST", protocolPath(string(api)), "kb", body); code != 429 || a.Load() != 1 || b.Load() != 0 {
				t.Fatalf("implicit upstream tools replayed: status %d, calls %d/%d", code, a.Load(), b.Load())
			}
		})
	}
}

func TestManagedFailoverRoutesBoundAndPortableMessagesHistory(t *testing.T) {
	t.Parallel()
	e := setup(t)
	_, a := addPoolDeployment(t, e, "a", messagesAPI, 20, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) })
	_, b := addPoolDeployment(t, e, "b", messagesAPI, 1, poolReply(messagesAPI))
	thinking := map[string]any{"type": "thinking", "thinking": "working", "signature": "fixture"}
	tool := map[string]any{"type": "tool_use", "id": "tool-1", "name": "read", "input": map[string]any{}}
	assistant := map[string]any{"role": "assistant", "content": []any{thinking, tool}}
	body := map[string]any{"model": "pool", "max_tokens": 32, "messages": []any{assistant, map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tool-1", "content": "OK"}}}}}
	if code, _, _ := e.do("POST", "/v1/messages", "kb", body); code != 400 || a.Load() != 0 || b.Load() != 0 {
		t.Fatalf("unbound signed history: status %d, calls %d/%d", code, a.Load(), b.Load())
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	pinned := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(raw)))
	pinned.Header.Set("Authorization", "Bearer kb")
	pinned.Header.Set("X-Tollarch-Channel", memberPin(t, e, "kb", "pool", "b"))
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, pinned)
	if w.Code != 200 || a.Load() != 0 || b.Load() != 1 {
		t.Fatalf("history pinned to b: status %d, calls %d/%d", w.Code, a.Load(), b.Load())
	}
	assistant["content"] = []any{tool}
	if code, _, _ := e.do("POST", "/v1/messages", "kb", body); code != 200 || a.Load() != 1 || b.Load() != 2 {
		t.Fatalf("client-side tool result failed to hand off: status %d, calls %d/%d", code, a.Load(), b.Load())
	}
}

func TestManagedFailoverPreservesUnconfirmedAcceptance(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"disconnect after request", "gateway timeout"} {
		t.Run(scenario, func(t *testing.T) {
			e := setup(t)
			_, primary := addPoolDeployment(t, e, "primary", responsesAPI, 10, func(w http.ResponseWriter, r *http.Request) {
				if _, err := io.ReadAll(r.Body); err != nil {
					t.Error(err)
				}
				if scenario == "gateway timeout" {
					w.WriteHeader(http.StatusGatewayTimeout)
					return
				}
				// A normal inference reached its provider, but no receipt was delivered.
				panic(http.ErrAbortHandler)
			})
			_, backup := addPoolDeployment(t, e, "backup", responsesAPI, 1, poolReply(responsesAPI))
			code, _, raw := e.do("POST", "/v1/responses", "kb", map[string]any{"model": "pool", "input": "hello"})
			rows := mustLedgerRecent(t, e.g.Ledger, "bob", 2)
			if code < 500 || !strings.Contains(raw, "outcome is unknown") || primary.Load() != 1 || backup.Load() != 0 ||
				len(rows) != 1 || rows[0].Status != "unknown" || len(rows[0].Attempts) != 1 || rows[0].Attempts[0].Status != "unknown" {
				t.Fatalf("response %d %s calls %d/%d rows %+v", code, raw, primary.Load(), backup.Load(), rows)
			}
		})
	}
}

func TestManagedFailoverBeforeConnecting(t *testing.T) {
	t.Parallel()
	e := setup(t)
	unavailable := httptest.NewServer(http.NotFoundHandler())
	unavailable.Close()
	c := Channel{ID: "unavailable", Name: "Unavailable", PublicModel: "pool", UpstreamModel: "primary", Priority: 10, Protocol: string(chatAPI), BaseURL: unavailable.URL, Enabled: true}
	if _, err := e.g.saveChannel(c, true); err != nil {
		t.Fatal(err)
	}
	_, backup := addPoolDeployment(t, e, "backup", chatAPI, 1, poolReply(chatAPI))
	if code, _, r := e.do("POST", "/v1/chat/completions", "kb", hi("pool")); code != 200 || backup.Load() != 1 {
		t.Fatalf("status %d %s, standby calls %d", code, r, backup.Load())
	}
}

func TestManagedFirstDispatchRechecksChannel(t *testing.T) {
	t.Parallel()
	e := setup(t)
	ch, hits := addPoolDeployment(t, e, "primary", chatAPI, 10, poolReply(chatAPI))
	e.g.Bus.On(hooks.QuotaReserve, "test/disable", 0, func(context.Context, any) (any, error) {
		ch.Enabled = false
		_, err := e.g.saveChannel(ch, false)
		return nil, err
	})
	code, _, _ := e.do("POST", "/v1/chat/completions", "kb", hi("pool"))
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 2)
	if code != 503 || hits.Load() != 0 || len(rows) != 1 || len(rows[0].Attempts) != 0 || len(rows[0].Skipped) != 1 {
		t.Fatalf("status %d hits %d rows %+v", code, hits.Load(), rows)
	}
}

func TestManagedDeniedModelIsTraceable(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		err    error
		status int
	}{{access.ErrBudget, 402}, {access.ErrQuota, 429}} {
		t.Run(scenario.err.Error(), func(t *testing.T) {
			e := setup(t)
			_, hits := addPoolDeployment(t, e, "primary", chatAPI, 1, poolReply(chatAPI))
			e.g.Bus.On(hooks.QuotaReserve, "test/exhausted", 0, func(context.Context, any) (any, error) { return nil, scenario.err })
			req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"hello"}]}`))
			req.Header.Set("Authorization", "Bearer kb")
			rec := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(rec, req)
			e.g.Bus.Wait()
			id := rec.Header().Get("X-Tollarch-Request-Id")
			rows := mustLedgerRecent(t, e.g.Ledger, "bob", 1)
			if rec.Code != scenario.status || hits.Load() != 0 || id == "" || len(rows) != 1 || rows[0].RequestID != id ||
				rows[0].Status != "denied" || rows[0].RequestedModel != "pool" || len(rows[0].Attempts) != 0 {
				t.Fatalf("status %d id %s calls %d rows %+v", rec.Code, id, hits.Load(), rows)
			}
		})
	}
}

func TestManagedCatalogRefreshKeepsQualifiedRoutes(t *testing.T) {
	t.Parallel()
	e := setup(t)
	ch, _ := addPoolDeployment(t, e, "primary", chatAPI, 10, poolReply(chatAPI))
	dynamic := &manifest.Manifest{ID: "model-dynamic", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "dynamic", Source: "models.dev"}, Upstream: manifest.Upstream{Protocol: "mock"}}
	e.g.SetPlugins(append(e.g.Plugins(), dynamic))
	e.g.Catalog.SetModels("dynamic", catalog.Model{ID: "pool"}, catalog.Model{ID: "remote-name"})
	if err := e.g.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	p, err := e.g.Access.Authenticate("kb")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.g.candidates(p, "pool", ProviderPrefs{}, ""); !errors.Is(err, errBadRequest) {
		t.Fatalf("ambiguous route: %v", err)
	}
	for _, id := range []string{"managed/pool", "dynamic/pool"} {
		cs, err := e.g.candidates(p, id, ProviderPrefs{}, "")
		if err != nil || len(cs) != 1 || cs[0].id != id {
			t.Fatalf("%s: %v %+v", id, err, cs)
		}
	}
	ch.PublicModel = "remote-name"
	ch.Revision++
	if status, _, _ := e.do("PUT", "/admin/api/channels/primary", "ka", ch); status != http.StatusConflict {
		t.Fatalf("stale update after catalog refresh: got %d", status)
	}
	ch.Revision--
	if status, _, _ := e.do("PUT", "/admin/api/channels/primary", "ka", ch); status != http.StatusBadRequest {
		t.Fatalf("rename to existing catalog model: got %d", status)
	}
}

func TestManagedStructuredReasoningRequiresPin(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"reasoning_content", "reasoning_details", "thinking_blocks"} {
		message := map[string]any{"role": "assistant", field: []any{map[string]any{"type": "thinking", "signature": "fixture"}}}
		q := modelRequest{api: chatAPI, body: map[string]any{"messages": []any{message}}}
		if !q.boundHistory() || q.replayable() {
			t.Fatalf("%s was treated as portable", field)
		}
	}
}

// 子测试修改进程级全局 streamIdleTimeoutNanos，须保持串行避免中断其他并行流式测试。
func TestSSENoReplayAfterFirstTokenAcrossProtocols(t *testing.T) {
	for _, scenario := range []string{"disconnect_after_first_token", "idle_timeout_after_first_token"} {
		for _, api := range []modelAPI{chatAPI, messagesAPI, responsesAPI} {
			t.Run(scenario+"/"+string(api), func(t *testing.T) {
				if scenario == "idle_timeout_after_first_token" {
					prevIdle := model.SetStreamIdleTimeout(60 * time.Millisecond)
					t.Cleanup(func() { model.SetStreamIdleTimeout(prevIdle) })
				}
				e := setup(t)

				unblock := make(chan struct{})
				_, primaryHits := addPoolDeployment(t, e, "a", api, 20, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(http.StatusOK)
					fl, _ := w.(http.Flusher)
					switch api {
					case chatAPI:
						_, _ = io.WriteString(w, `data: {"id":"c1","choices":[{"index":0,"delta":{"content":"first_tok"}}]}`+"\n\n")
					case messagesAPI:
						_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n")
						_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
						_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"first_tok\"}}\n\n")
					case responsesAPI:
						_, _ = io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"r1\",\"status\":\"in_progress\",\"usage\":{\"input_tokens\":5}}}\n\n")
						_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":1,\"delta\":\"first_tok\"}\n\n")
					}
					if fl != nil {
						fl.Flush()
					}
					if scenario == "idle_timeout_after_first_token" {
						select {
						case <-unblock:
						case <-r.Context().Done():
						}
					}
				})
				t.Cleanup(func() { close(unblock) })
				_, standbyHits := addPoolDeployment(t, e, "b", api, 1, poolReply(api))
				e.g.Cfg.Profile = "selfhost"

				path := protocolPath(string(api))
				body := `{"model":"pool","max_tokens":32,"stream":true,"messages":[{"role":"user","content":"stream"}]}`
				if api == responsesAPI {
					path = "/v1/responses"
					body = `{"model":"pool","stream":true,"input":"stream"}`
				}
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer kb")
				w := httptest.NewRecorder()
				e.requestHandler().ServeHTTP(w, req)
				e.g.Bus.Wait()

				raw := w.Body.String()
				reqID := w.Header().Get("X-Tollarch-Request-Id")
				if w.Code != http.StatusOK || !strings.Contains(raw, "first_tok") || !strings.Contains(raw, `"error"`) {
					t.Fatalf("expected committed stream with first token + error frame, got status=%d body=%s", w.Code, raw)
				}
				if primaryHits.Load() != 1 || standbyHits.Load() != 0 {
					t.Fatalf("INV-13/INV-02 violation: replayed stream to standby! primary=%d standby=%d", primaryHits.Load(), standbyHits.Load())
				}
				rows := mustLedgerRecent(t, e.g.Ledger, "bob", 5)
				if len(rows) != 1 || rows[0].RequestID != reqID || rows[0].Status != "error" || len(rows[0].Attempts) != 1 || rows[0].Attempts[0].DeploymentID != "a" {
					t.Fatalf("unexpected ledger row after interrupted SSE: %+v", rows)
				}
				if api == chatAPI && scenario == "idle_timeout_after_first_token" {
					t.Logf("request_id=%s", reqID)
				}
			})
		}
	}
}

// After an attempt in a higher tier, the grant is rechecked before the next
// tier is ordered, so a revoked request does not consume that tier's turn.
func TestManagedRevocationBetweenTiersKeepsWRRTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	const capability = "model:managed/pool"
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })
	var revoke atomic.Bool
	addNamedPoolDeployment(t, e, "top-deployment", "Top Account", chatAPI, 20, func(w http.ResponseWriter, _ *http.Request) {
		if revoke.CompareAndSwap(true, false) {
			if ok, err := revokeGrant(e, "carol", capability); err != nil || !ok {
				t.Errorf("revoke: %v %v", ok, err)
			}
		}
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	_, lowA := addNamedPoolDeployment(t, e, "low-a-deployment", "Low A Account", chatAPI, 1, poolReply(chatAPI))
	_, lowB := addNamedPoolDeployment(t, e, "low-b-deployment", "Low B Account", chatAPI, 1, poolReply(chatAPI))
	setPoolProviders(t, e, map[string]string{"top-deployment": "top-relay", "low-a-deployment": "low-a-relay", "low-b-deployment": "low-b-relay"})
	code, pending, _ := e.do("POST", "/portal/api/requests", "kc", map[string]any{"capability": capability, "reason": "tiers"})
	if code != http.StatusCreated {
		t.Fatalf("create access request: %d", code)
	}
	if code, _, _ := e.do("POST", "/admin/api/requests/"+pending["id"].(string), "ka", map[string]bool{"approve": true}); code != http.StatusOK {
		t.Fatalf("grant: %d", code)
	}
	call := func(key string) *httptest.ResponseRecorder {
		now = now.Add(time.Hour) // let the top tier leave its cooldown
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"hi"}]}`))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		e.g.Bus.Wait()
		return w
	}
	first := call("kb").Header().Get("X-Tollarch-Provider")
	second := call("kb").Header().Get("X-Tollarch-Provider")
	if first == second || lowA.Load() != 1 || lowB.Load() != 1 {
		t.Fatalf("seed turns: %q %q hits=%d/%d", first, second, lowA.Load(), lowB.Load())
	}
	revoke.Store(true)
	if w := call("kc"); w.Code != http.StatusTooManyRequests || lowA.Load()+lowB.Load() != 2 {
		t.Fatalf("revoked request: status=%d hits=%d/%d", w.Code, lowA.Load(), lowB.Load())
	}
	if got := call("kb").Header().Get("X-Tollarch-Provider"); got != first {
		t.Fatalf("revoked request consumed the lower tier's turn: got %q, want %q", got, first)
	}
}
