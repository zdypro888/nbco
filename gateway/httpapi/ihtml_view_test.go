package httpapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	ihtml "github.com/zdypro888/ihtml"
)

func TestIHTMLViewPublicationUsesExistingReviewAndPageScope(t *testing.T) {
	h, err := ihtml.NewHandler(ihtml.NewMemoryStore())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	owner, err := ihtml.ScopeService(h, "member")
	if err != nil {
		t.Fatal(err)
	}
	other, err := ihtml.ScopeService(h, "other")
	if err != nil {
		t.Fatal(err)
	}
	verdict := "revise"
	reviewed := 0
	opts := ihtmlAgentToolOptions{ReviewPage: func(_ context.Context, _ ihtml.Page, items []ihtml.Item) ihtmlDesignReview {
		reviewed++
		if len(items) != 2 || items[0].Type != "html" || items[0].Page != "delivery" || items[0].ID == items[1].ID || !strings.HasPrefix(items[0].Content, "<nbco-data-view><template>") || strings.Contains(items[0].Content, "<script>") {
			t.Fatalf("unexpected review items: %v", items)
		}
		return ihtmlDesignReview{Verdict: verdict}
	}}
	const raw = `{"page":{"name":"delivery","title":"交付"},"views":[{"title":"</template><script>","source":"tasks","columns":[{"field":"title","label":"任务"}],"filters":[{"field":"status","value":"pending"}]},{"title":"项目","source":"projects","columns":[{"field":"name","label":"名称"}]}]}`
	for _, tool := range ihtmlAgentTools(owner, opts) {
		if tool.Name != "ui_publish_page" {
			continue
		}
		ctx := t.Context()
		publish := func() string {
			out, err := tool.Handler(ctx, json.RawMessage(raw))
			if err != nil {
				t.Fatal(err)
			}
			return out
		}
		out := publish()
		if !strings.Contains(out, `"committed":false`) || len(tool.PresentResult(out)) > 0 || reviewed != 1 {
			t.Fatal(out)
		}
		if pages, err := owner.ListPages(ctx); err != nil || len(pages) != 0 {
			t.Fatal(pages, err)
		}
		verdict = "pass"
		out = publish()
		if !strings.Contains(out, `"verified":true`) || !strings.Contains(out, "workspace_page=delivery") || reviewed != 2 {
			t.Fatal(out)
		}
		if items, err := owner.ListItems(ctx); err != nil || len(items) != 2 || !strings.Contains(items[0].Content, `"filters"`) {
			t.Fatal(items, err)
		}
		if pages, err := other.ListPages(ctx); err != nil || len(pages) != 0 {
			t.Fatal(pages, err)
		}
		if items, err := other.ListItems(ctx); err != nil || len(items) != 0 {
			t.Fatal(items, err)
		}
		out, err = tool.Handler(ctx, json.RawMessage(`{"page":{"name":"delivery","title":"交付"},"views":[],"items":[{"id":"item1","page":"delivery","type":"html","content":"test"}]}`))
		if err != nil || !strings.Contains(out, "仅提供") || reviewed != 2 {
			t.Fatal(out, err)
		}
		return
	}
	t.Fatal("publication tool missing")
}

func TestIHTMLViewSpecEnforcesCatalog(t *testing.T) {
	page := ihtml.Page{Name: "view", Title: "View"}
	const restricted = `[{"title":"管理","source":"notification_deliveries","columns":[{"field":"status","label":"状态"}]}]`
	if items, err := dataViewItems(page, []byte(restricted), true); err != nil || len(items) != 1 {
		t.Fatal(items, err)
	}
	for _, raw := range []string{
		restricted, `[]`,
		`[{"title":"x","source":"/api/me","columns":[{"field":"status","label":"状态"}]}]`,
		`[{"title":"x","source":"tasks","columns":[{"field":"bad","label":"名称"}]}]`,
		`[{"title":"x","source":"tasks","columns":[{"field":"status","label":"状态","format":"html"}]}]`,
		`[{"title":"x","source":"tasks","columns":[{"field":"status","label":"状态"}],"filter":{"status":"ok"}}]`,
		`[{"title":"x","source":"tasks","columns":[{"field":"status","label":"状态"}],"filters":[{"field":"other","value":"yes"}]}]`,
		`[{"title":"x","source":"tasks","columns":[{"field":"status","label":"状态"}],"filters":[{"field":"status","value":"ok"},{"field":"status","value":"no"}]}]`,
	} {
		if items, err := dataViewItems(page, []byte(raw), false); err == nil || items != nil {
			t.Fatalf("invalid view accepted: %s", raw)
		}
	}
}

func TestIHTMLAuthoringChannelsShareHostThemeAndDataViews(t *testing.T) {
	for channel, guide := range map[string]string{"web": ihtmlTurnSystem("demo", nil), "private": crossChannelIHTMLSystem()} {
		for _, marker := range []string{"nbco-data-view", "query_data", "ui-table-wrap", "var(--ui-surface)",
			"--ui-surface-muted", "--ui-surface-sticky", "data-nbco-paper", "减少透明度"} {
			if !strings.Contains(guide, marker) {
				t.Errorf("%s guide missing %q", channel, marker)
			}
		}
	}
}
