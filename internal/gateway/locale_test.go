package gateway

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestServerLocalesMatchPortalRegistry(t *testing.T) {
	data, err := os.ReadFile("../../web/src/i18n/index.ts")
	if err != nil {
		t.Fatal(err)
	}
	// Compare the ordered keys of the actual registry, including shorthand
	// entries (en) and BCP 47 tags with explicit bindings ("zh-CN": zhCN).
	list := regexp.MustCompile(`(?s)export const LOCALES[^=]*=\s*\{([^}]*)\}`).FindSubmatch(data)
	if list == nil {
		t.Fatal("web locale registry not found")
	}
	var portalLocales []string
	for field := range strings.SplitSeq(string(list[1]), ",") {
		name, _, _ := strings.Cut(field, ":")
		if code := strings.Trim(strings.TrimSpace(name), `"'`); code != "" {
			portalLocales = append(portalLocales, code)
		}
	}
	if !slices.Equal([]string(serverLocales), portalLocales) {
		t.Fatalf("server locales = %q, portal locales = %q", serverLocales, portalLocales)
	}
}

func TestServerLocaleNegotiation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		header string
		want   string
	}{
		{"missing", "", "en"},
		{"unknown", "qaa", "en"},
		{"exact", "zh-CN", "zh-CN"},
		{"simplified script", "zh-Hans", "zh-CN"},
		{"primary language", "zh", "zh-CN"},
		{"regional English", "en-GB", "en"},
		{"traditional Chinese regional tag", "zh-TW", "zh-CN"},
		{"case insensitive", "ZH-hANS", "zh-CN"},
		{"quality order", "fr, zh-CN;q=0.8, en;q=0.9", "en"},
		{"Chinese quality order", "en;q=0.2, zh-Hans;q=0.9", "zh-CN"},
		{"zero quality", "zh;q=0", "en"},
		{"unknown higher quality", "qaa;q=1, zh;q=0.5", "zh-CN"},
		{"wildcard", "*", "en"},
		{"invalid quality", "zh;q=invalid, en;q=0.5", "en"},
		{"NaN quality", "zh;q=NaN", "en"},
		{"out of range quality", "zh;q=1.1, en;q=0.5", "en"},
		{"first tie wins", "zh;q=0.8, en;q=0.8", "zh-CN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := negotiateServerLocale(tc.header); got != tc.want {
				t.Fatalf("negotiateServerLocale(%q) = %q, want %q", tc.header, got, tc.want)
			}
		})
	}
}

func TestPseudoServerLocaleFallsBackToEnglish(t *testing.T) {
	registry := serverLocaleRegistry{"en", "zh-CN", "x-pseudo"}
	locale := registry.negotiate("x-pseudo")
	if locale != "x-pseudo" {
		t.Fatalf("pseudo locale negotiated as %q", locale)
	}
	translations := errorTranslations{
		"en":    {message: "English message.", next: "English next step."},
		"zh-CN": {message: "中文提示。", next: "中文下一步。"},
	}
	want := translations[serverFallbackLocale]
	if got := localized(translations, locale); got != want {
		t.Fatalf("missing pseudo-locale copy = %+v, want English %+v", got, want)
	}
}

func TestProductionPseudoServerLocaleFallsBackToEnglish(t *testing.T) {
	original := serverLocales
	serverLocales = serverLocaleRegistry{"en", "zh-CN", "x-pseudo"}
	t.Cleanup(func() { serverLocales = original })

	if got := negotiateServerLocale("x-pseudo"); got != "x-pseudo" {
		t.Fatalf("production pseudo locale negotiated as %q", got)
	}
	handler := logRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeActionableError(w, http.StatusUnauthorized, "unauthenticated", "authentication_error", false, nil)
	}))
	request := httptest.NewRequest(http.MethodGet, "/portal/api/test", nil)
	request.Header.Set("Accept-Language", "x-pseudo")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	body := readActionable(t, response, http.StatusUnauthorized, "unauthenticated")
	english := errorCatalog["unauthenticated"][serverFallbackLocale]
	if want := english.message + " " + english.next; body["message"] != want {
		t.Fatalf("pseudo-locale response = %q, want English %q", body["message"], want)
	}
}

func TestServerErrorCopyHasEveryLocale(t *testing.T) {
	checkServerLocaleKeys(t, "consoleInvalidRequest", consoleInvalidRequest)
	for code, translations := range errorCatalog {
		checkServerLocaleKeys(t, "errorCatalog/"+code, translations)
	}
	for name, translations := range map[string]errorTranslations{
		"toolUnreachable": toolUnreachable, "toolNotOpened": toolNotOpened, "toolUnanswered": toolUnanswered, "toolRefused": toolRefused, "toolNotCompleted": toolNotCompleted,
		"searchInvalidInput": searchInvalidInput, "searchUnpriced": searchUnpriced,
	} {
		checkServerLocaleKeys(t, name, translations)
	}
	for hint, translations := range requestHints {
		checkServerLocaleKeys(t, "requestHints/"+hint.Error(), translations)
	}
	for name, item := range unsupportedTranslationItems {
		checkServerLocaleKeys(t, "unsupportedTranslationItems/"+name, item.names)
	}
	for name, translations := range map[string]map[string]string{
		"missingExchangeRateMessages":   missingExchangeRateMessages,
		"rateLimitedRecoveryMessages":   rateLimitedRecoveryMessages,
		"unsupportedTranslationFormats": unsupportedTranslationFormats,
		"errorMessageSeparators":        errorMessageSeparators,
		"budgetMessageFormats":          budgetMessageFormats,
	} {
		checkServerLocaleKeys(t, name, translations)
	}
	for name, translations := range map[string]map[string]map[string]string{
		"budgetLayerNames":  budgetLayerNames,
		"budgetPeriodNames": budgetPeriodNames,
	} {
		checkServerLocaleKeys(t, name, translations)
	}
}

func checkServerLocaleKeys[T any](t *testing.T, name string, table map[string]T) {
	t.Helper()
	if len(table) != len(serverLocales) {
		t.Errorf("%s has %d locales, want %d", name, len(table), len(serverLocales))
	}
	for _, locale := range serverLocales {
		if _, ok := table[locale]; !ok {
			t.Errorf("%s is missing locale %q", name, locale)
		}
	}
	for locale := range table {
		if !slices.Contains(serverLocales, locale) {
			t.Errorf("%s has unregistered locale %q", name, locale)
		}
	}
}
