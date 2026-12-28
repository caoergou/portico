package gateway

import "time"

// longestDay is more than any day has when a clock changes, and less than two
// days have. A longer gap means that a day_start is missing.
const longestDay = 36 * time.Hour

// parseDayStarts reads when each day from from to to starts. The page knows the
// reader's time zone and its clock changes, so the gateway needs no second rule
// for them. Each time carries its offset, which gives the day its date.
func parseDayStarts(raw []string, from, to time.Time) ([]time.Time, error) {
	refused := badRequestError{hint: "Send day_start once for every day between from and to, in order, as RFC 3339 times with the reader's offset. The first one equals from.", param: "day_start"}
	if from.IsZero() || to.IsZero() {
		return nil, refused
	}
	starts := make([]time.Time, 0, len(raw))
	for _, value := range raw {
		at, err := time.Parse(time.RFC3339, value)
		if err != nil {
			return nil, refused
		}
		if len(starts) == 0 {
			if !at.Equal(from) {
				return nil, refused
			}
		} else if last := starts[len(starts)-1]; at.Sub(last) > longestDay || at.Format(dayLayout) <= last.Format(dayLayout) || !at.After(last) {
			return nil, refused
		}
		starts = append(starts, at)
	}
	if last := starts[len(starts)-1]; !last.Before(to) || to.Sub(last) > longestDay {
		return nil, refused
	}
	return starts, nil
}

// chart gives the start of every entry of the chart and the layout of its name.
// An open period has no chart. Without day_start the days are UTC days.
func (f memberUsageFilter) chart() (starts []time.Time, layout string) {
	if f.from.IsZero() || f.to.IsZero() {
		return nil, ""
	}
	first, step, layout := f.from, 24*time.Hour, dayLayout
	if f.hourly && f.to.Sub(f.from) <= 25*time.Hour {
		step, layout = time.Hour, "15:04"
		if len(f.dayStart) > 0 {
			first = f.dayStart[0]
		}
	} else if len(f.dayStart) > 0 {
		return f.dayStart, layout
	}
	for at := first; at.Before(f.to); at = at.Add(step) {
		starts = append(starts, at)
	}
	return starts, layout
}
