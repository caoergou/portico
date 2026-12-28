package provider

import "testing"

func TestReportRegions(t *testing.T) {
	for _, tc := range []struct {
		id, base, vendor, product, region string
		want                              bool
	}{
		{"minimax-cn", "https://api.minimax.io/v1", "minimax", "m-plan", "global", true},
		{"minimax-cn", "https://api.minimax.io/anthropic/", "minimax", "m-plan", "global", true},
		{"minimax-cn", "https://api.minimax.cn/v1", "minimax", "m-plan", "global", false},
		{"minimax-cn", "https://api.minimax.io/v1", "minimax", "m-plan", "china", false},
		{"minimax-cn", "https://api.minimax.io/v1", "minimax", "other", "global", false},
		{"", "https://api.minimax.io/v1", "minimax", "m-plan", "global", false},
		{"tencent-tokenhub", "https://tokenhub.tencentmaas.com/plan/v3", "tencent-tokenhub", "enterprise", "china", true},
		{"tencent-tokenhub", "https://tokenhub.tencentmaas.com/v1", "tencent-tokenhub", "enterprise", "china", false},
		{"tencent-tokenhub", "https://tokenhub-intl.tencentmaas.com/plan/v3", "tencent-tokenhub", "enterprise", "china", false},
		{"tencent-tokenhub", "https://tokenhub.tencentmaas.com/plan/v3", "tencent-tokenhub", "enterprise", "standalone", false},
		{"tencent-tokenhub", "https://tokenhub.tencentmaas.com/plan/v3", "minimax", "m-plan", "global", false},
	} {
		if got := MatchesReport(tc.id, tc.base, tc.vendor, tc.product, []string{tc.region}); got != tc.want {
			t.Errorf("preset %s, %s %s/%s in %s: got %t", tc.id, tc.base, tc.vendor, tc.product, tc.region, got)
		}
	}
}
