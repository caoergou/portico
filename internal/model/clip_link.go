package model

import (
	"crypto/rand"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/caoergou/tollarch/internal/guardrails"
)

func isWebLink(s string) bool {
	s = strings.ToLower(s[:min(len(s), len("https://"))])
	return strings.HasPrefix(s, "http://") || s == "https://"
}

var (
	// privateDomains are never public. svc and default come from the names inside
	// a Kubernetes cluster.
	privateDomains = []string{"local", "localhost", "localdomain", "internal", "intranet", "private", "corp", "home", "lan", "svc", "default", "arpa", "test", "invalid"}
	// addressDomains turn a name such as 10.0.0.1.nip.io into its address.
	addressDomains = []string{"nip.io", "sslip.io", "xip.io", "traefik.me", "localtest.me", "lvh.me", "vcap.me"}

	publicIPv6 = netip.MustParsePrefix("2000::/3")
)

// isPublicLink reports whether every supplier could open the address s. Private
// addresses and user names say something about the caller's network. A file in
// the account of a supplier is refused, because all members share the account.
// A public name with a private address passes: only DNS could tell.
func isPublicLink(s string) bool {
	if !isWebLink(s) {
		return false
	}
	u, err := url.Parse(s)
	if err != nil || u.User != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if addr, err := netip.ParseAddr(host); err == nil {
		// What this gateway may reach itself does not matter here.
		return checkAddrExcept(addr, false, false, nil) == nil && (addr.Is4() || publicIPv6.Contains(addr))
	}
	return isPublicName(host)
}

func isPublicName(host string) bool {
	labels := strings.Split(host, ".")
	for _, label := range labels {
		// Readers turn other letters into ASCII, such as wide digits.
		if label == "" || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
			return false
		}
	}
	last := labels[len(labels)-1]
	if len(labels) == 1 || slices.Contains(privateDomains, last) || !strings.HasPrefix(last, "xn--") && strings.Trim(last, "abcdefghijklmnopqrstuvwxyz") != "" {
		return false
	}
	for _, domain := range addressDomains {
		if strings.HasSuffix("."+host, "."+domain) {
			return false
		}
	}
	return !strings.Contains(host, "generativelanguage") || !strings.HasSuffix(host, ".googleapis.com")
}

// linkFields can hold the link to a clip, or to one of its frames.
var linkFields = append([]string{"file_uri", "fileUri"}, dataFields...)

// ClipLinks are links to clips, by the mark that stands in the place of each.
type ClipLinks map[string]string

// TakeClipLinks returns a copy of body with a mark in the place of every link to
// a clip. A guardrail replaces text in a body, but a link works only as it was
// written, so it is checked by itself. A body without such a link is not copied.
func TakeClipLinks(body map[string]any) (map[string]any, ClipLinks) {
	links := ClipLinks{}
	replace := func(mark func(string) string) partVisitor {
		return func(part map[string]any, clip bool) error {
			if clip {
				replaceLinks(part, "", mark)
			}
			return nil
		}
	}
	found := false
	_ = eachBodyPart(body, replace(func(link string) string { found = true; return link }))
	if !found {
		return body, nil
	}
	out := DeepCopyBody(body)
	_ = eachBodyPart(out, replace(func(link string) string {
		mark := "clip-" + rand.Text()
		links[mark] = link
		return mark
	}))
	return out, links
}

func replaceLinks(v any, field string, mark func(string) string) any {
	switch v := v.(type) {
	case map[string]any:
		for k, item := range v {
			if next, ok := replaceLinks(item, k, mark).(string); ok && next != item {
				v[k] = next
			}
		}
	case []any:
		for i, item := range v {
			if next, ok := replaceLinks(item, field, mark).(string); ok && next != item {
				v[i] = next
			}
		}
	case string:
		if slices.Contains(linkFields, field) && isPublicLink(strings.TrimSpace(v)) {
			return mark(v)
		}
	}
	return v
}

// PutBack puts the links into their places in body. It reports false when one of
// the marks is gone.
func (l ClipLinks) PutBack(body map[string]any) bool {
	left := len(l)
	var walk func(any) any
	walk = func(v any) any {
		switch v := v.(type) {
		case map[string]any:
			for k, item := range v {
				v[k] = walk(item)
			}
		case []any:
			for i, item := range v {
				v[i] = walk(item)
			}
		case string:
			if link, ok := l[v]; ok {
				left--
				return link
			}
		}
		return v
	}
	if left > 0 {
		walk(body)
	}
	return left == 0
}

// signerParams name who signed a link. Everybody who has the link sees them.
var signerParams = []string{"X-Amz-Credential", "AWSAccessKeyId", "X-Goog-Credential", "GoogleAccessId", "OSSAccessKeyId", "x-oss-credential"}

// WithoutSigner returns link without the key ID of its signer, for the check for
// secrets. Anything else in that place stays and is checked.
func WithoutSigner(link string) string {
	at := strings.IndexByte(link, '?')
	if at < 0 {
		return link
	}
	params := strings.Split(link[at+1:], "&")
	for i, param := range params {
		name, value, _ := strings.Cut(param, "=")
		if !slices.ContainsFunc(signerParams, func(s string) bool { return strings.EqualFold(s, name) }) {
			continue
		}
		id := value
		for _, end := range []string{"/", "%2F", "%2f"} {
			id, _, _ = strings.Cut(id, end)
		}
		found := guardrails.DefaultDetector().Detect(id)
		if len(found) == 1 && found[0].Category == "AWS_ACCESS_KEY" && found[0].Start == 0 && found[0].End == len(id) {
			params[i] = name + "=" + value[len(id):]
		}
	}
	return link[:at+1] + strings.Join(params, "&")
}
