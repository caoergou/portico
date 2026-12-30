package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/category"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/quota"
)

func TestFailureCauseNamesTheRealReason(t *testing.T) {
	for _, tc := range []struct {
		status, text string
		sent         bool
		cause        string
		member       string
	}{
		{"error", model.ErrRequestTranslation.Error(), false, causeFormat, "unsupported_format"},
		{"error", fmt.Sprintf("%v: unsupported_feature", model.ErrRequestTranslation), false, causeFormat, "unsupported_format"},
		{"error", errChannelInput.Error(), false, causeInput, "unsupported_input"},
		{"error", model.ErrIRVideoInputDisabled.Error(), false, causeVideoOff, "video_input_disabled"},
		{"error", model.ErrIRVideoAddress.Error(), false, causeVideoLink, "video_link_unsupported"},
		{"error", model.ErrIRVideoType.Error(), false, causeVideoType, "video_type_unsupported"},
		{"error", model.ErrIRVideoTooLarge.Error(), false, causeVideoSize, "video_too_large"},
		{"error", errSessionPinRequired.Error(), false, causeHistory, "history_unavailable"},
		{"denied", access.ErrNotEntitled.Error(), false, causeAccess, "not_entitled"},
		{"denied", fmt.Sprintf("%v: team limit", access.ErrBudget), false, causeLimit, "budget_exceeded"},
		{"error", "dept_pool_exceeded", false, causeLimit, "budget_exceeded"},
		{"denied", quota.CheckPaused([]quota.Limit{{}}).Error(), false, causeSpendingPaused, "spending_paused"},
		{"denied", quota.ErrUnpriced.Error(), false, causePrice, "unpriced_model"},
		{"denied", quota.ErrNoBound.Error(), false, causeBound, ""},
		{"denied", quota.ErrMissingExchangeRate.Error(), false, causeRate, ""},
		{"denied", pauseCode, false, causePaused, pauseCode},
		{"error", quota.ErrReservationReleased.Error(), true, causeReleased, ""},
		{"error", secretDetected, false, causePolicy, "policy_blocked"},
		{"error", fmt.Sprintf("%v: no available channel", category.ErrNoVendor), false, causeNoRoute, "temporarily_unavailable"},
		{"error", "unopenable_credential", false, causeCredential, ""},
		{"error", "something new", false, causeUnknown, ""},
		{"error", errModelFailure.Error(), true, causeProvider, "provider_failed"},
		// The provider's own quota is not the member's limit.
		{"error", "insufficient_quota: the account has no quota left", true, causeProvider, "provider_failed"},
		// A second attempt can still be refused by the member's limit.
		{"error", access.ErrBudget.Error(), true, causeLimit, "budget_exceeded"},
		{"unknown", model.ErrAcceptanceUnknown.Error(), true, causeUncertain, "outcome_unknown"},
		{"ok", "", true, "", ""},
		{"pending", "", true, "", ""},
	} {
		if got := failureCause(tc.status, tc.text, tc.sent); got != tc.cause {
			t.Errorf("%s %q sent=%v: cause %q, want %q", tc.status, tc.text, tc.sent, got, tc.cause)
		}
		if got := memberReason(tc.status, tc.text, tc.sent); got != tc.member {
			t.Errorf("%s %q sent=%v: member reason %q, want %q", tc.status, tc.text, tc.sent, got, tc.member)
		}
	}
}

