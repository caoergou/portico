// Package egress holds the rule about where this process may open connections to.
//
// Every transport of the server dials through Dial: the one for models, tests,
// model lists and web search, the one for tool servers and the one that tests a
// proxy. Only puts http.DefaultTransport behind the same rule, which sign-in and
// the price catalog use. TestEveryDialerIsKnown lists them.
package egress

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
)

// ErrPublicDemo refuses an address of a process that Only has closed.
var ErrPublicDemo = errors.New("this is a public demo and it only reaches its own simulated provider and tool server")

// DialFunc is the dial function of an http.Transport.
type DialFunc = func(ctx context.Context, network, address string) (net.Conn, error)

var only atomic.Pointer[map[string]bool] // nil in every process but a public demo

// Only closes this process: from now on it connects to these addresses and to
// nothing else. Each one is an IP address with its port. release ends the limit.
func Only(addresses ...string) (release func()) {
	guardDefaultTransport()
	allowed := make(map[string]bool, len(addresses))
	for _, a := range addresses {
		allowed[a] = true
	}
	previous := only.Swap(&allowed)
	return func() { only.Store(previous) }
}

// Third parties, such as the OIDC library, use the default transport.
var guardDefaultTransport = sync.OnceFunc(func() {
	if tr, ok := http.DefaultTransport.(*http.Transport); ok {
		tr.DialContext = Dial(tr.DialContext)
	}
})

// Check reports whether Only is in effect, and refuses any other address: the
// host and port that a transport dials, or the Host of a URL. It compares the
// text: a name that leads to an allowed address, another spelling of it and
// another port are refused, and nothing is looked up to decide that.
func Check(address string) (limited bool, err error) {
	allowed := only.Load()
	if allowed == nil {
		return false, nil
	}
	if !(*allowed)[address] {
		return true, ErrPublicDemo
	}
	return true, nil
}

// Dial puts the rule in front of the dial function of a transport. The address
// is still the one of the request here, before a name is resolved. Redirects and
// proxies arrive here like every other connection.
func Dial(next DialFunc) DialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if _, err := Check(address); err != nil {
			return nil, err
		}
		return next(ctx, network, address)
	}
}
