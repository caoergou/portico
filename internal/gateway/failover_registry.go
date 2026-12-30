package gateway

import (
	"errors"

	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/provider"
)

// rejectedByProvider marks a 5xx failure that the account's registered provider
// documents as "not taken on" (overloaded or temporarily unavailable before
// acceptance). It keeps the underlying error's text so ledger entries do not
// change.
type rejectedByProvider struct{ error }

func (r rejectedByProvider) Unwrap() error { return r.error }

func isRejectedByProvider(err error) bool {
	var r rejectedByProvider
	return errors.As(err, &r)
}

type classifiedFailureError struct {
	err   error
	class provider.FailureClass
}

func (e classifiedFailureError) Error() string { return e.err.Error() }
func (e classifiedFailureError) Unwrap() error { return e.err }

func withFailureClass(err error, class provider.FailureClass) error {
	if err == nil || class == provider.FailureNone {
		return err
	}
	return classifiedFailureError{err: err, class: class}
}

func failureClassOf(err error) provider.FailureClass {
	var c classifiedFailureError
	if errors.As(err, &c) {
		return c.class
	}
	return provider.FailureNone
}

// classifyAttemptFailure maps an upstream *model.ProviderError to a structured
// provider.FailureClass using the supplier rules declared in internal/provider.
func classifyAttemptFailure(providerID string, status int, err error) provider.FailureClass {
	if err == nil || errors.Is(err, model.ErrAcceptanceUnknown) {
		return provider.FailureNone
	}
	var answer *model.ProviderError
	if !errors.As(err, &answer) {
		return provider.FailureNone
	}
	sig := answer.Signal()
	if sig.Status == 0 {
		sig.Status = status
	}
	return provider.ClassifyFailure(providerID, sig)
}

// confirmedNotAccepted reports whether a 5xx failure from an account of
// providerID matches a registered "not accepted" (overloaded) answer declared
// in internal/provider. An account without a provider never matches
// (.agents/rules/protocol.md P1).
func confirmedNotAccepted(providerID string, status int, err error) bool {
	if providerID == "" || status < 500 {
		return false
	}
	var answer *model.ProviderError
	if !errors.As(err, &answer) || answer.Status != status {
		return false
	}
	return provider.ClassifyFailure(providerID, answer.Signal()) == provider.FailureOverloaded
}
