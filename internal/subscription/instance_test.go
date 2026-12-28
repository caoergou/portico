package subscription

import (
	"strings"
	"testing"
)

func TestInstanceBoundaries(t *testing.T) {
	ref := Instance{Issuer: "issuer", Organization: "team", Subscription: "s17", Account: "beta", Project: "research", Allowances: []string{"weekly", "daily"}}
	a := Agreement{Scope: Scope{Binding: "original"}, Terms: Terms{TermsURL: "https://example.org/terms", Product: "Research", Region: "EU"}, Instance: &ref}
	want := a.Attribution()
	if !a.Matches(&want) || a.Matches(nil) || want.Subscription == "original" || len(want.Allowances) != 2 {
		t.Fatal("incomplete attribution")
	}
	a.Binding = "replacement"
	ref.Account = "alpha"
	ref.Project = "other"
	ref.Allowances = []string{"daily", "weekly"}
	got := a.Attribution()
	if got.Subscription != want.Subscription || got.Account == want.Account || got.Project == want.Project || got.Allowances[0] != want.Allowances[0] || a.Matches(&want) {
		t.Fatal("different account on a shared plan")
	}
	for _, edit := range []func(*Agreement){
		func(a *Agreement) { a.Instance.Subscription = "s42" },
		func(a *Agreement) { a.Instance.Issuer = "other" },
		func(a *Agreement) { a.Instance.Organization = "other" },
		func(a *Agreement) { a.Region = "US" },
		func(a *Agreement) { a.TermsURL = "https://other.example.org/terms" },
	} {
		b, i := a, ref
		b.Instance = &i
		edit(&b)
		if b.Attribution().Subscription == want.Subscription {
			t.Fatal("unrelated histories merged")
		}
	}
	for _, edit := range []func(*Instance){
		func(i *Instance) { i.Allowances = []string{"a", "a"} },
		func(i *Instance) { i.Project = "" },
		func(i *Instance) { i.Account = "person@example.com" },
		func(i *Instance) { i.Subscription = strings.Repeat("x", 300) },
		func(i *Instance) { i.Issuer = "unknown value" },
	} {
		b, i := a, ref
		b.Instance = &i
		edit(&i)
		if i.valid() || b.Attribution().Subscription != "" || b.Matches(nil) {
			t.Fatal("accepted invalid instance")
		}
	}
	a.Instance = nil
	if !a.Matches(nil) || a.Attribution().Subscription == "replacement" || a.Matches(&want) {
		t.Fatal("no evidence may merge histories")
	}
}

func TestReviewedLimitPolicy(t *testing.T) {
	ref := Instance{Issuer: "issuer", Organization: "team", Subscription: "s17", Account: "beta", Project: "research", Allowances: []string{"weekly", "daily"}}
	a := Agreement{Instance: &ref}
	receipt := a.Reference()
	ref.LimitPolicy = "simultaneous"
	if !ref.valid() || a.Reference() == receipt {
		t.Fatal("combining several limits must require a new approval")
	}
	ref.LimitPolicy = "automatic"
	if ref.valid() {
		t.Fatal("invented an entitlement relationship")
	}
}
