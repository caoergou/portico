package gateway

import (
	"context"
	"errors"
	"testing"

	"github.com/caoergou/tollarch/internal/model"
)

func TestProviderHTTPStatusIsOnlyWhatTheProviderAnswered(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		status int
		err    error
		want   int
	}{
		{"rejected", 400, &model.ProviderError{Status: 400}, 400},
		{"provider 502", 502, &model.ProviderError{Status: 502}, 502},
		{"gateway 502", 502, errors.New("decode"), 0},
		{"not reached", 502, model.ErrProviderNotReached, 0},
		{"unknown", 502, model.ErrAcceptanceUnknown, 0},
		{"retired", 404, errProbeRetired, 0},
		{"no text", 200, errProbeMissingCompletion, 200},
	} {
		if got := providerHTTPStatus(ctx, tc.status, tc.err); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if got := providerHTTPStatus(canceled, 500, errors.New("x")); got != 0 {
		t.Errorf("canceled: got %d", got)
	}
}
