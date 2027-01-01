package gateway

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/category"
	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
	"github.com/caoergou/tollarch/internal/quota"
)

func (g *Gateway) reserveSearch(ctx context.Context, c *Call, m *manifest.Manifest, maxUsage pricing.Usage) error {
	if err := g.checkCallEntitlement(ctx, c); err != nil {
		return err
	}
	amount, currency, known := dimsMicrosAndCurrency(pricing.Price(m, g.Catalog, "", maxUsage))
	bound := func() (int64, error) {
		if !known || amount < 0 || len(maxUsage) == 0 {
			return 0, quota.ErrNoBound
		}
		return amount, nil
	}
	var (
		held            bool
		exchangeRates   map[string]float64
		intentID        string
		writtenIntent   meter.AttemptIntent
		attemptedIntent bool
		foldedAttempted bool
	)
	fold := g.canFoldIntent() && c.ledgerIntentID == ""
	if fold {
		p, task := c.Principal, taskFromContext(ctx)
		writtenIntent = meter.AttemptIntent{
			RequestID: c.RequestID, CreatedAt: c.Started, Capability: c.Capability, Plugin: m.ID, Client: c.Client,
			UserID: p.User, PrincipalKind: p.LedgerKind(), KeyID: p.KeyID, KeyName: p.KeyName,
			SessionKeyHash: task.hash, SessionSource: task.source,
		}
		foldedAttempted = true
	}
	err := g.withOptionalReservationPolicyForModel(ctx, c.Principal, "", func(ctx context.Context, tx access.QuotaTx, policy quotaPolicy) error {
		held, exchangeRates, intentID, attemptedIntent = false, nil, "", false
		if err := quota.CheckPaused(policy.limits); err != nil {
			return err
		}
		amounts, err := readSpendAmountsTx(ctx, tx, c.Principal)
		if err != nil {
			return err
		}
		if len(policy.limits) > 0 || amounts.any() {
			if tx != nil {
				if err := tx.LockMembers(ctx, c.Principal); err != nil {
					return err
				}
			}
			held, err = g.reserveSpend(ctx, tx, c, currency, bound, policy)
			if err != nil {
				return err
			}
			exchangeRates = holdRates(held, policy.rates)
		}
		if fold && tx != nil {
			attemptedIntent = true
			id, ierr := g.Ledger.BeginAttemptTx(ctx, tx.SQLTx(), writtenIntent)
			if ierr != nil {
				return &foldedIntentError{err: ierr, held: held}
			}
			intentID = id
		}
		return nil
	})
	if err != nil {
		var fie *foldedIntentError
		if errors.As(err, &fie) {
			g.noteFoldedIntentErr(c, fie.err)
			if c.quotaHeld {
				g.releaseModelReservation(ctx, c)
			}
			return errLedgerUnavailable
		}
		if attemptedIntent {
			g.noteFoldedIntentErr(c, err)
			if c.quotaHeld {
				g.releaseModelReservation(ctx, c)
			}
			return errLedgerUnavailable
		}
		return err
	}
	c.quotaHeld = c.quotaHeld || held
	c.holdRates = exchangeRates
	if intentID != "" {
		g.recordFoldedIntent(c, intentID, writtenIntent)
	}
	if !foldedAttempted && g.Ledger.HasStore() && c.ledgerIntentID == "" {
		p, task := c.Principal, taskFromContext(ctx)
		err = g.beginIntent(ctx, c, meter.AttemptIntent{
			RequestID: c.RequestID, CreatedAt: c.Started, Capability: c.Capability, Plugin: m.ID, Client: c.Client,
			UserID: p.User, PrincipalKind: p.LedgerKind(), KeyID: p.KeyID, KeyName: p.KeyName,
			SessionKeyHash: task.hash, SessionSource: task.source,
		})
		if err != nil {
			g.releaseModelReservation(ctx, c)
			return errLedgerUnavailable
		}
	}
	return ctx.Err()
}

