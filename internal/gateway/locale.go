package gateway

import (
	"strconv"
	"strings"
)

const serverFallbackLocale = "en"

type serverLocaleRegistry []string

var serverLocales = serverLocaleRegistry{"en", "zh-CN"}

func localized[T any](table map[string]T, locale string) T {
	if value, ok := table[locale]; ok {
		return value
	}
	return table[serverFallbackLocale]
}

func negotiateServerLocale(header string) string {
	return serverLocales.negotiate(header)
}

func (registry serverLocaleRegistry) negotiate(header string) string {
	best, bestQuality := serverFallbackLocale, 0.0
	for _, entry := range strings.Split(header, ",") {
		parts := strings.Split(entry, ";")
		tag := strings.TrimSpace(parts[0])
		if tag == "" {
			continue
		}
		quality, valid := 1.0, true
		for _, parameter := range parts[1:] {
			key, value, ok := strings.Cut(strings.TrimSpace(parameter), "=")
			if !ok || !strings.EqualFold(strings.TrimSpace(key), "q") {
				continue
			}
			parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
			if err != nil || !(parsed >= 0 && parsed <= 1) {
				valid = false
				break
			}
			quality = parsed
		}
		if !valid || quality <= bestQuality {
			continue
		}
		locale, ok := registry.match(tag)
		if !ok {
			continue
		}
		best, bestQuality = locale, quality
	}
	return best
}

func (registry serverLocaleRegistry) match(tag string) (string, bool) {
	tag = strings.ToLower(strings.TrimSpace(tag))
	if tag == "*" {
		return serverFallbackLocale, true
	}
	for _, locale := range registry {
		if strings.ToLower(locale) == tag {
			return locale, true
		}
	}
	primary, _, _ := strings.Cut(tag, "-")
	for _, locale := range registry {
		language, _, _ := strings.Cut(strings.ToLower(locale), "-")
		if language == primary {
			return locale, true
		}
	}
	return "", false
}
