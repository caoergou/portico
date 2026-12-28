package subscription

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReadAgreement(t *testing.T) {
	now := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	scope := Scope{Binding: "sub_" + strings.Repeat("1", 32), Targets: []Destination{{"https://api.example/plan", "example", "openai-chat"}}}
	fee := int64(25000000)
	terms := "https://example.org/terms"
	offer := Agreement{Schema: 1, Scope: scope, Terms: Terms{Product: "Team", Region: "EU", Reviewed: "2026-11-29", Expires: now.Add(time.Hour), TermsURL: terms, Use: ServiceAPI, Overage: "provider_stop", Purchase: "off", Prepaid: "off", Fee: &Fee{"USD", &fee, "month"}}}
	target := filepath.Join(dir, scope.Binding+".json")
	check := func(want string) {
		t.Helper()
		if got := ReadAgreement(dir, scope).Check(scope, terms, now); got != want {
			t.Fatalf("reason %q, want %q", got, want)
		}
	}
	write := func(data []byte) {
		t.Helper()
		if err := os.WriteFile(target, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	check(Unverified)
	write([]byte("{"))
	check(Unverified)
	raw, _ := json.Marshal(offer)
	write(append(raw, raw...))
	check(Unverified)
	write(raw)
	check("")
	if ref := ReadAgreement(dir, scope).Reference(); ref == "" || ref != offer.Reference() {
		t.Fatal("reference changed")
	}
	for _, tc := range []struct {
		edit func(*Agreement)
		want string
	}{
		{func(a *Agreement) { a.Binding = "other" }, Unverified},
		{func(a *Agreement) { a.Schema = 2 }, Unverified},
		{func(a *Agreement) { a.Reviewed = "2026-12-03" }, Unverified},
		{func(a *Agreement) { a.TermsURL = "http://example.org/terms" }, Unverified},
		{func(a *Agreement) { a.Region = "" }, Unverified},
		{func(a *Agreement) { a.Expires = now }, Expired},
		{func(a *Agreement) { a.Fee = &Fee{Currency: "USD", Period: "month"} }, Unverified},
		{func(a *Agreement) { a.Targets = nil }, OutOfScope},
		{func(a *Agreement) { a.Use = "personal_seat" }, OutOfScope},
		{func(a *Agreement) { a.Overage = "paygo" }, ExtraCost},
		{func(a *Agreement) { a.Prepaid = "on" }, ExtraCost},
		{func(a *Agreement) { a.Purchase = "" }, ExtraCost},
	} {
		a := offer
		tc.edit(&a)
		if got := a.Check(scope, terms, now); got != tc.want || a.Reference() == offer.Reference() {
			t.Errorf("reason %q, want %q and new reference", got, tc.want)
		}
	}
}