// 供应商说请求本身不被接受时，不让成员「稍后重试」。
func TestMemberReasonForARequestTheProviderRefused(t *testing.T) {
	for _, tc := range []struct {
		name  string
		codes []int
		class string
		want  string
	}{
		{"bad request", []int{400}, "", "request_refused"},
		{"unprocessable", []int{422}, "", "request_refused"},
		{"server error", []int{500}, "", "provider_failed"},
		{"only the last provider counts", []int{400, 503}, "", "provider_failed"},
		{"a known reason stays", []int{400}, "context_too_long", "context_too_long"},
	} {
		row := meter.Row{Status: "error", Error: errModelFailure.Error()}
		for _, code := range tc.codes {
			row.Attempts = append(row.Attempts, meter.Attempt{HTTPStatus: code, FailureClass: tc.class})
		}
		if got := memberReasonForRow(row); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestSearchRefusalAfterOverload(t *testing.T) {
	for _, tc := range []struct {
		first, last   int
		cause, reason string
	}{
		{503, 400, causeProvider, "request_refused"},
		{503, 422, causeProvider, "request_refused"},
		{400, 503, causeOverloaded, "provider_failed"},
		{422, 503, causeOverloaded, "provider_failed"},
	} {
		t.Run(fmt.Sprintf("%d then %d", tc.first, tc.last), func(t *testing.T) {
			e := limitsFixture(t)
			key, _ := cappedKey(t, e, "bob", "search", 20000)
			exa := searchServer(t, e, nil)
			tavily := *exa
			tavily.ID, tavily.Upstream.URL, tavily.ProxyProfile = "tavily", "https://tavily.example/search", "direct"
			tavily.Priority = exa.Priority + 1
			refusal := tc.last
			if tc.last == 503 {
				exa.Priority, tavily.Priority = tavily.Priority, exa.Priority
				refusal = tc.first
			}
			exaServer(t, exa, func(w http.ResponseWriter, r *http.Request) {
				if r.Host == "tavily.example" {
					w.WriteHeader(refusal)
					fmt.Fprint(w, `{"error":"refused"}`)
					return
				}
				exaOverloaded(w, r)
			})
			e.g.SetPlugins(append(slices.Clone(e.g.Plugins()), &tavily))

			w := limitsResponse(e, http.MethodPost, "/v1/search", "", key, searchBody)
			id := w.Header().Get("X-Tollarch-Request-Id")
			if w.Code < 400 || id == "" {
				t.Fatalf("expected a search failure with a request ID, got HTTP %d, ID %q", w.Code, id)
			}
			row := readSingleAuditedRow(t, e, id)
			if len(row.Attempts) != 2 || row.Attempts[0].HTTPStatus != tc.first || row.Attempts[1].HTTPStatus != tc.last {
				t.Fatalf("unexpected search attempts: %+v", row.Attempts)
			}
			if row.Cause != tc.cause {
				t.Errorf("audit cause %q, want %q", row.Cause, tc.cause)
			}
			raw := limitsRequest(t, e, http.MethodGet, "/portal/api/usage?request_id="+id, "bob", "", "", http.StatusOK).Body
			var usage struct{ Recent []memberUsageRow }
			if err := json.Unmarshal(raw.Bytes(), &usage); err != nil || len(usage.Recent) != 1 || usage.Recent[0].RequestID != id {
				t.Fatalf("usage for %s: %v %s", id, err, raw)
			}
			if got := usage.Recent[0].Reason; got != tc.reason {
				t.Errorf("member reason %q, want %q", got, tc.reason)
			}
		})
	}
}

func TestSearchRefusalKeepsMoreSpecificCauses(t *testing.T) {
	for _, tc := range []struct {
		name          string
		last          meter.Attempt
		cause, reason string
	}{
		{"context", meter.Attempt{HTTPStatus: 400, FailureClass: "context_too_long"}, causeContextTooLong, "context_too_long"},
		{"content", meter.Attempt{HTTPStatus: 422, FailureClass: "content_refused"}, causeContentRefused, "content_refused"},
		{"key", meter.Attempt{HTTPStatus: 400, FailureClass: "key_invalid"}, causeKeyInvalid, "provider_failed"},
		{"reading", meter.Attempt{HTTPStatus: 422, FailureStage: model.StageReading}, causeUncertain, "outcome_unknown"},
		{"canceled", meter.Attempt{HTTPStatus: 400, EndedBy: meter.EndedByClient}, causeCanceled, "canceled"},
	} {
		row := meter.Row{Capability: access.WebSearch, Status: "error", Attempts: []meter.Attempt{
			{HTTPStatus: 503, FailureClass: "overloaded"}, tc.last,
		}}
		if cause, reason := rowCause(row), memberReasonForRow(row); cause != tc.cause || reason != tc.reason {
			t.Errorf("%s: got %q/%q, want %q/%q", tc.name, cause, reason, tc.cause, tc.reason)
		}
	}
}

func TestSearchRefusalDoesNotChangeOtherFailures(t *testing.T) {
	for _, tc := range []struct {
		capability string
		status     int
	}{
		{access.WebSearch, 401},
		{access.WebSearch, 429},
		{"model:pool", 400},
	} {
		row := meter.Row{Capability: tc.capability, Status: "error", Attempts: []meter.Attempt{
			{HTTPStatus: 503, FailureClass: "overloaded"}, {HTTPStatus: tc.status},
		}}
		if cause, reason := rowCause(row), memberReasonForRow(row); cause != causeOverloaded || reason != "provider_failed" {
			t.Errorf("%s after 503 then %d: got %q/%q", tc.capability, tc.status, cause, reason)
		}
	}
}

// One failed conversion, read from the three places that explain it.
func TestConversionFailureReadsTheSameEverywhere(t *testing.T) {
	e := limitsFixture(t)
	const id = "0123456789abcdef"
	if err := e.g.Ledger.Record(meter.Row{Time: time.Now().UTC().Add(-time.Minute), RequestID: id, User: "bob", Capability: "model:pool", RequestedModel: "pool",
		Status: "error", Error: model.ErrRequestTranslation.Error()}); err != nil {
		t.Fatal(err)
	}
	read := func(path, user string, into any) {
		t.Helper()
		if w := limitsResponse(e, http.MethodGet, path, user, "", ""); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), into) != nil {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	var flows struct {
		Flows []flowRow `json:"flows"`
	}
	read("/admin/api/stats/flows?window=24h", "alice", &flows)
	if len(flows.Flows) != 1 || flows.Flows[0].Outcome != "unsent" || flows.Flows[0].Cause != causeFormat {
		t.Fatalf("overview: %+v", flows.Flows)
	}
	var audit struct {
		Rows []auditedRow `json:"rows"`
	}
	read("/admin/api/audit?request_id="+id, "alice", &audit)
	if len(audit.Rows) != 1 || audit.Rows[0].Cause != causeFormat || audit.Rows[0].RequestID != id {
		t.Fatalf("request record: %+v", audit.Rows)
	}
	var usage struct {
		Recent []map[string]any `json:"recent"`
	}
	read("/portal/api/usage", "bob", &usage)
	if len(usage.Recent) != 1 || usage.Recent[0]["reason"] != "unsupported_format" || usage.Recent[0]["error"] != nil || usage.Recent[0]["cause"] != nil {
		t.Fatalf("member usage: %+v", usage.Recent)
	}
}

func TestEveryFailureCauseIsExplained(t *testing.T) {
	raw, err := os.ReadFile("../../web/src/i18n/causes.ts")
	if err != nil {
		t.Fatal(err)
	}
	english, chinese, ok := strings.Cut(string(raw), "export const zhCN")
	if !ok {
		t.Fatal("causes.ts has no Chinese section")
	}
	keys := map[string]bool{
		"cause." + causeCredential: true, "cause." + causeUnknown: true, "cause." + causeProvider: true, "cause." + causeUncertain: true,
		"cause." + causeBalanceExhausted: true, "cause." + causeKeyInvalid: true, "cause." + causeModelNotFound: true,
		"cause." + causeRegionRefused: true, "cause." + causeOverloaded: true, "cause." + causeRateLimited: true,
		"cause." + causeContextTooLong: true, "cause." + causeContentRefused: true,
	}
	for _, f := range failureTexts {
		keys["cause."+f.cause] = true
	}
	for _, f := range refusalWords {
		keys["cause."+f.cause] = true
	}
	for _, reason := range memberReasons {
		keys["reason."+reason], keys["reason.short."+reason] = true, true
	}
	for key := range keys {
		if cause, ok := strings.CutPrefix(key, "cause."); ok && !strings.HasPrefix(cause, "short.") && !strings.Contains(english, `"cause.short.`+cause+`":`) {
			t.Errorf("%s has no short name", key)
		}
		for language, text := range map[string]string{"English": english, "Chinese": chinese} {
			if !strings.Contains(text, `"`+key+`":`) {
				t.Errorf("%s has no %s explanation in web/src/i18n/causes.ts", key, language)
			}
		}
	}
}
