package gateway

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/caoergou/tollarch/internal/egress"
)

type proxyDiagnostic struct {
	Connection string    `json:"connection"`
	Auth       string    `json:"auth"`
	Upstream   string    `json:"upstream"`
	TLS        string    `json:"tls"`
	Status     int       `json:"upstream_http_status,omitempty"`
	At         time.Time `json:"at"`
	ElapsedMS  int64     `json:"elapsed_ms"`
}

func proxyDiagnosticClient(proxy *url.URL) (*http.Client, *http.Transport) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = egress.Dial(transport.DialContext)
	transport.Proxy = http.ProxyURL(proxy) // a nil URL here is explicitly direct
	transport.DisableKeepAlives = true
	return &http.Client{
		Transport: transport,
		Timeout:   8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, transport
}

func diagnoseProxy(ctx context.Context, proxy *url.URL, target string) proxyDiagnostic {
	start := time.Now()
	result := proxyDiagnostic{Connection: "not_checked", Auth: "not_checked", Upstream: "not_checked", TLS: "not_checked", At: start.UTC()}
	if proxy == nil {
		result.Connection = "unconfigured"
		return result
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodHead, target, nil)
	if err != nil {
		result.Upstream = "failed"
		return result
	}
	client, transport := proxyDiagnosticClient(proxy)
	defer transport.CloseIdleConnections()
	var connected, connectedToTarget, tlsOK, tlsFailed, tlsProxyFailed atomic.Bool
	var handshakes, connectStatus atomic.Int32
	trace := &httptrace.ClientTrace{
		ConnectDone: func(_, _ string, err error) {
			if err == nil {
				connected.Store(true)
			}
		},
		GotConn: func(httptrace.GotConnInfo) { connectedToTarget.Store(true) },
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			if handshakes.Add(1) == 1 && proxy.Scheme == "https" {
				tlsProxyFailed.Store(err != nil)
				return
			}
			tlsFailed.Store(err != nil)
			tlsOK.Store(err == nil)
		},
	}
	transport.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, response *http.Response) error {
		connectStatus.Store(int32(response.StatusCode))
		return nil
	}
	response, err := client.Do(request.WithContext(httptrace.WithClientTrace(ctx, trace)))
	result.ElapsedMS = time.Since(start).Milliseconds()
	if !connected.Load() {
		result.Connection = "failed"
		return result
	}
	result.Connection = "ok"
	if tlsProxyFailed.Load() {
		result.Connection = "proxy_tls_failed"
		return result
	}
	if response != nil {
		defer response.Body.Close()
		if response.StatusCode == http.StatusProxyAuthRequired {
			result.Auth = "failed"
			return result
		}
	}
	if connectStatus.Load() == http.StatusProxyAuthRequired || socksAuthRejected(err) {
		result.Auth = "failed"
		return result
	}
	if err == nil || connectedToTarget.Load() || connectStatus.Load() == http.StatusOK || tlsOK.Load() || tlsFailed.Load() {
		result.Auth = "ok"
	}
	// A CONNECT 200 or a successful upstream TLS handshake establishes a
	// path to the target even when the subsequent HTTP operation times out.
	result.Upstream = "failed"
	if connectedToTarget.Load() || connectStatus.Load() == http.StatusOK || tlsOK.Load() || tlsFailed.Load() {
		result.Upstream = "ok"
	}
	if request.URL.Scheme == "http" {
		result.TLS = "not_applicable"
		// The forward proxy may generate the error itself.
		if strings.HasPrefix(proxy.Scheme, "http") && (err != nil || response.StatusCode >= 400) {
			result.Auth = "not_checked"
			result.Upstream = "unconfirmed"
		}
	} else if tlsFailed.Load() {
		result.TLS = "failed"
	} else if tlsOK.Load() {
		result.TLS = "ok"
	}
	if response != nil {
		result.Status = response.StatusCode
	}
	return result
}

func socksAuthRejected(err error) bool {
	// The standard library's SOCKS client exposes these failures as wrapped
	// errors without an exported authentication error type.
	if err == nil {
		return false
	}
	message := err.Error()
	return strings.HasSuffix(message, "no acceptable authentication methods") ||
		strings.HasSuffix(message, "username/password authentication failed")
}

func (g *Gateway) handleProxyProbe(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var body struct {
		ConnectionID string `json:"connection_id"`
	}
	if !decodeProxyRequest(w, r, &body) {
		return
	}
	g.channels.mu.RLock()
	p, exists := g.channels.proxies[r.PathValue("id")]
	index := connectionIndex(g.channels.connections, body.ConnectionID)
	var target string
	if index >= 0 {
		target = g.channels.connections[index].BaseURL
	}
	g.channels.mu.RUnlock()
	if !exists || target == "" {
		writeCatalogError(w, http.StatusNotFound, "Select a saved proxy and connection.")
		return
	}
	writeJSON(w, http.StatusOK, diagnoseProxy(r.Context(), p.url, target))
}
