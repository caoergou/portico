package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMockSignInExplainsTheAccounts(t *testing.T) {
	mgr, err := New(context.Background(), Config{Issuer: "mock", PublicURL: "https://demo.example"})
	if err != nil {
		t.Fatal(err)
	}
	mgr.Mock.Intro = map[string]string{"en": "An invented team <b>", "zh": "虚构的团队"}
	page := func(query, accept string) string {
		r := httptest.NewRequest(http.MethodGet, "/authorize?"+query, nil)
		r.Header.Set("Accept-Language", accept)
		w := httptest.NewRecorder()
		mgr.Mock.Handler().ServeHTTP(w, r)
		return w.Body.String()
	}
	for _, tc := range []struct{ query, accept, lang, says, not string }{
		{"state=s", "", "en", "Administrator. Sees the whole team", "管理员"},
		{"state=s", "de-DE,de;q=0.9,zh;q=0.1", "en", "An invented team &lt;b&gt;", "虚构的团队"},
		{"state=s", "zh-TW,zh;q=0.9,en;q=0.8", "zh-CN", "成员。看到的是开发者的页面", "Administrator"},
		{"state=s&lang=zh", "en-US", "zh-CN", "虚构的团队", "An invented team"},
		{"state=s&lang=en", "zh-CN", "en", "Member. Sees what a developer sees", "管理员"},
		{"state=s&lang=%22%3E%3Cscript%3E", "en", "en", "Who do you want to be?", "<script>"},
	} {
		got := page(tc.query, tc.accept)
		if !strings.Contains(got, `<html lang="`+tc.lang+`">`) || !strings.Contains(got, tc.says) || strings.Contains(got, tc.not) {
			t.Errorf("%s for %q: %s", tc.query, tc.accept, got)
		}
		// Every link keeps the sign-in request, and the two roles come first.
		last := 0
		for _, user := range []string{"alice", "bob", "carol", "dave"} {
			at := strings.Index(got, "state=s&amp;user="+user+`"`)
			if at <= last {
				t.Errorf("%s: the link of %s is at %d after %d", tc.query, user, at, last)
			}
			last = at
		}
	}
}
