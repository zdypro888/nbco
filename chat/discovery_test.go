package chat

import (
	"strings"
	"testing"

	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

func TestDiscoveryRespectsAutomationAllowlist(t *testing.T) {
	ts := tools.ForUser(tools.Deps{}, &store.User{ID: 1, IsSuperadmin: true}, nil)
	ts, missing := retainNamedTools(ts, []string{"list_capabilities", "search_web"})
	if len(missing) != 0 || len(ts) != 2 {
		t.Fatal(missing)
	}
	for _, tl := range ts {
		if tl.Name != "list_capabilities" {
			continue
		}
		out, err := tl.Handler(t.Context(), []byte(`{"include_unavailable":true}`))
		if err != nil || !strings.Contains(out, "search_web") || strings.Contains(out, "fetch_url") || strings.Count(out, "• ") != 2 {
			t.Fatal(out, err)
		}
		return
	}
	t.Fatal("missing catalog")
}
