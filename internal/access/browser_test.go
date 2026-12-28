package access

import (
	"strings"
	"testing"
)

func TestIdentifyBrowser(t *testing.T) {
	const webkit = "AppleWebKit/537.36 (KHTML, like Gecko) "
	for _, tc := range []struct{ ua, browser, system string }{
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) " + webkit + "Chrome/143.0.0.0 Safari/537.36", "Chrome", "Windows"},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) " + webkit + "Chrome/143.0.0.0 Safari/537.36 Edg/143.0.0.0", "Edge", "Windows"},
		{"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) " + webkit + "Chrome/143.0.0.0 Safari/537.36 OPR/120.0", "Opera", "macOS"},
		{"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/19.1 Safari/605.1.15", "Safari", "macOS"},
		{"Mozilla/5.0 (iPhone; CPU iPhone OS 19_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/19.1 Mobile/15E148 Safari/604.1", "Safari", "iPhone"},
		{"Mozilla/5.0 (iPhone; CPU iPhone OS 19_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/143.0 Mobile/15E148 Safari/604.1", "Chrome", "iPhone"},
		{"Mozilla/5.0 (iPad; CPU OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) FxiOS/146.0 Mobile/15E148 Safari/605.1.15", "Firefox", "iPad"},
		{"Mozilla/5.0 (Linux; Android 16; Pixel 10) " + webkit + "Chrome/143.0.0.0 Mobile Safari/537.36", "Chrome", "Android"},
		{"Mozilla/5.0 (Linux; Android 16; SM-S931B) " + webkit + "SamsungBrowser/29.0 Chrome/136.0.0.0 Mobile Safari/537.36", "Samsung Internet", "Android"},
		{"Mozilla/5.0 (X11; Linux x86_64; rv:146.0) Gecko/20100101 Firefox/146.0", "Firefox", "Linux"},
		{"Mozilla/5.0 (X11; CrOS x86_64 14541.0.0) " + webkit + "Chrome/143.0.0.0 Safari/537.36", "Chrome", "ChromeOS"},
		// A browser nobody knows still says what it runs on.
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) Something/9.9", "", "Windows"},
		{"", "", ""},
		{"curl/8.5.0", "", ""},
		{`<img src=x onerror=alert(1)> Chrome/<script>`, "", ""},
		{strings.Repeat("a", maxBrowserUA) + " (Windows NT 10.0) Chrome/143.0", "", ""},
	} {
		if browser, system := IdentifyBrowser(tc.ua); browser != tc.browser || system != tc.system {
			t.Errorf("%.80q = %q on %q, want %q on %q", tc.ua, browser, system, tc.browser, tc.system)
		}
	}
}
