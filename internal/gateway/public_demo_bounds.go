package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
)

// How much visitors can leave in a public demo until its data is reset. The
// numbers compare with what is stored, so a revoked key gives its place back.
// Writes at the same moment can pass one by a few; the number of writes is
// bounded anyway.
const (
	publicDemoMaxProviders = 10
	publicDemoMaxModels    = 40
	publicDemoMaxKeys      = 500
	// The page of members lists the limits of every group for each of its members.
	publicDemoMaxGroups = 20

	// Lists come back whole on every read of a page, so the size and the number
	// of the entries that one address can add are bounded too. One address
	// alone cannot take all places for keys.
	publicDemoVisitorChanges = 100
	publicDemoChangeBytes    = 2 << 10
	publicDemoAddressBytes   = 4 << 10
	publicDemoTextBytes      = 256
	publicDemoErrorBytes     = 512
)

// demoSize bounds a change as the console reads it back: all of it, and each
// text in it.
type demoSize struct{ all, text int }

// Changes that need more than a name and a few values.
var demoChangeSizes = map[string]demoSize{
	"POST /admin/api/channels":                              {8 << 10, 1 << 10},
	"POST /admin/api/connections":                           {32 << 10, 1 << 10},
	"POST /admin/api/connections/{id}/publish":              {32 << 10, 1 << 10},
	"POST /admin/api/guardrails/dry-run":                    {16 << 10, 16 << 10}, // stores nothing
	"POST /admin/api/requests/{id}":                         {1 << 10, 512},
	"POST /admin/api/service-account-requests/{id}/approve": {1 << 10, 512},
	"POST /admin/api/service-account-requests/{id}/reject":  {1 << 10, 512},
	"POST /admin/api/suppliers/test":                        {8 << 10, 1 << 10},
	"POST /portal/api/keys":                                 {1 << 10, 256},
	"POST /portal/api/requests":                             {1 << 10, 512},
	"PUT /admin/api/billing-groups/{id}":                    {1 << 10, 256},
	"PUT /admin/api/channels/{id}":                          {8 << 10, 1 << 10},
	"PUT /admin/api/connections/{id}":                       {32 << 10, 1 << 10},
	"PUT /admin/api/groups/{group}/members":                 {8 << 10, 256},
	"PUT /admin/api/groups/{group}/models":                  {8 << 10, 256},
	"PUT /admin/api/guardrails":                             {32 << 10, 1 << 10},
	"PUT /admin/api/limits/settings":                        {8 << 10, 256},
	"PUT /admin/api/suppliers":                              {8 << 10, 1 << 10},
	"PUT /admin/api/suppliers/official-prices":              {8 << 10, 256},
}

// demoChange reports whether a pattern changes what the console shows. Calls to
// the simulated models and tools store records of a fixed shape.
func demoChange(pattern string) bool {
	_, path, _ := strings.Cut(pattern, " ")
	return demoWrites[pattern] && strings.Contains(path, "/api/") && !strings.HasPrefix(path, "/portal/api/try")
}

// demoTextSize is the size of a text in an answer, where < takes six bytes.
func demoTextSize(s string) int {
	b, _ := json.Marshal(s)
	return len(b) - 2
}

// demoChangeBody reads the body of a console change and refuses one that would
// make the lists of the next visitor long. The handler checks the rest.
func demoChangeBody(w http.ResponseWriter, r *http.Request) bool {
	limit, ok := demoChangeSizes[r.Pattern]
	if !ok {
		limit = demoSize{publicDemoChangeBytes, publicDemoTextBytes}
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(limit.all)))
	long, size := err != nil, 0
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber() // a number that no float holds must not end the count
	for !long {
		token, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			writeErr(w, badRequestCause("Send a valid JSON request body.", err))
			return false
		}
		size += 12 // quotes, comma, line and indentation
		n := 0
		switch v := token.(type) {
		case string:
			n = demoTextSize(v)
		case json.Number:
			n = len(v)
		}
		size += n
		long = n > limit.text
		long = long || size > limit.all
	}
	if long {
		writeErr(w, badRequestHint("The shared demo stores only short values. Shorten the text or the list."))
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return true
}

// demoError shortens the error of a request record. It can repeat what the
// caller sent, and one page shows many records.
func demoError(s string) string {
	if len(s) <= publicDemoErrorBytes {
		return s
	}
	return strings.ToValidUTF8(s[:publicDemoErrorBytes], "") + "…"
}

// demoStrangers reports a member list with a person that the demo does not know.
// Saving it would create that person, whom no visitor can remove.
func (g *Gateway) demoStrangers(members []string) bool {
	if g.PublicDemo == nil {
		return false
	}
	known := map[string]bool{}
	for _, p := range g.Access.People() {
		known[p.User] = true
	}
	return slices.ContainsFunc(members, func(id string) bool { return !known[id] })
}

// demoGroupFull refuses one more group. A group that exists can always change.
func (g *Gateway) demoGroupFull(w http.ResponseWriter, r *http.Request, id string) bool {
	if g.PublicDemo == nil || g.Access.IsKnownGroup(id) {
		return false
	}
	groups, err := g.Access.ListGroupSharedPools(r.Context())
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return true
	}
	if len(groups) >= publicDemoMaxGroups || demoTextSize(id) > publicDemoTextBytes {
		demoFullRefusal(w, r)
		return true
	}
	return false
}

// demoKeysFull refuses one more key of a person or a service account.
func (g *Gateway) demoKeysFull(w http.ResponseWriter, r *http.Request) bool {
	if g.PublicDemo == nil {
		return false
	}
	keys, err := g.Access.CountKeys(r.Context())
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return true
	}
	if keys >= publicDemoMaxKeys {
		demoFullRefusal(w, r)
		return true
	}
	return false
}
