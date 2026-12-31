package tools

import (
	"encoding/json"
	"testing"

	"github.com/zdypro888/nbco/store"
)

func TestTodayPersonalHandlers(t *testing.T) {
	db := openToolsTestStore(t)
	u := mkToolsUser(t, db, "person", false)
	d := Deps{Store: db}
	if len(dayTools(d, &store.User{IsWorker: true, IsSuperadmin: true})) > 0 {
		t.Fatal("worker tools")
	}
	ts := dayTools(d, u)
	for _, tool := range ts {
		if !tool.DirectUserOnly || !tool.GroupSensitive || !tool.AuditMetadataOnly || tool.Domain != CapabilityWork {
			t.Fatal(tool.Name)
		}
		out, err := tool.Handler(WithInteractionChannel(t.Context(), "telegram:group:7"), json.RawMessage(`{"action":"create","title":"ignored"}`))
		if err != nil || !ToolResultRejected(out) {
			t.Fatal(tool.Name, err, out)
		}
	}
	if len(StripGroupSensitive(ts)) != 0 {
		t.Fatal("group tools")
	}
}
