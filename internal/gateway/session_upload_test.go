package gateway

import (
	"net/http"
	"testing"
)

func TestIncompleteImageUploadIsNotASessionStep(t *testing.T) {
	e := limitsFixture(t)
	e.g.experimentalCapabilityHub.Store(true)
	for _, path := range []string{"/v1/images/generations", "/portal/api/try/images/generations"} {
		headers := http.Header{"X-Tollarch-Run-Id": {"only-image-uploads"}}
		w := sendBrokenUpload(e, path, "Authorization", "Bearer kb", "application/json", `{"prompt":"hi`, headers)
		if w.Code != http.StatusRequestTimeout {
			t.Fatalf("%s: HTTP %d", path, w.Code)
		}
		row := limitsLedgerEvent(t, e, w)
		if row.SessionKeyHash == "" || row.Capability != "tool:image-generation" || auditRowOf(t, e, row.RequestID).Cause != causeUpload {
			t.Fatalf("missing upload receipt for %s", path)
		}
		for _, view := range []struct{ path, user string }{{"/admin/api/sessions", "alice"}, {"/portal/api/sessions", "bob"}} {
			t.Run(path+view.path, func(t *testing.T) {
				id := view.path + "/" + row.SessionKeyHash
				limitsRequest(t, e, "POST", id+"/pause", view.user, "", `{"revision":0,"minutes":5}`, http.StatusNotFound)
				limitsRequest(t, e, "GET", id, view.user, "", "", http.StatusNotFound)
			})
		}
	}
}
