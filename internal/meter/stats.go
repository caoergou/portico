package meter

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// StatsRow holds lightweight per-request stats attributes needed by /admin/api/channels and /admin/api/stats/upstreams.
type StatsRow struct {
	Time          time.Time
	RequestID     string
	Capability    string
	ChannelID     string
	DeploymentID  string
	Plugin        string
	UpstreamModel string
	Status        string
	Microdollars  *int64
	Currency      string
	PriceSource   string
	CostPending   bool
	ErrorCode     string
	Attempts      []Attempt
}

// RowCostSummary returns row-level settled cost when attempts carry no priced dimensions.
func (r StatsRow) RowCostSummary() CostSummary {
	return (Row{
		Status:       r.Status,
		CostPending:  r.CostPending,
		Microdollars: r.Microdollars,
		Currency:     r.Currency,
		PriceSource:  r.PriceSource,
	}).CostSummary()
}

type statsRowReader interface {
	VisitStatsRows(
		context.Context, time.Time, time.Time,
		func(rawTime, requestID, capability, channelID, deploymentID, plugin, upstreamModel, status string, micro *int64, currency, priceSource string, costPending bool, errorCode string, rawAttempts []byte) error,
	) error
}

// VisitStats streams the rows with attempts and all rows of models over [from, to) in newest-first order.
func (l *Ledger) VisitStats(ctx context.Context, from, to time.Time, visit func(StatsRow)) error {
	return l.VisitStatsAndTests(ctx, from, to, visit, nil)
}

// VisitStatsAndTests also hands an administrator's route tests to visitTest,
// in the same newest-first pass. Tests never reach visit.
func (l *Ledger) VisitStatsAndTests(ctx context.Context, from, to time.Time, visit, visitTest func(StatsRow)) error {
	decode := func(
		at time.Time,
		reqID, capName, channelID, depID, plugin, upstreamModel, status string,
		micro *int64,
		currency, priceSource string,
		costPending bool,
		errorCode string,
		rawAttempts []byte,
	) error {
		if at.Before(from) || !at.Before(to) {
			return errors.New("stats timestamp outside snapshot range")
		}
		var attempts []Attempt
		if len(rawAttempts) > 0 && string(rawAttempts) != "[]" && string(rawAttempts) != "null" {
			if err := json.Unmarshal(rawAttempts, &attempts); err != nil {
				return err
			}
		}
		if len(attempts) == 0 && !strings.HasPrefix(capName, "model:") {
			return nil
		}
		emit := visit
		if isRouteTest(attempts) {
			if visitTest == nil {
				return nil
			}
			emit = visitTest
		}
		plugin, channelID, depID, upstreamModel, _ = fillAttributionFromAttempts(plugin, channelID, depID, upstreamModel, "", attempts)
		currency, costPending, _ = recordedCost(currency, micro, priceSource, status, costPending, false)
		emit(StatsRow{
			Time:          at,
			RequestID:     reqID,
			Capability:    capName,
			ChannelID:     channelID,
			DeploymentID:  depID,
			Plugin:        plugin,
			UpstreamModel: upstreamModel,
			Status:        status,
			Microdollars:  micro,
			Currency:      currency,
			PriceSource:   priceSource,
			CostPending:   costPending,
			ErrorCode:     errorCode,
			Attempts:      attempts,
		})
		return nil
	}
	if st := l.attachedStore(); st != nil {
		reader, ok := st.(statsRowReader)
		if !ok {
			return errors.New("ledger store cannot stream upstream statistics")
		}
		return reader.VisitStatsRows(ctx, from, to, func(
			rawTime, reqID, capName, channelID, depID, plugin, upstreamModel, status string,
			micro *int64,
			currency, priceSource string,
			costPending bool,
			errorCode string,
			rawAttempts []byte,
		) error {
			at, err := parseTimeFlexible(rawTime)
			if err != nil {
				return err
			}
			return decode(at, reqID, capName, channelID, depID, plugin, upstreamModel, status, micro, currency, priceSource, costPending, errorCode, rawAttempts)
		})
	}
	events, err := l.QueryHistory(ctx, UsageFilter{From: from, To: to})
	if err != nil {
		return err
	}
	for _, ev := range events {
		if err := decode(
			ev.CreatedAt, ev.RequestID, ev.Capability, ev.ChannelID, ev.DeploymentID, ev.Plugin, ev.UpstreamModel, ev.Status,
			ev.Microdollars, ev.Currency, ev.PriceSource, ev.CostPending, ev.ErrorCode, []byte(ev.AttemptsJSON),
		); err != nil {
			return err
		}
	}
	return nil
}

// SpeedSample returns a paired first-byte and output-rate observation.
func (a Attempt) SpeedSample() (ttftMS int64, outputTPS float64, ok bool) {
	if a.Status != "ok" || a.Stream == nil || !*a.Stream || a.FirstByteMS == nil || a.LatencyMS <= *a.FirstByteMS {
		return 0, 0, false
	}
	for _, d := range a.Dims {
		if d.Dim == "output_tokens" && d.Quantity > 0 {
			return *a.FirstByteMS, d.Quantity / (float64(a.LatencyMS-*a.FirstByteMS) / 1000), true
		}
	}
	return 0, 0, false
}

func isRouteTest(attempts []Attempt) bool { return len(attempts) > 0 && attempts[0].Test }

type attemptRowReader interface {
	VisitAttemptRows(context.Context, time.Time, time.Time, func(string, string, []byte) error) error
}

// VisitAttempts reads one snapshot over [from, to), newest first.
func (l *Ledger) VisitAttempts(ctx context.Context, from, to time.Time, visit func(time.Time, string, []Attempt)) error {
	decode := func(at time.Time, requestID string, raw []byte) error {
		if at.Before(from) || !at.Before(to) {
			return errors.New("attempt timestamp outside snapshot range")
		}
		var attempts []Attempt
		if err := json.Unmarshal(raw, &attempts); err != nil {
			return err
		}
		if len(attempts) > 0 && !isRouteTest(attempts) {
			visit(at, requestID, attempts)
		}
		return nil
	}
	if st := l.attachedStore(); st != nil {
		reader, ok := st.(attemptRowReader)
		if !ok {
			return errors.New("ledger store cannot stream attempt statistics")
		}
		return reader.VisitAttemptRows(ctx, from, to, func(rawTime, requestID string, raw []byte) error {
			at, err := parseTimeFlexible(rawTime)
			if err != nil {
				return err
			}
			return decode(at, requestID, raw)
		})
	}
	events, err := l.QueryHistory(ctx, UsageFilter{From: from, To: to})
	if err != nil {
		return err
	}
	for _, ev := range events {
		if err := decode(ev.CreatedAt, ev.RequestID, []byte(ev.AttemptsJSON)); err != nil {
			return err
		}
	}
	return nil
}
