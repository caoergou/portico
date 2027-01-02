package gateway

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

func TestActiveSkillKeepsPauseAcrossDateBoundary(t *testing.T) {
	e := limitsFixture(t)
	now := time.Now().UTC()
	id := strings.Repeat("e", 64)
	for i, capability := range []string{"model:private-target", "skill:guide"} {
		ev := meter.Row{RequestID: []string{"earlier-model", "recent-read"}[i], User: "bob", SessionKeyHash: id,
			SessionSource: "header", Capability: capability, Status: "ok", Time: now.AddDate(0, 0, i-1)}
		if err := e.g.Ledger.RecordDurable(ev); err != nil {
			t.Fatal(err)
		}
	}
	day := now.Format(time.DateOnly)
	for _, view := range []struct{ path, user string }{{"/portal/api/sessions/", "bob"}, {"/admin/api/sessions/", "alice"}} {
		w := limitsRequest(t, e, "GET", view.path+id+"?from="+day+"&to="+day, view.user, "", "", 200)
		var detail struct {
			Session taskSummary
			Steps   []taskStep
		}
		if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil || len(detail.Steps) != 1 || detail.Steps[0].RequestID != "recent-read" ||
			detail.Session.Active == nil || !*detail.Session.Active || detail.Session.Pause == nil || strings.Contains(w.Body.String(), "private-target") {
			t.Errorf("expected a single active skill step with a pause action: %s", w.Body)
		}
	}
	limitsRequest(t, e, "POST", "/portal/api/sessions/"+id+"/pause", "bob", "", `{"revision":0,"minutes":5}`, 200)
}
