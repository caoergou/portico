package gateway

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/quota/hold"
)

const crashAcceptanceDSN = "TOLLARCH_ACCEPTANCE_CHILD_DSN"

func acceptanceProcess(t *testing.T, dsn string) (string, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPostgresReplicaCrashAcceptance$", "-test.timeout=30s")
	cmd.Env = append(os.Environ(), crashAcceptanceDSN+"="+dsn, "TMPDIR="+t.TempDir())
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		_ = cmd.Process.Kill()
		err := cmd.Wait()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Errorf("replica did not exit with SIGKILL: %v", err)
		}
	}
	t.Cleanup(stop)
	reader := bufio.NewReader(out)
	line, err := reader.ReadString('\n')
	base, ok := strings.CutPrefix(strings.TrimSpace(line), "replica ready ")
	if err != nil || !ok {
		t.Fatalf("replica did not start: %q (%v)", line, err)
	}
	return base, stop
}

func TestPostgresReplicaCrashAcceptance(t *testing.T) {
	if dsn := os.Getenv(crashAcceptanceDSN); dsn != "" {
		replica := postgresFixture(t, dsn)
		fmt.Println("replica ready " + replica.srv.URL)
		<-t.Context().Done()
		return
	}
	dsn := postgresTestDSN(t)
	sibling := postgresFixture(t, dsn)
	var streamHits atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scanner := bufio.NewScanner(r.Body)
		stream := scanner.Scan() && strings.Contains(scanner.Text(), "\"stream\":true")
		if !stream {
			poolReply(chatAPI)(w, r)
			return
		}
		streamHits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"part\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(provider.Close)
	postgresChannel(t, sibling, provider.URL)
	limitsRequest(t, sibling, "PUT", limitsGroup+"eng", "alice", "", "{\"revision\":0,\"limits\":[{\"period\":\"monthly\",\"currency\":\"USD\",\"amount\":1000000}]}", 200)
	base, kill := acceptanceProcess(t, dsn)
	client := &http.Client{Timeout: 10 * time.Second}
	body := strings.Replace(pgChat, "\"model\"", "\"stream\":true,\"model\"", 1)
	req, err := http.NewRequestWithContext(t.Context(), "POST", base+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer kb")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	first, err := bufio.NewReader(resp.Body).ReadString('\n')
	id := resp.Header.Get("X-Tollarch-Request-Id")
	if resp.StatusCode != 200 || err != nil || !strings.Contains(first, "partial") || id == "" {
		t.Fatalf("missing active SSE turn, HTTP %d, err=%v", resp.StatusCode, err)
	}
	kill()
	_, stopReplacement := acceptanceProcess(t, dsn)
	ctx := t.Context()
	db := sibling.g.Access.SQLiteStore().DB()
	readRow := func() access.LedgerEvent {
		t.Helper()
		rows, err := sibling.g.Access.QueryUsageHistory(ctx, access.UsageFilter{RequestID: id})
		if err != nil || len(rows) != 1 {
			t.Fatalf("interrupted ledger rows=%d err=%v", len(rows), err)
		}
		return rows[0]
	}
	pending := readRow()
	var expiry string
	var amount int64
	if err := db.QueryRow("SELECT expires_at, amount FROM quota_reservations WHERE request_id=?", id).Scan(&expiry, &amount); err != nil {
		t.Fatal(err)
	}
	until, err := time.Parse(time.RFC3339Nano, expiry)
	retained := until.Sub(pending.CreatedAt)
	if pending.Status != "pending" || pending.Microdollars != nil || !pending.CostPending || err != nil || retained < 24*time.Hour-time.Second || retained > 24*time.Hour+time.Second {
		t.Fatalf("immediate restart: status=%s unknown cost=%t hold=%s err=%v", pending.Status, pending.Microdollars == nil, retained, err)
	}
	limitsRequest(t, sibling, "PUT", limitsGroup+"eng", "alice", "", fmt.Sprintf("{\"revision\":1,\"limits\":[{\"period\":\"monthly\",\"currency\":\"USD\",\"amount\":%d}]}", amount+100), 200)
	readActionable(t, limitsResponse(sibling, "POST", "/v1/chat/completions", "", "kb", pgChat), 402, "budget_exhausted")
	t.Logf("immediate restart: rows=1 status=pending charge=NULL reservation=%s sibling HTTP 402", retained)
	stopReplacement()

	// Advance both timestamps for this request so the real startup and quota
	// paths cross the 24-hour boundary without waiting a day.
	created := hold.Timestamp(time.Now().Add(-25 * time.Hour))
	expired := hold.Timestamp(time.Now().Add(-time.Hour))
	if _, err := db.Exec("UPDATE ledger_events SET created_at=? WHERE request_id=?", created, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE quota_reservations SET expires_at=? WHERE request_id=?", expired, id); err != nil {
		t.Fatal(err)
	}
	_, stopRecovered := acceptanceProcess(t, dsn)
	defer stopRecovered()
	row := readRow()
	if row.ID != pending.ID || row.Status != "unknown" || !row.CostPending || row.Microdollars != nil || row.ErrorCode != "settlement_interrupted" || streamHits.Load() != 1 {
		t.Fatalf("late restart: same row=%t status=%s cost pending=%t charge missing=%t code=%s upstream streams=%d", row.ID == pending.ID, row.Status, row.CostPending, row.Microdollars == nil, row.ErrorCode, streamHits.Load())
	}
	limitsRequest(t, sibling, "POST", "/v1/chat/completions", "", "kb", pgChat, 200)
	t.Logf("after simulated 24h expiry and restart: same row, status=unknown charge=NULL sibling HTTP 200 upstream streams=%d", streamHits.Load())
}