func (g *Gateway) dispatchSearch(ctx context.Context, c *Call, req category.SearchRequest, r *http.Request) (category.SearchResponse, error) {
	var stop func()
	var denied, skipped error
	var started time.Time
	var exchange *model.Exchange
	finishAttempt := func(err error) int {
		if exchange == nil {
			return 0
		}
		last, seen := &c.Attempts[len(c.Attempts)-1], exchange.Facts()
		last.LatencyMS, last.HTTPStatus = time.Since(started).Milliseconds(), seen.Status
		if err != nil {
			last.FailureStage, last.TimedOut = seen.Stage, seen.TimedOut
		}
		if seen.Canceled && errors.Is(err, model.ErrProviderNotReached) && clientLeft(ctx) {
			last.EndedBy = meter.EndedByClient
		}
		if errors.Is(err, category.ErrSearchRefused) && seen.Status >= 500 {
			last.FailureClass = string(provider.FailureOverloaded)
		}
		exchange.Release()
		exchange = nil
		return last.HTTPStatus
	}
	admit := func(m *manifest.Manifest, maxUsage pricing.Usage) (context.Context, error) {
		finishAttempt(category.ErrSearchRefused) // nothing else lets the next provider try
		if r != nil {
			var p *access.Principal
			p, denied = g.currentModelPrincipal(r)
			if denied != nil {
				return nil, denied
			}
			c.Principal = p
		}
		denied = g.reserveSearch(ctx, c, m, maxUsage)
		if denied != nil {
			var detail *BudgetDetail
			if errors.Is(denied, quota.ErrNoBound) || errors.Is(denied, quota.ErrMissingExchangeRate) || errors.As(denied, &detail) && !detail.Paused {
				skipped = clearerRefusal(skipped, denied)
				return nil, category.ErrSkipVendor
			}
			return nil, denied
		}
		if c.quotaHeld && stop == nil {
			stop = g.keepQuotaHold(c.RequestID, defaultHoldRenewal)
		}
		started = time.Now()
		var observed context.Context
		observed, exchange = model.ObserveExchange(ctx, false)
		c.Attempts = append(c.Attempts, meter.Attempt{ID: newID(), Plugin: m.ID, Status: "error"})
		return observed, nil
	}
	defer func() {
		if stop != nil {
			stop()
		}
	}()
	resp, at, err := g.Router.SearchWithAdmission(ctx, g.Plugins(), req, admit)
	if errors.Is(err, category.ErrSkipVendor) {
		err, denied = skipped, skipped
	}
	if denied != nil && c.ledgerIntentID == "" {
		c.microdollars, c.priceSource = new(int64), priceNoEgress
		c.deny(denied)
		g.recordDenial(ctx, c)
		return resp, denied
	}
	g.priceCall(ctx, c, at.Plugin, "", at.Usage, err)
	c.costPending = errors.Is(err, model.ErrAcceptanceUnknown) || ((err == nil || len(at.Usage) > 0) && c.microdollars == nil)
	if err != nil && !c.costPending && len(at.Usage) == 0 {
		// Only confirmed rejections or local failures can end without usage.
		c.microdollars, c.priceSource = new(int64), string(pricing.SourceRateCard)
		if errors.Is(err, model.ErrProviderNotReached) || len(c.Attempts) == 0 {
			c.priceSource = priceNoEgress
		}
	}
	status := finishAttempt(err)
	recordedErr := err
	clientCanceled := clientLeft(ctx)
	if errors.Is(err, model.ErrProviderNotReached) {
		// A cancellation after a failed dial must not change a stored
		// provider failure to an aborted request.
		clientCanceled = len(c.Attempts) > 0 && c.Attempts[len(c.Attempts)-1].EndedBy == meter.EndedByClient
	}
	if n := len(c.Attempts); n > 0 {
		last := &c.Attempts[n-1]
		last.Status, last.Dims = c.Status, c.Dims
		// The adapter reports that nothing was sent. Keep that result for
		// pricing and the caller, but record who stopped the connection.
		if last.EndedBy == meter.EndedByClient {
			recordedErr = context.Canceled
			c.Status, c.Err = "aborted", recordedErr.Error()
		}
	}
	if denied != nil {
		c.rememberRefusal(denied)
	}
	g.settleCallAttempt(ctx, c.Principal, c, status, c.microdollars, c.currency, c.priceSource, c.costPending, clientCanceled, recordedErr)
	if err != nil && !c.costPending && len(at.Usage) == 0 {
		g.releaseModelReservation(ctx, c) // also when the ledger could not settle it
	}
	g.Bus.Emit(ctx, hooks.MeterRecord, c)
	return resp, err
}
