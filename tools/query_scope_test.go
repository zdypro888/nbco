package tools

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/store"
)

func queryTool(t *testing.T, candidates []ai.Tool, name string) ai.Tool {
	t.Helper()
	for _, candidate := range candidates {
		if candidate.Name == name {
			return withArgumentNormalization(candidate)
		}
	}
	t.Fatalf("missing %s", name)
	return ai.Tool{}
}

func TestMaterialCoverageOutsidePersonalInbox(t *testing.T) {
	s := openToolsTestStore(t)
	ctx := t.Context()
	admin := mkToolsUser(t, s, "admin", true)
	owner := mkToolsUser(t, s, "owner", false)
	other := mkToolsUser(t, s, "other", false)
	d := Deps{Store: s, TZ: time.UTC}
	for i, name := range []string{"guide.pdf", "notes.pdf", "memo.txt"} {
		user, ref := owner, "album-private-ref"
		if i == 2 {
			user, ref = other, "other-ref"
		}
		_, err := s.CreateFileWithMaterialCase(ctx, &store.File{Source: "api", OriginalName: name, CreatedBy: &user.ID, MIMEType: "text/plain", SHA256: "private-digest", StoragePath: "private-path"}, ref)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Pool().Exec(ctx, `UPDATE file_content_indexes SET status='indexed',vector_status='indexed'`); err != nil {
		t.Fatal(err)
	}
	day := callToolByName(t, dayTools(d, admin), "my_day", map[string]any{})
	if !strings.Contains(day, `"total":0`) || !strings.Contains(day, `"scope":"personal"`) || !strings.Contains(day, "material_cases") || strings.Contains(day, "guide.pdf") {
		t.Errorf("inbox must describe its boundary without expanding: %s", day)
	}
	query := func(user *store.User, raw string) string {
		t.Helper()
		result, err := queryTool(t, dataReadTools(d, user), "query_data").Handler(ctx, json.RawMessage(raw))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(result, "private-") || strings.Contains(result, "other-ref") {
			t.Fatalf("private metadata: %s", result)
		}
		return result
	}
	const active = `{"source":"material_cases","filters":{"active":true}}`
	for _, tc := range []struct {
		user       *store.User
		raw        string
		want, omit []string
	}{
		{admin, active, []string{`"total":2`, `"mine_total":0`, `"file_links":3`, `"visibility":"company"`, "guide.pdf", "notes.pdf", "memo.txt", "received"}, nil},
		{owner, active, []string{`"total":1`, `"mine_total":1`, `"file_links":2`, `"visibility":"personal"`, "guide.pdf", "notes.pdf"}, []string{"memo.txt"}},
		{admin, `{"source":"material_cases","filters":{"active":true,"mine":true}}`, []string{`"total":0`, `"file_links":0`}, []string{"guide.pdf", "memo.txt"}},
		{other, fmt.Sprintf(`{"source":"material_cases","filters":{"owner_id":%d}}`, owner.ID), []string{`"total":0`}, []string{"guide.pdf", "notes.pdf"}},
		{admin, `{"source":"material_cases","filters":{"active":true},"limit":1}`, []string{`"total":2`, `"file_links":3`, `"next_offset":1`, `"has_more":true`, "memo.txt"}, []string{"guide.pdf"}},
		{admin, `{"source":"material_cases","offset":2}`, []string{`"total":2`, `"count":0`, `"has_more":false`}, []string{"memo.txt"}},
		{admin, `{"source":"files","filters":{"content_index_status":"pending"}}`, []string{`"total":0`, "material_cases"}, nil},
	} {
		got := query(tc.user, tc.raw)
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s missing %s: %s", tc.raw, want, got)
			}
		}
		for _, omit := range tc.omit {
			if strings.Contains(got, omit) {
				t.Errorf("%s unwanted %s: %s", tc.raw, omit, got)
			}
		}
	}
}

