package provider

import (
	"net/http"

	"github.com/caoergou/tollarch/internal/manifest"
)

// credentialHeader turns a stored credential into the header(s) that a supplier's
// official endpoints expect, whatever the API format is. A supplier declares it
// in its own file.
type credentialHeader interface {
	set(req *http.Request, key string, channel *manifest.Manifest, do Transport) error
}

type bearerCredential struct{}

func (bearerCredential) set(req *http.Request, key string, _ *manifest.Manifest, _ Transport) error {
	req.Header.Set("Authorization", "Bearer "+key)
	return nil
}

// SetAPIKey writes the key of an OpenAI-style request in the header that the
// destination expects.
func SetAPIKey(req *http.Request, key string) {
	if supplier := supplierAt(req.URL.String()); supplier != nil && supplier.keyHeader != "" {
		req.Header.Set(supplier.keyHeader, key)
		return
	}
	req.Header.Set("Authorization", "Bearer "+key)
}

// ResolveCredential replaces the key header when the destination is an official
// inference or catalog endpoint whose supplier needs its own credential rule.
// Other requests keep their headers. On error the request must not be sent.
func ResolveCredential(req *http.Request, key string, channel *manifest.Manifest, do Transport) error {
	if req == nil || req.URL == nil {
		return nil
	}
	supplier := credentialSupplierAt(req.URL.String())
	if supplier == nil || supplier.credential == nil {
		return nil
	}
	return supplier.credential.set(req, key, channel, do)
}

func credentialSupplierAt(rawURL string) *Definition {
	if supplier := supplierAt(rawURL); supplier != nil {
		return supplier
	}
	host, ok := parseHTTPSOriginHost(rawURL)
	if !ok {
		return nil
	}
	for i := range definitions {
		vendor := &definitions[i]
		if vendor.credential == nil {
			continue
		}
		if matchesRegisteredHost(vendor.CatalogURL, host) {
			return vendor
		}
		for _, region := range vendor.Regions {
			if matchesRegisteredHost(region.catalogURL, host) {
				return vendor
			}
		}
	}
	return nil
}
