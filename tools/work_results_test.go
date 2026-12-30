package tools

import (
	"strings"
	"testing"
)

func TestWorkResultsTool(t *testing.T) {
	s := openToolsTestStore(t)
	admin := mkToolsUser(t, s, "admin", true)
	member := mkToolsUser(t, s, "team-member", false)
	d := Deps{Store: s}
	ts := ForUser(d, member, nil)
	if out := callToolByName(t, ts, "get_user_stats", map[string]any{"days": 7}); !strings.Contains(out, "近 7 天") || !strings.Contains(out, member.Name) || strings.Contains(out, "0/0") {
		t.Fatal(out)
	}
	if out := callToolByName(t, ts, "get_user_stats", map[string]any{"team": true}); !ToolResultRejected(out) || strings.Contains(out, admin.Name) {
		t.Fatal(out)
	}
	if namesOf(StripGroupSensitive(ForUser(d, admin, nil)))["get_user_stats"] {
		t.Fatal("group can read employee metrics")
	}
	ts = ForUser(d, admin, nil)
	if out := callToolByName(t, ts, "get_user_stats", map[string]any{"team": true}); !strings.Contains(out, admin.Name) || !strings.Contains(out, member.Name) {
		t.Fatal(out)
	}
	for _, args := range []map[string]any{{"team": true, "user_id": member.ID}, {"offset": -1}, {"days": 91}} {
		if out := callToolByName(t, ts, "get_user_stats", args); !ToolResultRejected(out) {
			t.Fatal(out)
		}
	}
}
