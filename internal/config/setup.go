package config

import (
	"errors"
	"net/url"
)

func validateSelfhostURL(address string) error {
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))) {
		return errors.New("selfhost public URL and OIDC issuer require HTTPS, or HTTP on loopback for local use")
	}
	return nil
}

func ValidSetupURL(address string) bool { return validateSelfhostURL(address) == nil }
