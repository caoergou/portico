package model

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
)

func TestExchangeCancellationFacts(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, ex := ObserveExchange(t.Context(), false)
	for _, tc := range []struct {
		name                       string
		ctx                        context.Context
		cause                      error
		wantCanceled, wantTimedOut bool
	}{
		{"caller canceled", ctx, context.Canceled, true, false},
		{"genuine failure before cancellation", ctx, errors.New("TLS failure"), false, false},
		{"transport canceled without caller leaving", t.Context(), context.Canceled, false, false},
		{"server shutdown", ctx, errors.New("shutdown"), false, false},
		{"header deadline", t.Context(), context.DeadlineExceeded, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex.start(nil, httptest.NewRequest("POST", "https://test.invalid/search", nil))
			if ex.Facts().Canceled {
				t.Fatal("inherited a prior cancellation")
			}
			result := classifyTransportFailure(tc.cause, false, tc.ctx, tc.wantTimedOut)
			if !errors.Is(result, ErrProviderNotReached) {
				t.Fatalf("result %v", result)
			}
			ex.fail(result, tc.cause, false)
			facts := ex.Facts()
			if facts.Canceled != tc.wantCanceled || facts.TimedOut != tc.wantTimedOut {
				t.Fatalf("got %+v", facts)
			}
		})
	}
}
