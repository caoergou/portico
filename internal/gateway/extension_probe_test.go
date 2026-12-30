package gateway

import (
	"context"
	"errors"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

func TestHostPresetAdminCalls(t *testing.T) {
	x := presetLab(t)
	o := x.activate(t)
	e := x.e
	admin, err := e.g.Access.PrincipalFor("admin")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(t.Context(), ctxKey{}, admin)
	channel := e.g.channels.snapshot()[0]
	if channel.BaseURL != e.up.URL+"/v1" {
		t.Fatal("wrong simulator")
	}
	if _, _, err := e.g.runProbe(ctx, channel, newProbeCall(ctx, channel), false); err != nil || e.calls("primary") != 1 {
		t.Fatalf("approved test blocked: %v", err)
	}
	x.change("disable", o, nil, 200)
	if _, _, err := e.g.runProbe(ctx, channel, newProbeCall(ctx, channel), false); !errors.Is(err, access.ErrNotEntitled) || e.calls("primary") != 1 {
		t.Error("a disabled provider accepted a diagnostic call")
	}
	_, status, reason, _ := e.g.sendProbeStep(ctx, channel, &probeChallenge{api: chatAPI, feature: "streaming", body: map[string]any{"messages": []any{map[string]any{"role": "user", "content": "test"}}}})
	if status != "denied" || reason != "subscription_restricted" || e.calls("primary") != 1 {
		t.Errorf("disabled feature test: %s %s", status, reason)
	}
}

func TestHostPresetNoModelDiscovery(t *testing.T) {
	x := presetLab(t)
	x.activate(t)
	channel := x.e.g.channels.snapshot()[0]
	if channel.BaseURL != x.e.up.URL+"/v1" {
		t.Fatal("wrong simulator")
	}
	out := runZeroTokenAuthProbe(t.Context(), x.e.g, channel)
	if !errors.Is(out.guardErr, access.ErrNotEntitled) || x.e.calls("primary") != 0 {
		t.Error("inference permission granted model discovery")
	}
}

func TestHostPresetDirectorySelectors(t *testing.T) {
	x := presetLab(t)
	x.activate(t)
	e := x.e
	for _, ref := range []presetData{{"connection_id": "primary"}, {"channel_id": "primary-route"}} {
		ref["base_url"] = e.up.URL + "/v1"
		ref["proxy"] = "direct"
		code, _ := doWaveBJSON(t, e.srv, "POST", "/admin/api/provider-models/custom", consentAdmin, ref)
		if code != 403 || e.calls("primary") != 0 {
			t.Errorf("stored preset used for model discovery: %v got %d, calls %d", ref["channel_id"], code, e.calls("primary"))
		}
	}
}
