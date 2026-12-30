package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
)

const (
	proxyEchoEnv      = "TOLLARCH_PROXY_IP_ECHO_URL"
	ipQuerySelfLookup = "https://api.ipquery.io/?format=json"
)

type proxyEcho struct {
	url    string
	source string
}

func configuredProxyEcho() proxyEcho {
	if configured := os.Getenv(proxyEchoEnv); configured != "" {
		u, err := url.Parse(configured)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return proxyEcho{}
		}
		return proxyEcho{url: u.String(), source: "custom"}
	}
	return proxyEcho{url: ipQuerySelfLookup, source: "ipquery"}
}

type echoResult struct {
	State     string `json:"state"`
	IP        string `json:"ip,omitempty"`
	Country   string `json:"country,omitempty"`
	City      string `json:"city,omitempty"`
	ASN       string `json:"asn,omitempty"`
	Network   string `json:"network,omitempty"`
	IsHosting *bool  `json:"is_hosting,omitempty"`
}

func queryProxyEcho(ctx context.Context, proxy *url.URL, source proxyEcho) echoResult {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source.url, nil)
	if err != nil {
		return echoResult{State: "failed"}
	}
	client, transport := proxyDiagnosticClient(proxy)
	defer transport.CloseIdleConnections()
	response, err := client.Do(request)
	if err != nil {
		return echoResult{State: "failed"}
	}
	defer response.Body.Close()
	switch {
	case response.StatusCode == http.StatusTooManyRequests:
		return echoResult{State: "rate_limited"}
	case response.StatusCode < 200 || response.StatusCode >= 300:
		return echoResult{State: "failed"}
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 4097))
	if err != nil || len(raw) > 4096 {
		return echoResult{State: "failed"}
	}
	return parseProxyEcho(raw)
}

func parseProxyEcho(raw []byte) echoResult {
	var address struct {
		IP string `json:"ip"`
	}
	if json.Unmarshal(raw, &address) != nil {
		address.IP = string(raw)
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(address.IP))
	if err != nil || ip.Zone() != "" {
		return echoResult{State: "failed"}
	}

	var details struct {
		Location struct {
			Country string `json:"country"`
			City    string `json:"city"`
		} `json:"location"`
		ISP struct {
			ASN string `json:"asn"`
			Org string `json:"org"`
		} `json:"isp"`
		Risk struct {
			IsDatacenter *bool `json:"is_datacenter"`
		} `json:"risk"`
	}
	// An IP-only echo remains valid when optional metadata is absent or uses a different schema.
	_ = json.Unmarshal(raw, &details)
	return echoResult{
		State: "ok", IP: ip.String(), Country: details.Location.Country, City: details.Location.City,
		ASN: details.ISP.ASN, Network: details.ISP.Org, IsHosting: details.Risk.IsDatacenter,
	}
}

func (g *Gateway) handleProxyIP(compare bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var body struct{}
		if !decodeProxyRequest(w, r, &body) {
			return
		}
		echo := configuredProxyEcho()
		if echo.url == "" {
			writeJSON(w, http.StatusOK, map[string]string{"state": "echo_unconfigured"})
			return
		}
		proxy := g.proxyURL(r.PathValue("id"))
		if proxy == nil {
			writeCatalogError(w, http.StatusBadRequest, "Configure the proxy before checking its exit IP.")
			return
		}
		result := map[string]any{"state": "checked", "source": echo.source, "proxy": queryProxyEcho(r.Context(), proxy, echo)}
		if compare {
			result["direct"] = queryProxyEcho(r.Context(), nil, echo)
		}
		writeJSON(w, http.StatusOK, result)
	}
}
