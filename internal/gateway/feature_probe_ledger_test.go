package gateway

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestProbeCannotPublishEvidenceIfTraceWriteFails(t *testing.T) {
	e := setup(t)
	traceStore, err := access.OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = traceStore.Close() })
	ledger, err := meter.NewWithStore(traceStore)
	if err != nil {
		t.Fatal(err)
	}
	e.g.Ledger = ledger
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The read was healthy before dispatch. Fail the append for this receipt.
		if err := traceStore.Close(); err != nil {
			t.Error(err)
		}
		fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"5"}}],"usage":{"completion_tokens_details":{"reasoning_tokens":1}}}`)
	}))
	defer upstream.Close()
	c := testChannel(upstream.URL)
	c.CredentialEnv = ""
	if _, err = e.g.saveChannel(c, true); err != nil {
		t.Fatal(err)
	}
	const endpoint = "/admin/api/channels/east/feature-probes"
	code, _, _ := e.do("POST", endpoint, "ka", map[string]any{"revision": 1, "protocol": "openai-chat", "feature": "reasoning"})
	if code != http.StatusServiceUnavailable || ledger.WriteError() == nil {
		t.Fatalf("missing ledger failed with status %d and write error %v", code, ledger.WriteError())
	}
	_, body, _ := e.do("GET", endpoint, "ka", nil)
	if len(body["results"].([]any)) != 0 {
		t.Fatal("published evidence with a missing trace")
	}
}

func TestFeatureProbeParentStopsAfterUpstreamAccepted(t *testing.T) {
	for _, detail := range []string{"cancelled", "timed_out"} {
		t.Run(detail, func(t *testing.T) {
			e := setup(t)
			parent := featureProbeContext(t, e.g)
			var ctx context.Context
			var cancel context.CancelFunc
			if detail == "timed_out" {
				ctx, cancel = context.WithTimeout(parent, time.Second)
			} else {
				ctx, cancel = context.WithCancel(parent)
			}
			defer cancel()
			accepted := make(chan struct{})
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				close(accepted)
				if detail == "cancelled" {
					cancel()
				}
				<-r.Context().Done()
			}))
			defer upstream.Close()
			c := savedProbeChannel(t, e.g, testChannel(upstream.URL))
			status, why, ids := e.g.runFeatureProbe(ctx, c, "openai-chat", "reasoning")
			select {
			case <-accepted:
			default:
				t.Fatal("request did not reach its upstream")
			}
			if status != "failed" || why != detail || len(ids) != 1 {
				t.Fatalf("probe %s %s, request IDs %v", status, why, ids)
			}
			matched := false
			mustLedgerEach(t, e.g.Ledger, func(r meter.Row) {
				if r.RequestID != ids[0] {
					return
				}
				matched = r.Status == "unknown" && r.CostPending && len(r.Attempts) == 1 && r.Attempts[0].Status == "unknown"
			})
			if !matched {
				t.Fatal("an interrupted, accepted request must retain unknown cost and upstream outcome")
			}
		})
	}
}
