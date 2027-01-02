package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zdypro888/nbco/store"
)

func TestMaterialPageAndToolShareCountsAndAccess(t *testing.T) {
	db, boss, owner := openAdminAPIFixture(t)
	admin, member := newTeamClient(t, db, boss), newTeamClient(t, db, owner)
	ctx := t.Context()
	for i := range 57 {
		id, ref := owner.ID, i
		if i == 0 {
			id = boss.ID
		}
		if i == 55 {
			ref = 54
		}
		_, err := db.CreateFileWithMaterialCase(ctx, &store.File{Source: "api", OriginalName: fmt.Sprintf("item-%03d.pdf", i), CreatedBy: &id, SHA256: "hidden-hash", StoragePath: "hidden-path"}, fmt.Sprintf("private-ref-%03d", ref))
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Pool().Exec(ctx, `UPDATE material_cases SET status=CASE source_ref
    WHEN 'private-ref-004' THEN 'ignored' WHEN 'private-ref-005' THEN 'completed'
    WHEN 'private-ref-006' THEN 'processing' WHEN 'private-ref-007' THEN 'queued'
    WHEN 'private-ref-008' THEN 'needs_input' ELSE 'received' END`); err != nil {
		t.Fatal(err)
	}
	const path = "/api/data/material_cases?filter.active=true&limit=9"
	for _, tc := range []struct {
		client             teamClient
		total, mine, links int
	}{{admin, 54, 1, 55}, {member, 53, 53, 54}} {
		var seen []int
		for offset := 0; ; {
			body := tc.client.request("GET", fmt.Sprintf("%s&offset=%d", path, offset), "", "", 200)
			var p store.DataPage
			if err := json.Unmarshal([]byte(body), &p); err != nil {
				t.Fatal(err)
			}
			if p.Total != tc.total || p.MineTotal == nil || *p.MineTotal != tc.mine || p.FileLinks == nil || *p.FileLinks != tc.links || p.Offset != offset || p.NextOffset != offset+len(p.Rows) || p.Count != len(p.Rows) || p.PageFull != (p.Count == 9) {
				t.Fatalf("wrong counts: %+v", p)
			}
			if strings.Contains(body, "private-ref") || strings.Contains(body, "hidden-") || strings.Contains(body, "item-004") || strings.Contains(body, "item-005") || tc.mine == 53 && strings.Contains(body, "item-000") {
				t.Fatalf("unexpected material in %s", body)
			}
			for _, raw := range p.Rows {
				var row struct {
					ID int `json:"case_id"`
				}
				if err := json.Unmarshal(raw, &row); err != nil {
					t.Fatal(err)
				}
				if len(seen) > 0 && seen[len(seen)-1] <= row.ID {
					t.Fatalf("unstable paging: %v then %d", seen, row.ID)
				}
				seen = append(seen, row.ID)
			}
			if !p.HasMore {
				break
			}
			if p.NextOffset <= offset {
				t.Fatal("cursor stalled")
			}
			offset = p.NextOffset
		}
		if len(seen) != tc.total {
			t.Fatalf("%d records, want %d", len(seen), tc.total)
		}
		tool := tc.client.tool("query_data", `{"source":"material_cases","filters":{"active":true},"limit":9}`, "")
		var p store.DataPage
		if json.Unmarshal([]byte(tool.Result), &p) != nil || p.Total != tc.total || *p.MineTotal != tc.mine || *p.FileLinks != tc.links {
			t.Fatalf("chat/API counts diverged: %s", tool.Result)
		}
	}
	stats, err := db.MaterialCaseStats(ctx, 0)
	if err != nil || stats.Received+stats.NeedsInput+stats.Queued+stats.Processing != 54 {
		t.Fatalf("dashboard counts %+v, %v", stats, err)
	}
	check := func(query string, total int) {
		t.Helper()
		body := admin.request("GET", path+query, "", "", 200)
		var p store.DataPage
		if json.Unmarshal([]byte(body), &p) != nil || p.Total != total {
			t.Fatalf("%s total should be %d: %s", query, total, body)
		}
	}
	check("&filter.mine=true", 1)
	check("&filter.owner_action=true", 52)
	check("&q=item-055.pdf", 1)
	check("&offset=100", 54)
}

func TestQueryValidationAcrossAPIAndGeneratedPages(t *testing.T) {
	db, boss, owner := openAdminAPIFixture(t)
	admin, member := newTeamClient(t, db, boss), newTeamClient(t, db, owner)
	member.request("GET", "/api/data/pending_approvals", "", "", 404)
	member.request("GET", "/api/admin/action-turns?scope=all", "", "", 403)
	for _, path := range []string{
		"/api/data/tasks?filter.status=accepted_by_user", "/api/data/file_intakes?filter.status=indexed",
		"/api/data/tasks?limit=1&limit=17", "/api/data/users?id=", "/api/data/users?q=%00",
		"/api/data/users?filter.status=active&filter.%20status=disabled", "/api/files?since_hours=8761",
		"/api/admin/worker-runs?scope=queue&scope=all", "/api/admin/action-turns?scope=self&scope=all",
		"/api/files?since_hours=24&since_hours=1", "/api/files?limit=15&limit=100", "/api/files?unknown=7",
		"/api/data/worker_runs?filter.status=done", "/api/admin/worker-runs?scope=invalid",
	} {
		admin.request("GET", path, "", "", 400)
	}
	if got := admin.request("GET", "/api/data/decisions?filter.status=pending", "", "", 400); !strings.Contains(got, "open") {
		t.Fatal(got)
	}
	var v dataView
	if err := json.Unmarshal([]byte(`{"title":"决策","source":"decisions","columns":[{"field":"title","label":"标题"}],"filters":[{"field":"status","value":"pending"}]}`), &v); err != nil {
		t.Fatal(err)
	}
	if err := v.validate(true); err == nil || !strings.Contains(err.Error(), "open") {
		t.Fatalf("bad view accepted: %v", err)
	}
	v.Filters[0].Value = "open"
	if err := v.validate(true); err != nil {
		t.Fatal(err)
	}
}

func TestPrivateListResponsesAreNeverCached(t *testing.T) {
	check := func(t *testing.T, handler http.Handler, token string, code int) {
		t.Helper()
		for _, path := range []string{"/api/files", "/api/admin/worker-runs", "/api/admin/approvals", "/api/admin/action-turns", "/api/admin/decisions", "/api/data/material_cases"} {
			r := httptest.NewRequest(http.MethodGet, path, nil)
			if token != "" {
				r.Header.Set("Authorization", "Bearer "+token)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != code || !strings.Contains(w.Result().Header.Get("Cache-Control"), "no-store") {
				t.Errorf("%s: status %d, cache policy %q", path, w.Code, w.Result().Header.Get("Cache-Control"))
			}
		}
	}
	t.Run("anonymous", func(t *testing.T) {
		check(t, (&Server{}).Handler(), "", http.StatusUnauthorized)
	})
	t.Run("authorized", func(t *testing.T) {
		db, admin, _ := openAdminAPIFixture(t)
		c := newTeamClient(t, db, admin)
		check(t, c.h, c.token, http.StatusOK)
	})
}
