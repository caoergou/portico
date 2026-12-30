package gateway

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
)

func TestPostgresSlotReviewPendingProxy(t *testing.T) {
	dsn := postgresTestDSN(t)
	admin := postgresFixture(t, dsn)
	started, release := make(chan struct{}), make(chan struct{})
	slotRoute(t, admin, "alpha", 1_000_000, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		poolReply(chatAPI)(w, r)
	})
	slotRoute(t, admin, "beta", 1_000_000, poolReply(chatAPI))
	limitsRequest(t, admin, "PUT", adminSlotsPath, "alice", "", createCoding, 200)
	proxy := postgresFixture(t, dsn)
	before := getSlotDecision(t, admin, updateCoding)
	if !before.Allowed {
		t.Fatal("clean binding rejected", before.Reasons)
	}
	done := make(chan int, 1)
	go func() {
		body := strings.Replace(slotChat, `"messages"`, `"tools":[{"type":"function","function":{"name":"private_tool","parameters":{"type":"object"}}}],"messages"`, 1)
		done <- limitsResponse(proxy, "POST", "/v1/chat/completions", "", "kb", body).Code
	}()
	select {
	case <-started:
	case status := <-done:
		t.Fatalf("proxy failed: %d", status)
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("proxy did not dispatch")
	}
	defer func() {
		close(release)
		if status := <-done; status != 200 {
			t.Errorf("proxy status %d", status)
		}
	}()
	if v := getSlotDecision(t, admin, updateCoding); v.Allowed || !slices.Contains(v.Reasons, "pending") {
		t.Fatalf("admin missed shared pending call: %v", v.Reasons)
	}
	saveReviewedSlot(t, admin, updateCoding, before, 409)
	limitsRequest(t, admin, "PUT", adminSlotsPath, "alice", "", updateCoding, 200)
}

func TestSlotReviewPendingPlain(t *testing.T) {
	e := limitsFixture(t)
	started, release := make(chan struct{}), make(chan struct{})
	slotRoute(t, e, "alpha", 1_000_000, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		poolReply(chatAPI)(w, r)
	})
	beta := slotChannel("beta")
	beta.BaseURL = "https://api.openai.com/v1"
	if _, err := e.g.saveChannel(beta, true); err != nil {
		t.Fatal(err)
	}
	e.g.Catalog = catalog.New()
	e.g.Catalog.SetModels("openai", catalog.Model{ID: "beta", Context: 1})
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", createCoding, 200)
	done := make(chan int, 1)
	go func() { done <- limitsResponse(e, "POST", "/v1/chat/completions", "", "kb", slotChat).Code }()
	select {
	case <-started:
	case status := <-done:
		t.Fatalf("call failed: %d", status)
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("no current request")
	}
	defer func() {
		close(release)
		if status := <-done; status != 200 {
			t.Errorf("old call %d", status)
		}
	}()
	if v := getSlotDecision(t, e, updateCoding); v.Allowed || v.Traffic.Members != 1 || !slices.Contains(v.Reasons, "pending") {
		t.Fatalf("missing pending caller or context: %d / %v", v.Traffic.Members, v.Reasons)
	}
}

func TestSlotMixedRetiredPeer(t *testing.T) {
	e := replacementFixture(t)
	peer := slotChannel("older")
	peer.PublicModel = "beta"
	peer.BaseURL = "https://api.openai.com/v1"
	peer.Priority = 99
	if _, err := e.g.saveChannel(peer, true); err != nil {
		t.Fatal(err)
	}
	e.g.Catalog = catalog.New()
	e.g.Catalog.SetModels("openai", catalog.Model{ID: "older", SunsetDate: "2002-01-01"})
	if !e.g.slotRouteRetired(peer) {
		t.Fatal("fixture route not retired")
	}
	if v := getSlotDecision(t, e, updateCoding); v.Allowed || !slices.Contains(v.Reasons, "unavailable") {
		t.Fatalf("eligible retired route omitted: %v", v.Reasons)
	}
}

// Session projections seed pending usage directly, outside model dispatch.
func seedPendingSlot(t *testing.T, e *env, name string) {
	t.Helper()
	if _, err := e.g.Access.SQLiteStore().WriteModelSlot(t.Context(), modelSlot{Name: name, PrimaryModel: "private-target"}, access.AuditEvent{Actor: "alice"}); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresSlotReplacementKeepsQuotaBucket(t *testing.T) {
	dsn := postgresTestDSN(t)
	admin := postgresFixture(t, dsn)
	slotRoute(t, admin, "alpha", 1_000_000, poolReply(chatAPI))
	slotRoute(t, admin, "beta", 1_000_000, poolReply(chatAPI))
	limitsRequest(t, admin, "PUT", adminSlotsPath, "alice", "", createCoding, 200)
	proxy := postgresFixture(t, dsn)
	setQuota := func(patterns ...string) {
		for _, e := range []*env{admin, proxy} {
			group := e.g.Cfg.Groups["eng"]
			group.Quota = map[string]map[string]float64{}
			for _, pattern := range patterns {
				group.Quota[pattern] = map[string]float64{"input_tokens": 1}
			}
			e.g.Cfg.Groups["eng"] = group
		}
	}
	const old, next = "model:managed/alpha", "model:managed/beta"
	setQuota(old, next)
	limitsRequest(t, proxy, "POST", "/v1/chat/completions", "", "kb", slotChat, 200)
	proxy.g.Bus.Wait()
	p := &access.Principal{User: "bob", Groups: []string{"eng"}}
	if proxy.g.Access.Check(p, old) == nil || proxy.g.Access.Check(p, next) != nil || admin.g.Access.Check(p, old) != nil {
		t.Fatal("expected only the proxy's original quota to be exhausted")
	}
	review := getSlotDecision(t, admin, updateCoding)
	if review.Allowed || !slices.Contains(review.Reasons, "billing") {
		t.Fatalf("a different pattern resets the proxy's quota despite equal ceilings: %v", review.Reasons)
	}
	saveReviewedSlot(t, admin, updateCoding, review, 409)
	setQuota("model:managed/*")
	// A shared counter remains exhausted on the new target.
	proxy.g.Access.Consume(p, old, map[string]float64{"input_tokens": 1})
	if proxy.g.Access.Check(p, next) == nil {
		t.Fatal("shared quota did not carry over")
	}
	if review := getSlotDecision(t, admin, updateCoding); !review.Allowed {
		t.Fatal("same quota bucket wrongly blocked", review.Reasons)
	}
}
