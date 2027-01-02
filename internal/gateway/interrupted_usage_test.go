package gateway

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
)

func TestInterruptedUsageAcrossProtocols(t *testing.T) {
	for _, tc := range []struct {
		api               modelAPI
		path, body, frame string
	}{
		{chatAPI, "/v1/chat/completions", `{"model":"pool","stream":true,"messages":[{"role":"user","content":"ping"}],"max_tokens":64}`, `{"choices":[{"index":0,"delta":{"content":"test"}}]}`},
		{messagesAPI, "/v1/messages", `{"model":"pool","stream":true,"messages":[{"role":"user","content":"ping"}],"max_tokens":64}`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"test"}}`},
		{responsesAPI, "/v1/responses", `{"model":"pool","stream":true,"input":"ping","max_output_tokens":64}`, `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"test"}`},
		{geminiAPI, "/v1beta/models/pool:streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"ping"}]}],"generationConfig":{"maxOutputTokens":64}}`, `{"candidates":[{"content":{"role":"model","parts":[{"text":"test"}]}}]}`},
	} {
		for _, chunks := range []int{0, 3} {
			t.Run(fmt.Sprintf("%s/%d", tc.api, chunks), func(t *testing.T) {
				wantStatus := http.StatusOK
				if tc.api == geminiAPI && chunks == 0 {
					wantStatus = http.StatusBadGateway
				}
				row := interruptedRequest(t, tc.api, tc.path, tc.body, true, wantStatus, func(w http.ResponseWriter) {
					fmt.Fprint(w, ": keep-alive\n\n")
					for range chunks {
						fmt.Fprintf(w, "data: %s\n\n", tc.frame)
					}
				})
				amount, cur, ok := row.SettledAmount()
				in, out, _, _ := meter.TokenCounts(row.Dims)
				if chunks == 0 {
					if ok || row.CostEstimated || !row.CostPending {
						t.Fatalf("empty stream: %+v", row)
					}
				} else if !ok || !row.CostEstimated || row.CostPending || in == nil || *in <= 0 || out == nil || *out != 3 || amount != *in+3 || cur != "USD" {
					t.Fatalf("three chunks: %+v", row)
				}
			})
		}
	}
}

func interruptedRequest(t *testing.T, api modelAPI, path, body string, priced bool, wantStatus int, send func(http.ResponseWriter)) meter.Row {
	t.Helper()
	e := setup(t)
	ch, hits := addPoolDeployment(t, e, "a", api, 20, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		send(w)
	})
	if priced {
		ch.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(1000000)), OutputMicrodollarsPer1M: new(int64(1000000))}
		if code, _, raw := e.do("PUT", "/admin/api/channels/a", "ka", ch); code != 200 {
			t.Fatal(code, raw)
		}
	}
	_, backup := addPoolDeployment(t, e, "b", api, 0, poolReply(api))
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer kb")
	req.Header.Set("anthropic-version", "2023-06-01")
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, req)
	e.g.Bus.Wait()
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 10)
	if w.Code != wantStatus || hits.Load() != 1 || backup.Load() != 0 || len(rows) != 1 || len(rows[0].Attempts) != 1 || rows[0].RequestID != w.Header().Get("X-Tollarch-Request-Id") {
		t.Fatalf("status=%d hits=%d backup=%d rows=%d body=%s", w.Code, hits.Load(), backup.Load(), len(rows), w.Body.String())
	}
	return rows[0]
}

