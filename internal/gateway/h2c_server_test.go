package gateway

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func startH2CGatewayServer(t *testing.T, g *Gateway, configure func(*http.Server)) (string, *http.Server) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := g.NewHTTPServer(ln.Addr().String())
	if configure != nil {
		configure(srv)
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ln)
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		_ = srv.Close()
		if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("server exited unexpectedly: %v", err)
		}
	})
	return "http://" + ln.Addr().String(), srv
}

func newH2CClient(t *testing.T) (*http.Client, *atomic.Int32) {
	t.Helper()
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	var dialCount atomic.Int32
	var dialer net.Dialer
	// Go's http.Transport does not coalesce cold unencrypted HTTP/2 dials and
	// registers a dialed connection in its idle pool only after handing it to
	// the request that started the dial. Cap connections per host so concurrent
	// requests wait for that one connection instead of opening extra TCP dials.
	tr := &http.Transport{
		Protocols:       protocols,
		MaxConnsPerHost: 1,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialCount.Add(1)
			return dialer.DialContext(ctx, network, addr)
		},
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 10 * time.Second}, &dialCount
}

func newHTTP1Client(t *testing.T) *http.Client {
	t.Helper()
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	tr := &http.Transport{Protocols: protocols}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 10 * time.Second}
}

func TestNewHTTPServerServesH2CAndHTTP1(t *testing.T) {
	e, _, _ := newGzipTestEnv(t)

	const wantConcurrent = 4
	var arrived, inFlight, maxInFlight atomic.Int32
	allArrived := make(chan struct{})
	var closeOnce sync.Once
	addSupplierTestRoute(t, e, "h2c-barrier", "vendor-h2c", "h2c-barrier", "h2c-up", chatAPI, func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		if arrived.Add(1) == wantConcurrent {
			closeOnce.Do(func() { close(allArrived) })
		}
		select {
		case <-allArrived:
		case <-r.Context().Done():
			http.Error(w, "canceled", http.StatusRequestTimeout)
			return
		case <-time.After(5 * time.Second):
			http.Error(w, "barrier timeout", http.StatusGatewayTimeout)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c_h2c","object":"chat.completion","model":"h2c-up","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`)
	})

	baseURL, srv := startH2CGatewayServer(t, e.g, nil)

	// HTTP/1.1 callers keep working alongside h2c.
	h1 := newHTTP1Client(t)
	h1Health, err := h1.Get(baseURL + "/healthz")
	if err != nil {
		t.Fatalf("HTTP/1.1 GET /healthz: %v", err)
	}
	h1HealthBody, _ := io.ReadAll(h1Health.Body)
	h1Health.Body.Close()
	if h1Health.StatusCode != http.StatusOK || h1Health.ProtoMajor != 1 || string(h1HealthBody) != "ok" {
		t.Fatalf("HTTP/1.1 /healthz got status=%d proto=%s body=%q", h1Health.StatusCode, h1Health.Proto, h1HealthBody)
	}

	h1Req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", strings.NewReader(`{"model":"gz-model","messages":[{"role":"user","content":"h1"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	h1Req.Header.Set("Authorization", "Bearer kb")
	h1Req.Header.Set("Content-Type", "application/json")
	h1Resp, err := h1.Do(h1Req)
	if err != nil {
		t.Fatalf("HTTP/1.1 POST /v1/chat/completions: %v", err)
	}
	h1Body, _ := io.ReadAll(h1Resp.Body)
	h1Resp.Body.Close()
	if h1Resp.StatusCode != http.StatusOK || h1Resp.ProtoMajor != 1 || h1Resp.Header.Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("HTTP/1.1 chat got status=%d proto=%s reqID=%q body=%s", h1Resp.StatusCode, h1Resp.Proto, h1Resp.Header.Get("X-Tollarch-Request-Id"), h1Body)
	}

	// Establish the single h2c connection, then verify four concurrent requests
	// multiplex simultaneously over that one TCP connection. newH2CClient caps
	// connections per host, so the dial count proves the server kept that
	// connection alive and carried every stream instead of a client-side race
	// opening extra dials.
	h2c, dialCount := newH2CClient(t)
	h2cHealth, err := h2c.Get(baseURL + "/healthz")
	if err != nil {
		t.Fatalf("h2c warmup GET /healthz: %v", err)
	}
	h2cHealthBody, _ := io.ReadAll(h2cHealth.Body)
	h2cHealth.Body.Close()
	if h2cHealth.StatusCode != http.StatusOK || h2cHealth.ProtoMajor != 2 || string(h2cHealthBody) != "ok" {
		t.Fatalf("h2c warmup /healthz got status=%d proto=%s body=%q", h2cHealth.StatusCode, h2cHealth.Proto, h2cHealthBody)
	}
	if got := dialCount.Load(); got != 1 {
		t.Fatalf("expected 1 TCP dial after h2c warmup, got %d", got)
	}

	type result struct {
		status     int
		protoMajor int
		reqID      string
		body       string
		err        error
	}
	results := make([]result, wantConcurrent)
	var wg sync.WaitGroup
	for i := range wantConcurrent {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			payload := fmt.Sprintf(`{"model":"h2c-barrier","messages":[{"role":"user","content":"req-%d"}]}`, idx)
			req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", strings.NewReader(payload))
			if err != nil {
				results[idx] = result{err: err}
				return
			}
			req.Header.Set("Authorization", "Bearer kb")
			req.Header.Set("Content-Type", "application/json")
			resp, err := h2c.Do(req)
			if err != nil {
				results[idx] = result{err: err}
				return
			}
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			results[idx] = result{
				status:     resp.StatusCode,
				protoMajor: resp.ProtoMajor,
				reqID:      resp.Header.Get("X-Tollarch-Request-Id"),
				body:       string(raw),
			}
		}(i)
	}
	wg.Wait()

	seenIDs := make(map[string]bool, wantConcurrent)
	for i, res := range results {
		if res.err != nil {
			t.Fatalf("h2c request %d failed: %v", i, res.err)
		}
		if res.status != http.StatusOK || res.protoMajor != 2 || res.reqID == "" {
			t.Fatalf("h2c request %d got status=%d protoMajor=%d reqID=%q body=%s", i, res.status, res.protoMajor, res.reqID, res.body)
		}
		if seenIDs[res.reqID] {
			t.Fatalf("duplicate X-Tollarch-Request-Id %q across concurrent h2c requests", res.reqID)
		}
		seenIDs[res.reqID] = true
	}
	if got := dialCount.Load(); got != 1 {
		t.Fatalf("expected 1 TCP dial for %d concurrent h2c requests, got %d", wantConcurrent, got)
	}
	if got := maxInFlight.Load(); got != wantConcurrent {
		t.Fatalf("expected max concurrency %d over h2c, got %d", wantConcurrent, got)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("graceful Shutdown after h2c traffic failed: %v", err)
	}
}

// TestNewH2CClientKeepsOneDialForConcurrentRequests guards the single-connection
// client setup the h2c dial checks rely on. Go's http.Transport does not
// coalesce cold unencrypted HTTP/2 dials: without the per-host connection cap,
// four requests started together on a cold client open four TCP connections
// even though HTTP/2 multiplexes them on one.
func TestNewH2CClientKeepsOneDialForConcurrentRequests(t *testing.T) {
	e := setup(t)
	baseURL, _ := startH2CGatewayServer(t, e.g, nil)
	h2c, dialCount := newH2CClient(t)

	const wantConcurrent = 4
	start := make(chan struct{})
	errs := make(chan error, wantConcurrent)
	var wg sync.WaitGroup
	for range wantConcurrent {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			resp, err := h2c.Get(baseURL + "/healthz")
			if err != nil {
				errs <- fmt.Errorf("GET /healthz: %w", err)
				return
			}
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || resp.ProtoMajor != 2 || string(raw) != "ok" {
				errs <- fmt.Errorf("GET /healthz got status=%d proto=%s body=%q", resp.StatusCode, resp.Proto, raw)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := dialCount.Load(); got != 1 {
		t.Fatalf("expected 1 TCP dial for %d concurrent h2c requests on a cold client, got %d", wantConcurrent, got)
	}
}

func TestNewHTTPServerH2CSSEStreamingAndGzip(t *testing.T) {
	e, _, getLast := newGzipTestEnv(t)

	chunk1Seen := make(chan struct{})
	addSupplierTestRoute(t, e, "h2c-sse", "vendor-h2c-sse", "h2c-sse", "h2c-sse-up", chatAPI, func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "missing flusher", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = io.WriteString(w, "data: {\"id\":\"s1\",\"object\":\"chat.completion.chunk\",\"model\":\"h2c-sse-up\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"first\"}}]}\n\n")
		flusher.Flush()
		select {
		case <-chunk1Seen:
		case <-r.Context().Done():
			return
		case <-time.After(5 * time.Second):
			return
		}
		_, _ = io.WriteString(w, "data: {\"id\":\"s1\",\"object\":\"chat.completion.chunk\",\"model\":\"h2c-sse-up\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"second\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":2}}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	})

	baseURL, _ := startH2CGatewayServer(t, e.g, nil)
	h2c, _ := newH2CClient(t)

	t.Run("sse_unbuffered", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", strings.NewReader(`{"model":"h2c-sse","stream":true,"messages":[{"role":"user","content":"stream"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer kb")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		resp, err := h2c.Do(req)
		if err != nil {
			t.Fatalf("h2c SSE request failed: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.ProtoMajor != 2 {
			raw, _ := io.ReadAll(resp.Body)
			t.Fatalf("h2c SSE got status=%d protoMajor=%d body=%s", resp.StatusCode, resp.ProtoMajor, raw)
		}

		reader := bufio.NewReader(resp.Body)
		var sawFirst, sawSecond, sawDone bool
		for {
			line, err := reader.ReadString('\n')
			if strings.Contains(line, `"first"`) && !sawFirst {
				sawFirst = true
				close(chunk1Seen)
			}
			if strings.Contains(line, `"second"`) {
				sawSecond = true
			}
			if strings.Contains(line, "[DONE]") {
				sawDone = true
				break
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				t.Fatalf("reading h2c SSE stream: %v", err)
			}
		}
		if !sawFirst || !sawSecond || !sawDone {
			t.Fatalf("incomplete h2c SSE stream: sawFirst=%v sawSecond=%v sawDone=%v", sawFirst, sawSecond, sawDone)
		}
	})

	t.Run("gzip_request", func(t *testing.T) {
		const marker = "h2c-gzip-marker-7192"
		payload := gzipBytes(t, []byte(`{"model":"gz-model","messages":[{"role":"user","content":"`+marker+`"}]}`))
		req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer kb")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Content-Encoding", "gzip")
		resp, err := h2c.Do(req)
		if err != nil {
			t.Fatalf("h2c gzip request failed: %v", err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.ProtoMajor != 2 {
			t.Fatalf("h2c gzip got status=%d protoMajor=%d body=%s", resp.StatusCode, resp.ProtoMajor, raw)
		}
		upBody, upEnc := getLast()
		if !bytes.Contains(upBody, []byte(marker)) || upEnc != "" {
			t.Fatalf("upstream did not receive decoded h2c gzip body: enc=%q hasMarker=%v", upEnc, bytes.Contains(upBody, []byte(marker)))
		}
	})

	t.Run("anthropic_messages", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/messages", strings.NewReader(`{"model":"gz-msg-model","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("x-api-key", "kb")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("anthropic-version", "2023-06-01")
		resp, err := h2c.Do(req)
		if err != nil {
			t.Fatalf("h2c /v1/messages failed: %v", err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.ProtoMajor != 2 {
			t.Fatalf("h2c /v1/messages got status=%d protoMajor=%d body=%s", resp.StatusCode, resp.ProtoMajor, raw)
		}
	})

	t.Run("public_demo", func(t *testing.T) {
		eDemo, _, _ := newGzipTestEnv(t)
		eDemo.g.PublicDemo = &PublicDemo{}
		demoURL, _ := startH2CGatewayServer(t, eDemo.g, func(s *http.Server) {
			s.WriteTimeout = 20 * time.Second
		})
		demoClient, _ := newH2CClient(t)

		health, err := demoClient.Get(demoURL + "/healthz")
		if err != nil {
			t.Fatalf("PublicDemo h2c /healthz failed: %v", err)
		}
		_, _ = io.ReadAll(health.Body)
		health.Body.Close()
		if health.StatusCode != http.StatusOK || health.ProtoMajor != 2 {
			t.Fatalf("PublicDemo h2c /healthz got status=%d protoMajor=%d", health.StatusCode, health.ProtoMajor)
		}

		req, err := http.NewRequest(http.MethodPost, demoURL+"/v1/chat/completions", strings.NewReader(`{"model":"gz-model","messages":[{"role":"user","content":"demo"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer kb")
		req.Header.Set("Content-Type", "application/json")
		resp, err := demoClient.Do(req)
		if err != nil {
			t.Fatalf("PublicDemo h2c chat failed: %v", err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.ProtoMajor != 2 {
			t.Fatalf("PublicDemo h2c chat got status=%d protoMajor=%d body=%s", resp.StatusCode, resp.ProtoMajor, raw)
		}
	})
}

func TestNewHTTPServerH2CEnforcesTimeoutsAndRejectsUpgradeSmuggling(t *testing.T) {
	t.Run("stalled_body_408", func(t *testing.T) {
		e := limitsFixture(t)
		west, east := pinPool(t, e, chatAPI)
		baseURL, _ := startH2CGatewayServer(t, e.g, func(s *http.Server) {
			s.ReadTimeout = 300 * time.Millisecond
		})
		h2c, _ := newH2CClient(t)

		pr, pw := io.Pipe()
		writerDone := make(chan struct{})
		go func() {
			defer close(writerDone)
			_, _ = io.WriteString(pw, `{"model":"pool"`)
			// Hold the pipe open without EOF until the server times out the body read.
		}()
		t.Cleanup(func() {
			_ = pw.Close()
			<-writerDone
		})

		req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", pr)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer kb")
		req.Header.Set("Content-Type", "application/json")
		resp, err := h2c.Do(req)
		if err != nil {
			t.Fatalf("stalled h2c upload expected HTTP 408 response, got error: %v", err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		_ = pw.Close()

		rec := httptest.NewRecorder()
		for k, vs := range resp.Header {
			for _, v := range vs {
				rec.Header().Add(k, v)
			}
		}
		rec.Code = resp.StatusCode
		_, _ = rec.Body.Write(raw)

		if resp.ProtoMajor != 2 {
			t.Fatalf("expected HTTP/2 response, got %s", resp.Proto)
		}
		readActionable(t, rec, http.StatusRequestTimeout, "upload_incomplete")
		if rec.Header().Get(retryHeader) != "true" {
			t.Fatalf("expected %s: true, got %v", retryHeader, rec.Header())
		}
		if rec.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Fatalf("expected X-Tollarch-Request-Id on 408 response")
		}
		if west.Load()+east.Load() != 0 {
			t.Fatalf("upstream called %d times on stalled h2c upload", west.Load()+east.Load())
		}
	})

	t.Run("upgrade_h2c_rejected", func(t *testing.T) {
		e := limitsFixture(t)
		baseURL, _ := startH2CGatewayServer(t, e.g, nil)
		addr := strings.TrimPrefix(baseURL, "http://")

		conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

		_, err = io.WriteString(conn, "GET /healthz HTTP/1.1\r\nHost: x\r\nConnection: Upgrade, HTTP2-Settings\r\nUpgrade: h2c\r\nHTTP2-Settings: AAMAAABkAARAAAAAAAIAAAAA\r\n\r\n")
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatalf("reading Upgrade: h2c response: %v", err)
		}
		defer resp.Body.Close()
		_, _ = io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK || resp.ProtoMajor != 1 || resp.Header.Get("Upgrade") != "" {
			t.Fatalf("expected HTTP/1.1 200 without Upgrade, got status=%d proto=%s upgrade=%q", resp.StatusCode, resp.Proto, resp.Header.Get("Upgrade"))
		}
	})

	t.Run("partial_preface_read_header_timeout", func(t *testing.T) {
		e := limitsFixture(t)
		baseURL, _ := startH2CGatewayServer(t, e.g, func(s *http.Server) {
			s.ReadHeaderTimeout = 200 * time.Millisecond
		})
		addr := strings.TrimPrefix(baseURL, "http://")

		conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()

		start := time.Now()
		if _, err := io.WriteString(conn, "PRI * HTTP/2"); err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		got, readErr := io.ReadAll(conn)
		elapsed := time.Since(start)
		var netErr net.Error
		if errors.As(readErr, &netErr) && netErr.Timeout() {
			t.Fatalf("server did not close partial h2c preface before client 2s timeout (elapsed=%v, bytes=%q, err=%v)", elapsed, string(got), readErr)
		}
		if elapsed >= 2*time.Second {
			t.Fatalf("expected prompt close on partial preface, elapsed=%v", elapsed)
		}
		if len(got) > 0 && !bytes.HasPrefix(got, []byte("HTTP/1.1 400 ")) && !bytes.HasPrefix(got, []byte("HTTP/1.1 408 ")) {
			t.Fatalf("unexpected response to partial h2c preface after %v: %q", elapsed, string(got))
		}
	})
}