func TestQueryScopeAndValidation(t *testing.T) {
	s := openToolsTestStore(t)
	u := mkToolsUser(t, s, "admin", true)
	d := Deps{Store: s, TZ: time.UTC}
	tool := queryTool(t, dataReadTools(d, u), "query_data")
	for _, raw := range []string{
		`{"source":"decisions","filters":{"status":"pending"}}`,
		`{"source":"tasks","filters":{"status":"completed"}}`,
		`{"source":"files","filters":{"vector_index_status":"saved"}}`,
		`{"source":"file_intakes","filters":{"status":"indexed"}}`,
		`{"source":"schedules","filters":{"status":"sent"}}`,
		`{"source":"material_cases","filters":{"active":"yes"}}`,
		`{"source":"users","filters":{"is_worker":"yes"}}`,
		`{"source":"users","filters":{"status":null}}`,
		`{"source":"tasks","filters":{"title":"abc"," title":"x"}}`,
		`{"source":"tasks","filters":null}`,
		`{"source":"tasks","limit":101}`,
		`{"source":"tasks","offset":-2}`,
		`{"source":"*","search":"find","offset":500}`,
		`{"filters":{"status":"open"}}`,
	} {
		out, err := tool.Handler(t.Context(), json.RawMessage(raw))
		if err != nil || !ToolResultRejected(out) {
			t.Errorf("%s: wanted validation rejection, got %s, %v", raw, out, err)
		}
		if strings.Contains(raw, "decisions") && !strings.Contains(out, "open") {
			t.Errorf("missing recovery options: %s", out)
		}
	}
	catalog, err := tool.Handler(t.Context(), json.RawMessage(`{}`))
	if err != nil || !strings.Contains(catalog, "material_cases") || !strings.Contains(catalog, "audit_activity") || utf8.RuneCountInString(catalog) > toolOutputLimit {
		t.Errorf("unusable catalog length=%d err=%v", utf8.RuneCountInString(catalog), err)
	}
}

