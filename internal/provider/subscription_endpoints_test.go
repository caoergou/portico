package provider

import "testing"

func TestOnlyVerifiedPlansUseDedicatedAddresses(t *testing.T) {
	for _, endpoint := range []string{
		"https://api.stepfun.com/step_plan/v1", "https://api.stepfun.ai/step_plan/v1",
		"https://tokenhub.tencentmaas.com/plan/v3", "https://qianfan.baidubce.com/v2/coding",
	} {
		if block, _ := SubscriptionPolicy(endpoint, true); block == "" {
			t.Errorf("metered label reached %s", endpoint)
		}
	}
	if blocked, terms := SubscriptionPolicy("https://api.stepfun.com/step_plan/v1", false); blocked != "stepfun" || terms == "" {
		t.Error("missing personal-use restriction")
	}
	for _, endpoint := range []string{"https://api.stepfun.com/v1", "https://tokenhub.tencentmaas.com/v1", "https://qianfan.baidubce.com/v2"} {
		if blocked, _ := SubscriptionPolicy(endpoint, true); blocked != "" {
			t.Errorf("ordinary API lost %s", endpoint)
		}
	}
}
