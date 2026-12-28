package gateway

import (
	"encoding/json"
	"log/slog"
	"regexp"
	"slices"
)

// The database can hold values that a later release stored, such as a feature
// test or an input kind that this one does not know. After a rollback the
// gateway starts without them, says so once, and keeps them in every write, so
// that the later release finds them again. A value that no release would store
// is damaged and still stops the load.

var laterName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,39}$`)

// readInputs splits a stored policy into what applies here and what a later
// release added. An empty policy accepts every input, so leaving out unknown
// kinds must not empty it: text is what every route accepts.
func readInputs(stored []string) (known, later []string) {
	for _, kind := range stored {
		if !slices.Contains(inputKinds, kind) && laterName.MatchString(kind) {
			later = append(later, kind)
		} else {
			known = append(known, kind)
		}
	}
	if len(later) > 0 && !slices.Contains(known, "text") {
		known = append([]string{"text"}, known...)
	}
	return known, later
}

// storedInputs is the policy as it is written. A route without a policy accepts
// everything, also what a later release knows.
func (d Deployment) storedInputs() []string {
	if d.InputModalities == nil {
		return nil
	}
	return slices.Concat(d.InputModalities, d.laterInputs)
}

// laterValue names what this release does not know about a stored test.
func (p savedFeatureProbe) laterValue() string {
	for _, v := range []struct {
		value string
		known bool
	}{
		{p.Feature, slices.Contains(probeFeatures, p.Feature)},
		{p.Protocol, supportsChannelProtocol(p.Protocol)},
		{p.Status, slices.Contains(probeStatuses, p.Status)},
	} {
		if !v.known && laterName.MatchString(v.value) {
			return v.value
		}
	}
	return ""
}

func (p savedFeatureProbe) MarshalJSON() ([]byte, error) {
	if p.later != nil {
		return p.later, nil
	}
	return json.Marshal(struct {
		featureProbeResult
		ConfigHash string `json:"config_hash"`
	}{p.featureProbeResult, p.ConfigHash})
}

type laterValue struct{ setting, value string }

// laterValues lists the routes that hold each unknown value.
type laterValues map[laterValue][]string

func (l laterValues) add(route, setting, value string) {
	key := laterValue{setting, value}
	if !slices.Contains(l[key], route) {
		l[key] = append(l[key], route)
	}
}

// logLater writes one line per value while the process runs, whatever the
// number of routes and reloads. The names match laterName, so they hold no secret.
func (s *channelStore) logLater(found laterValues) {
	for key, routes := range found {
		if s.laterLogged[key] {
			continue
		}
		if s.laterLogged == nil {
			s.laterLogged = map[laterValue]bool{}
		}
		s.laterLogged[key] = true
		slices.Sort(routes)
		slog.Warn("ignored a stored value that this version does not know; it stays in the database",
			"setting", key.setting, "value", key.value, "routes", routes)
	}
}