func TestInterruptedUsageReceipts(t *testing.T) {
	const chat = `{"model":"pool","stream":true,"messages":[{"role":"user","content":"ping"}],"max_tokens":64}`
	for _, tc := range []struct {
		name, body, receipt              string
		priced, done, estimated, settled bool
		amount                           int64
	}{
		{"invalid receipt", chat, `{"prompt_tokens":-1}`, true, false, false, false, 0},
		{"contradictory total", chat, `{"prompt_tokens":17,"total_tokens":0}`, true, false, false, false, 0},
		{"consistent total", chat, `{"total_tokens":18,"prompt_tokens":17}`, true, false, true, true, 18},
		{"hidden output", chat, `{"prompt_tokens":17,"completion_tokens_details":{"reasoning_tokens":9}}`, true, false, false, false, 0},
		{"unknown units", chat, `{"compute":87}`, true, false, false, false, 0},
		{"reported input", chat, `{"prompt_tokens":17}`, true, false, true, true, 18},
		{"reported zero", chat, `{"prompt_tokens":0}`, true, false, true, true, 1},
		{"reported both", chat, `{"prompt_tokens":17,"completion_tokens":9}`, true, false, false, true, 26},
		{"missing price", chat, "", false, false, false, false, 0},
		{"ordinary completion", chat, `{"prompt_tokens":17,"completion_tokens":9}`, true, true, false, true, 26},
		{"unknown input", `{"model":"pool","stream":true,"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.com/image.png"}}]}],"max_tokens":64}`, "", true, false, false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := interruptedRequest(t, chatAPI, "/v1/chat/completions", tc.body, tc.priced, 200, func(w http.ResponseWriter) {
				fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"test\"}}]}\n\n")
				if tc.receipt != "" {
					fmt.Fprintf(w, "data: {\"choices\":[],\"usage\":%s}\n\n", tc.receipt)
				}
				if tc.done {
					fmt.Fprint(w, "data: [DONE]\n\n")
				}
			})
			amount, _, ok := row.SettledAmount()
			if ok != tc.settled || row.CostEstimated != tc.estimated || tc.amount != amount || tc.done != (row.Status == "ok") {
				t.Fatalf("receipt: %+v", row)
			}
		})
	}
}

type streamCancelWriter struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (w streamCancelWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(p)
	if strings.Count(w.Body.String(), `"content":"test"`) >= 3 {
		w.cancel()
	}
	return n, err
}

func TestInterruptedUsageClientCancellation(t *testing.T) {
	e := setup(t)
	ch, hits := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for range 3 {
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"test\"}}]}\n\n")
		}
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
			t.Error("upstream was not canceled")
		}
	})
	ch.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(1000000)), OutputMicrodollarsPer1M: new(int64(1000000))}
	if code, _, raw := e.do("PUT", "/admin/api/channels/a", "ka", ch); code != 200 {
		t.Fatal(code, raw)
	}
	_, backup := addPoolDeployment(t, e, "b", chatAPI, 0, poolReply(chatAPI))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, "POST", "/v1/chat/completions", strings.NewReader(`{"model":"pool","stream":true,"messages":[{"role":"user","content":"ping"}],"max_tokens":64}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer kb")
	w := streamCancelWriter{httptest.NewRecorder(), cancel}
	e.requestHandler().ServeHTTP(w, req)
	e.g.Bus.Wait()
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 10)
	if ctx.Err() == nil || hits.Load() != 1 || backup.Load() != 0 || len(rows) != 1 || len(rows[0].Attempts) != 1 || rows[0].RequestID != w.Header().Get("X-Tollarch-Request-Id") || !rows[0].CostEstimated {
		t.Fatalf("cancel=%v calls=%d backup=%d rows=%+v", ctx.Err(), hits.Load(), backup.Load(), rows)
	}
	if amount, cur, ok := rows[0].SettledAmount(); !ok || amount != 4 || cur != "USD" || rows[0].Status == "ok" {
		t.Fatalf("canceled stream: %+v", rows[0])
	}
}

func TestInterruptedUsageGeminiBreakdown(t *testing.T) {
	const body = `{"contents":[{"role":"user","parts":[{"text":"ping"}]}],"generationConfig":{"maxOutputTokens":64}}`
	for _, receipt := range []string{`{"thoughtsTokenCount":0}`, `{"thoughtsTokenCount":2}`, `{"toolUsePromptTokenCount":3}`} {
		row := interruptedRequest(t, geminiAPI, "/v1beta/models/pool:streamGenerateContent?alt=sse", body, true, 200, func(w http.ResponseWriter) {
			for range 3 {
				fmt.Fprint(w, "data: "+`{"candidates":[{"content":{"role":"model","parts":[{"text":"test"}]}}]}`+"\n\n")
			}
			fmt.Fprintf(w, "data: {\"usageMetadata\":%s}\n\n", receipt)
		})
		if _, _, ok := row.SettledAmount(); ok || row.CostEstimated || !row.CostPending {
			t.Fatalf("settled an incomplete Gemini breakdown: %+v", row)
		}
	}
}
