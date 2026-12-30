package gateway

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

const minimumModelSamples = 20

// modelMedian works in microdollars. The midpoint of an even sample can have
// half a microdollar. Never add two potentially large amounts as integers.
func modelMedian(costs []int64) *float64 {
	if len(costs) < minimumModelSamples {
		return nil
	}
	slices.Sort(costs)
	left, right := costs[(len(costs)-1)/2], costs[len(costs)/2]
	v := float64(left)/2 + float64(right)/2
	return &v
}

// addModelMetrics is opt-in. The shell and account editor should not pay for
// the ledger scan. Group by the public model recorded on the request, even
// when an account was removed or its current public name changed.
func (g *Gateway) addModelMetrics(ctx context.Context, now time.Time, models map[string]adminModelSummary) {
	if g.Ledger == nil || len(models) == 0 {
		return
	}
	type sample struct {
		costs     []int64
		total, ok int
	}
	byModel := make(map[string]*sample, len(models))
	for name := range models {
		byModel[name] = &sample{}
	}
	since := now.Add(-7 * 24 * time.Hour)
	err := g.Ledger.VisitRequestEvents(ctx, now.Add(-30*24*time.Hour), now, func(row meter.Row) {
		name, managed := strings.CutPrefix(row.Capability, "model:managed/")
		s := byModel[name]
		if !managed || s == nil || len(row.Attempts) == 0 {
			return
		}
		switch row.Status {
		case "ok", "succeeded", "failed", "error":
		default:
			return
		}
		// Unknown prices don't erase a known outcome. No attempt or an
		// indeterminate final attempt can't tell us whether a model was available.
		last := row.Attempts[len(row.Attempts)-1]
		if !row.Time.Before(since) && (last.Status == "ok" || last.Status == "error") {
			s.total++
			if eventStatus(row.Status) == "ok" {
				s.ok++
			}
		}
		if modelCostSample(row) {
			s.costs = append(s.costs, *row.Microdollars)
		}
	})
	if err != nil || ctx.Err() != nil {
		return
	}
	for name, s := range byModel {
		m := models[name]
		m.SampleCount30d = intPtr(len(s.costs))
		m.MedianCost30d = modelMedian(s.costs)
		m.AvailabilityCount7d = intPtr(s.total)
		if s.total >= minimumModelSamples {
			m.Availability7d = rateRatio(s.ok, s.total)
		}
		models[name] = m
	}
}
