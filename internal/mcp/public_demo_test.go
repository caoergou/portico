package mcp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/caoergou/tollarch/internal/egress"
)

func TestPublicDemoReachesOnlyItsToolServer(t *testing.T) {
	tools := httptest.NewServer((&MockUpstream{}).Handler("X-Token"))
	defer tools.Close()
	canary := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("a request left the demo") }))
	defer canary.Close()
	defer egress.Only(tools.Listener.Addr().String())()
	if list, err := NewUpstream(tools.URL).ListTools(context.Background(), "k", nil); err != nil || len(list) == 0 {
		t.Fatalf("the simulated tool server is not reached: %v", err)
	}
	for _, address := range []string{canary.URL, "https://tools.example/mcp"} {
		if _, err := NewUpstream(address).ListTools(context.Background(), "k", nil); !errors.Is(err, egress.ErrPublicDemo) {
			t.Errorf("%s: %v", address, err)
		}
	}
}
