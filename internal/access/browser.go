package access

import "regexp"

type namedPattern struct {
	name string
	ua   *regexp.Regexp
}

// Browsers and systems are searched in order: most browsers also name the ones
// they are compatible with, and Android names Linux.
var (
	knownBrowsers = []namedPattern{
		{"Edge", regexp.MustCompile(`\bEdg(?:e|A|iOS)?/\d`)},
		{"Opera", regexp.MustCompile(`\bOPR/\d`)},
		{"Samsung Internet", regexp.MustCompile(`\bSamsungBrowser/\d`)},
		{"Firefox", regexp.MustCompile(`\b(?:Firefox|FxiOS)/\d`)},
		{"Chrome", regexp.MustCompile(`\b(?:Chrome|CriOS)/\d`)},
		{"Safari", regexp.MustCompile(`\bVersion/\d.*\bSafari/\d`)},
	}
	knownSystems = []namedPattern{
		{"iPhone", regexp.MustCompile(`\(iPhone\b`)},
		{"iPad", regexp.MustCompile(`\(iPad\b`)},
		{"Android", regexp.MustCompile(`\bAndroid\b`)},
		{"Windows", regexp.MustCompile(`\bWindows NT\b`)},
		{"macOS", regexp.MustCompile(`\bMacintosh\b`)},
		{"ChromeOS", regexp.MustCompile(`\bCrOS\b`)},
		{"Linux", regexp.MustCompile(`\bLinux\b`)},
	}
)

// maxBrowserUA is far above what browsers send. A longer header names nothing.
const maxBrowserUA = 1024

// IdentifyBrowser names the browser and the system of a User-Agent from fixed
// lists, or leaves them empty. The header itself is never kept.
func IdentifyBrowser(userAgent string) (browser, system string) {
	if len(userAgent) > maxBrowserUA {
		return "", ""
	}
	find := func(known []namedPattern) string {
		for _, k := range known {
			if k.ua.MatchString(userAgent) {
				return k.name
			}
		}
		return ""
	}
	return find(knownBrowsers), find(knownSystems)
}
