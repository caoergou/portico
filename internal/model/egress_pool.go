package model

import (
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// Read limits once at startup. Every egress path owns its own idle pool.
var (
	egressIdleTotal   = egressIdleLimit("TOLLARCH_EGRESS_MAX_IDLE_CONNS", 512)
	egressIdlePerHost = min(egressIdleTotal, egressIdleLimit("TOLLARCH_EGRESS_MAX_IDLE_CONNS_PER_HOST", 128))
)

func egressIdleLimit(name string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(name)))
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func newEgressTransport() *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConns = egressIdleTotal
	tr.MaxIdleConnsPerHost = egressIdlePerHost
	tr.IdleConnTimeout = 90 * time.Second
	tr.TLSHandshakeTimeout = 10 * time.Second
	tr.ReadBufferSize = 32 << 10
	tr.WriteBufferSize = 32 << 10
	tr.ForceAttemptHTTP2 = true
	return tr
}
