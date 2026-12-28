package extension

import (
	"bytes"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"time"
)

// The package is the signed artifact. Each entry is reviewed and installed
// independently. A signature never supplies a host implementation.
const (
	ProviderKind        = "provider"
	SubscriptionSubtype = "subscription"
	UsageRead           = "usage.read"
)

type Manifest struct {
	Schema    int     `json:"schema"`
	ID        string  `json:"id"`
	Publisher string  `json:"publisher"`
	Version   string  `json:"version"`
	Entries   []Entry `json:"entries"`
}

type Entry struct {
	ID           string                `json:"id"`
	Kind         string                `json:"kind"`
	Subtype      string                `json:"subtype"`
	Contract     int                   `json:"contract"`
	Name         string                `json:"name"`
	Aliases      []string              `json:"aliases,omitempty"`
	Terms        string                `json:"terms"`
	Reviewed     string                `json:"reviewed"`
	Vendor       string                `json:"vendor"`
	Product      string                `json:"product"`
	Regions      []string              `json:"regions"`
	Capabilities map[string]Capability `json:"capabilities"`
}

type Capability struct {
	Driver string `json:"driver"`
	Source string `json:"source,omitempty"`
	Preset string `json:"preset,omitempty"`
}

// A dot cannot occur in either slug. Administrative writes also check the
// origin against the trusted public key and the digest against the package.
func ValidReference(s string) bool {
	pkg, entry, found := strings.Cut(s, ".")
	return found && ValidID(pkg) && ValidID(entry)
}

type Offer struct {
	Entry
	Preset    *HostPreset `json:"host_preset,omitempty"`
	ID        string      `json:"id"`
	Package   string      `json:"package"`
	EntryID   string      `json:"entry_id"`
	Origin    string      `json:"origin"`
	Publisher string      `json:"publisher"`
	Version   string      `json:"version"`
	Digest    string      `json:"digest"`
}

func (m Manifest) valid() bool {
	if m.Schema != 2 || !ValidID(m.ID) || !label(m.Publisher) || !version.MatchString(m.Version) || len(m.Entries) < 1 || len(m.Entries) > 32 {
		return false
	}
	ids := make(map[string]bool, len(m.Entries))
	for _, e := range m.Entries {
		if !ValidID(e.ID) || ids[e.ID] || !label(e.Name) || len(e.Aliases) > 16 || slices.ContainsFunc(e.Aliases, func(s string) bool { return !label(s) }) {
			return false
		}
		ids[e.ID] = true
		switch e.Kind {
		case ProviderKind:
			if !e.validProvider() {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (e Entry) validProvider() bool {
	if e.Contract != 1 || e.Subtype != SubscriptionSubtype || !ValidID(e.Vendor) || !ValidID(e.Product) || len(e.Regions) < 1 || len(e.Regions) > 16 {
		return false
	}
	for i, region := range e.Regions {
		if !ValidID(region) || slices.Contains(e.Regions[:i], region) || region == "standalone" && len(e.Regions) != 1 {
			return false
		}
	}
	u, err := url.Parse(e.Terms)
	if err != nil || len(e.Terms) > 512 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if _, err := time.Parse(time.DateOnly, e.Reviewed); err != nil {
		return false
	}
	if _, ok := e.Capabilities[Inference]; ok {
		_, valid := e.HostPreset()
		return valid
	}
	read := e.Capabilities[UsageRead]
	return len(e.Capabilities) == 1 && read.Driver == "local-report-v1" && read.Preset == "" && (read.Source == "api" || read.Source == "export")
}

// encoding/json matches struct fields case-insensitively and merges repeated
// objects. A package has to mean the same thing to the signer and to the host.
func canonicalFields(raw []byte) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	var value func(int) bool
	value = func(depth int) bool {
		if depth > 8 {
			return false
		}
		first, err := d.Token()
		if err != nil {
			return false
		}
		switch first {
		case json.Delim('{'):
			seen := map[string]bool{}
			for d.More() {
				field, err := d.Token()
				key, ok := field.(string)
				if err != nil || !ok || seen[key] || key != strings.ToLower(key) {
					return false
				}
				seen[key] = true
				if !value(depth + 1) {
					return false
				}
			}
		case json.Delim('['):
			for d.More() {
				if !value(depth + 1) {
					return false
				}
			}
		default:
			return first != nil
		}
		_, err = d.Token()
		return err == nil
	}
	return value(0)
}
