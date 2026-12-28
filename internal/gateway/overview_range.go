package gateway

import (
	"net/url"
	"time"
)

// The overview page and the flow map answer one question: what happened between
// two calendar days. Both read the same inclusive range of UTC days and the
// same buckets, so one parser and one bucket rule serve both (INV-13).

const (
	dayLayout = "2006-01-02"
	// A range longer than this is bucketed by week; a daily chart cannot hold it.
	overviewDailyDays = 60
	// The fixed trend the overview drew before it took a range. A caller without
	// from and to still gets exactly that, so the classic portal does not change.
	overviewClassicTrendDays = 14
)

// dayRange is an inclusive run of UTC calendar days: From is midnight of the
// first day and To is midnight of the day after the last one.
type dayRange struct {
	From time.Time
	To   time.Time
	Days int
	// asked records whether the caller named the range. Without from and to the
	// aggregates stay on the month to date and the trend keeps its fixed window.
	asked bool
}

// parseDayRange reads from and to as YYYY-MM-DD. The two must come together and
// from must not be after to. Without them the range is the current UTC month up
// to today, which is what the overview has always reported.
func parseDayRange(q url.Values, now time.Time) (dayRange, bool) {
	rawFrom, rawTo := q.Get("from"), q.Get("to")
	if rawFrom == "" && rawTo == "" {
		today := now.UTC().Truncate(24 * time.Hour)
		return newDayRange(time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC), today), true
	}
	from, errFrom := time.Parse(dayLayout, rawFrom)
	to, errTo := time.Parse(dayLayout, rawTo)
	if errFrom != nil || errTo != nil || to.Before(from) {
		return dayRange{}, false
	}
	span := newDayRange(from, to)
	span.asked = true
	return span, span.fits()
}

func newDayRange(from, to time.Time) dayRange {
	// Sub saturates after 292 years; day counts stay small in practice. A day in
	// the reader's zone can have 23 or 25 hours, so the count is rounded.
	days := int(to.Sub(from).Round(24*time.Hour)/(24*time.Hour)) + 1
	if days < 1 {
		days = 1
	}
	return dayRange{From: from, To: to.AddDate(0, 0, 1), Days: days}
}

// newExactRange is a range between two exact times, the second excluded, for days
// in the reader's own zone. It has the bound of the ranges of UTC days.
func newExactRange(from, to time.Time) (dayRange, bool) {
	if from.IsZero() || !from.Before(to) {
		return dayRange{}, false
	}
	span := newDayRange(from, to.AddDate(0, 0, -1))
	span.asked = true
	return span, span.fits()
}

// fits refuses a range that reaches past five calendar years, the bound
// docs/api.md states. Counting days would let a leap-heavy span slip through.
func (r dayRange) fits() bool {
	return !r.To.AddDate(0, 0, -1).After(r.From.AddDate(5, 0, 0))
}

func (r dayRange) weekly() bool { return r.Days > overviewDailyDays }

// bucketName tells the page how to label the trend: the frontend displays the
// bucket the backend chose (INV-14).
func (r dayRange) bucketName() string {
	if r.weekly() {
		return "week"
	}
	return "day"
}

// bucketStart is the first day of the bucket a time falls in: the day itself,
// or the Monday of its week once the range is too long for daily buckets.
func (r dayRange) bucketStart(t time.Time) time.Time {
	day := t.UTC().Truncate(24 * time.Hour)
	if !r.weekly() {
		return day
	}
	return day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7))
}

// buckets lists every bucket start the range covers, oldest first. A bucket may
// start before From when the range begins mid-week; rows outside the range
// never reach it.
func (r dayRange) buckets() []time.Time {
	step := 1
	if r.weekly() {
		step = 7
	}
	var out []time.Time
	for b := r.bucketStart(r.From); b.Before(r.To); b = b.AddDate(0, 0, step) {
		out = append(out, b)
	}
	return out
}

// trendBuckets lists the buckets the trend draws: the range's own buckets when
// the caller asked for a range, and the classic fixed window when it did not.
func (r dayRange) trendBuckets() []time.Time {
	if r.asked {
		return r.buckets()
	}
	out := make([]time.Time, 0, overviewClassicTrendDays)
	for b := r.To.AddDate(0, 0, -overviewClassicTrendDays); b.Before(r.To); b = b.AddDate(0, 0, 1) {
		out = append(out, b)
	}
	return out
}

// scanFrom is the oldest instant a reader has to visit: the start of the range,
// or the start of the classic trend when that reaches further back.
func (r dayRange) scanFrom() time.Time {
	if r.asked {
		// The first Monday labels a partial week and may precede the requested range.
		return r.From
	}
	from := r.From
	if buckets := r.trendBuckets(); len(buckets) > 0 && buckets[0].Before(from) {
		from = buckets[0]
	}
	return from
}

// fromDay and toDay are the inclusive bounds as the page writes them back.
func (r dayRange) fromDay() string { return r.From.Format(dayLayout) }

func (r dayRange) toDay() string { return r.To.AddDate(0, 0, -1).Format(dayLayout) }
