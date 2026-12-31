package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/zdypro888/nbco/store"
)

func TestDataReadQueryFromRequest(t *testing.T) {
	r := httptest.NewRequest("GET", "/api/data/chat_messages?q=weekly&q=report&id=7&id=9&filter.role=user&limit=80&offset=20", nil)
	r.SetPathValue("source", "chat_messages")
	query, err := dataReadQueryFromRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	if query.Source != "chat_messages" || query.Limit != 80 || query.Offset != 20 ||
		!reflect.DeepEqual(query.Terms, []string{"weekly", "report"}) ||
		!reflect.DeepEqual(query.EntityIDs, []string{"7", "9"}) || query.Filters["role"] != "user" {
		t.Fatalf("query = %+v", query)
	}
}

func TestDataReadQueryRejectsAmbiguousOrUnboundedParameters(t *testing.T) {
	for _, rawURL := range []string{
		"/api/data/users?limit=101",
		"/api/data/users?offset=-1",
		"/api/data/users?filter.status=active&filter.status=disabled",
		"/api/data/users?filter.=active",
		"/api/data/users?unknown=value",
		"/api/data/users?q=1&q=2&q=3&q=4&q=5&q=6&q=7&q=8&q=9",
	} {
		r := httptest.NewRequest("GET", rawURL, nil)
		r.SetPathValue("source", "users")
		if _, err := dataReadQueryFromRequest(r); err == nil {
			t.Fatalf("expected invalid query error for %s", rawURL)
		}
	}
}

func TestVisibleDataSourcesDescribeStableIDSupport(t *testing.T) {
	for _, view := range visibleDataSourceViews(false) {
		if view.Name != "users" {
			continue
		}
		if view.StableIDField != "user_id" {
			t.Fatalf("users stable ID = %q", view.StableIDField)
		}
		return
	}
	t.Fatal("users data source is missing")
}

func TestIHTMLDataAPIsPublishPermissionAwareContract(t *testing.T) {
	joined := ""
	for _, spec := range nbcoIHTMLAPIs() {
		if strings.HasPrefix(spec.Path, "/api/data") {
			joined += spec.Path + " " + spec.Description
		}
	}
	for _, expected := range []string{"/api/data/sources", "/api/data/{source}", "稳定实体ID", "filter.<field>", "page_full", "权限"} {
		if !strings.Contains(joined, expected) {
			t.Fatalf("data API catalog is missing %q: %s", expected, joined)
		}
	}
}

func TestDataViewScopeTracksParticipantAccess(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	ctx := t.Context()
	token, err := db.IssueAPIToken(ctx, member.ID)
	if err != nil {
		t.Fatal(err)
	}
	project, err := db.CreateProject(ctx, "scope", "", boss.ID)
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.CreateTask(ctx, &store.Task{ProjectID: project.ID, AssigneeID: boss.ID, AssignerID: boss.ID, Title: "handover"})
	if err != nil {
		t.Fatal(err)
	}
	handler := (&Server{store: db}).Handler()
	read := func(want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/data/tasks?filter.status=pending&limit=21", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		var page struct {
			Description string `json:"source_description"`
			Rows        []struct {
				ID int64 `json:"task_id"`
			} `json:"rows"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &page) != nil ||
			!strings.Contains(page.Description, "参与") || len(page.Rows) != want || want == 1 && page.Rows[0].ID != task.ID {
			t.Fatalf("expected %d visible tasks with scope, got status %d and %+v", want, rec.Code, page)
		}
	}
	read(0)
	_, err = db.ReplaceTaskParticipants(ctx, task.ID, boss.ID, []store.TaskParticipantInput{{UserID: member.ID, Role: store.TaskParticipantWatcher}})
	if err != nil {
		t.Fatal(err)
	}
	read(1)
	if _, err := db.ReplaceTaskParticipants(ctx, task.ID, boss.ID, nil); err != nil {
		t.Fatal(err)
	}
	read(0)
}