func TestRecentUploadsHonorRequestedWindow(t *testing.T) {
	s := openToolsTestStore(t)
	u := mkToolsUser(t, s, "owner", false)
	ctx := WithInteractionChannel(t.Context(), "telegram")
	_, err := s.CreateFile(ctx, &store.File{Source: "telegram", OriginalName: "older.pdf", CreatedBy: &u.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool().Exec(ctx, `UPDATE files SET created_at=now()-interval '80 days'`); err != nil {
		t.Fatal(err)
	}
	tool := queryTool(t, fileTools(Deps{Store: s, TZ: time.UTC}, u), "list_recent_files")
	out, err := tool.Handler(ctx, json.RawMessage(`{"since_hours":4320}`))
	if err != nil || !strings.Contains(out, "older.pdf") || !strings.Contains(out, "4320") || !strings.Contains(out, "material_cases") {
		t.Errorf("wrong window or scope: %s %v", out, err)
	}
	for _, raw := range []string{`{"since_hours":8761}`, `{"since_hours":-1}`, `{"limit":99}`} {
		out, err = tool.Handler(ctx, json.RawMessage(raw))
		if err != nil || !ToolResultRejected(out) {
			t.Errorf("silent reset on %s: %s %v", raw, out, err)
		}
	}
}

func TestLargePagesAdvanceByDeliveredRows(t *testing.T) {
	users := make([]*store.User, 100)
	rows := make([]json.RawMessage, len(users))
	for i := range rows {
		name := strings.Repeat("<汉字>&", 34)
		users[i] = &store.User{ID: int64(i + 1), Name: name, IsWorker: i%2 == 0}
		rows[i] = json.RawMessage(fmt.Sprintf(`{"user_id":%d,"name":%q}`, i+1, name))
	}
	for _, directory := range []bool{false, true} {
		for start := 0; start < len(rows); {
			var out string
			if directory {
				out = renderUserDirectory(users[start:], 1, nil, len(rows), start, len(rows))
			} else {
				var err error
				out, err = renderExactPage(&store.DataPage{Source: "users", Rows: rows[start:], Total: len(rows), Offset: start, Limit: len(rows)})
				if err != nil {
					t.Fatal(err)
				}
			}
			type row struct {
				ID int `json:"user_id"`
			}
			var got struct {
				Rows    []row `json:"rows"`
				Users   []row `json:"users"`
				Next    int   `json:"next_offset"`
				More    bool  `json:"has_more"`
				Total   int   `json:"total"`
				Humans  int   `json:"page_human_count"`
				Workers int   `json:"page_worker_count"`
			}
			if utf8.RuneCountInString(out) > toolOutputLimit || json.Unmarshal([]byte(out), &got) != nil || got.Total != len(rows) {
				t.Fatalf("invalid output, directory=%t start=%d", directory, start)
			}
			if directory {
				got.Rows = got.Users
				if got.Humans+got.Workers != len(got.Rows) {
					t.Fatal("directory counts exceed visible rows")
				}
			}
			if len(got.Rows) == 0 || len(got.Rows) == len(rows) {
				t.Fatal("expected a partial page")
			}
			for _, r := range got.Rows {
				start++
				if r.ID != start {
					t.Fatalf("row %d, expected %d", r.ID, start)
				}
			}
			if got.More != (start < len(rows)) || got.More && got.Next != start {
				t.Fatalf("cursor skipped visible results: %d -> %d", start, got.Next)
			}
		}
	}
	big := json.RawMessage(`{"user_id":7,"name":"` + strings.Repeat("<", toolOutputLimit) + `"}`)
	out, err := renderExactPage(&store.DataPage{Source: "users", Total: 2, Limit: 1, Rows: []json.RawMessage{big}})
	if err != nil || utf8.RuneCountInString(out) > toolOutputLimit || !json.Valid([]byte(out)) || !strings.Contains(out, `"row_truncated":true`) || !strings.Contains(out, `"entity_id":"7"`) || !strings.Contains(out, `"next_offset":1`) {
		t.Fatalf("oversized row not marked: %v", err)
	}
}

func TestDomainReadsRejectMisleadingFallbacks(t *testing.T) {
	s := openToolsTestStore(t)
	admin := mkToolsUser(t, s, "admin", true)
	member := mkToolsUser(t, s, "member", false)
	d := Deps{Store: s, TZ: time.UTC}
	for _, tc := range []struct {
		tools     []ai.Tool
		name, raw string
	}{
		{governanceTools(d, member), "list_action_turns", `{"scope":"all"}`},
		{governanceTools(d, admin), "list_action_turns", `{"scope":"whatever"}`},
		{governanceTools(d, admin), "list_system_activity", `{"since_hours":8761}`},
		{governanceTools(d, admin), "list_system_activity", `{"user_id":-1}`},
		{scheduleTools(d, admin), "list_schedules", `{"limit":501}`},
		{campaignTools(d, admin), "list_data_collection_campaigns", `{"limit":101}`},
		{learningTools(d, admin), "list_learning_candidates", `{"limit":101}`},
		{workerTools(d, admin), "list_worker_runs", `{"scope":"unknown"}`},
	} {
		result, err := queryTool(t, tc.tools, tc.name).Handler(t.Context(), json.RawMessage(tc.raw))
		if err != nil || !ToolResultRejected(result) {
			t.Errorf("%s %s: got %s, %v", tc.name, tc.raw, result, err)
		}
	}
	if _, _, message := telegramGroupMessageRange("2026-01-01", 24, time.UTC); message == "" {
		t.Fatal("conflicting date and rolling range")
	}
}

func TestPersonalDayUsesOnlyDeliveredItemsForCursor(t *testing.T) {
	s := openToolsTestStore(t)
	u := mkToolsUser(t, s, "owner", false)
	for i := range 15 {
		title := strings.Repeat("<>&", 40)
		_, err := s.SaveDayEntry(t.Context(), u.ID, store.DayChange{Action: "create", Title: &title}, fmt.Sprint(i))
		if err != nil {
			t.Fatal(err)
		}
	}
	seen := map[int64]bool{}
	for off := 0; off < 15; {
		result := callToolByName(t, dayTools(Deps{Store: s}, u), "my_day", map[string]any{"offset": off})
		var page struct {
			store.DailyWork
			Next int  `json:"next_offset"`
			More bool `json:"has_more"`
		}
		if utf8.RuneCountInString(result) > toolOutputLimit || json.Unmarshal([]byte(result), &page) != nil || page.Total != 15 || len(page.Items) == 0 || page.Next != off+len(page.Items) || page.More != (page.Next < 15) {
			t.Fatalf("inconsistent day page starting at %d, length %d", off, len(result))
		}
		for _, item := range page.Items {
			if seen[item.ID] {
				t.Fatal("repeated item")
			}
			seen[item.ID] = true
		}
		off = page.Next
	}
	if len(seen) != 15 {
		t.Fatalf("saw %d items", len(seen))
	}
}
