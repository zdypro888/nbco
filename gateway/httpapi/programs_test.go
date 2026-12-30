package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/perm"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/toolbox"
	"github.com/zdypro888/nbco/tools"
)

type programRunner struct {
	image, output string
	requests      []toolbox.Request
}

func (r *programRunner) String() string { return r.image }
func (r *programRunner) Run(_ context.Context, q toolbox.Request, _ toolbox.Fetch) (toolbox.Result, error) {
	r.requests = append(r.requests, q)
	return toolbox.Result{Stdout: r.output}, nil
}

func TestPersonalProgramReview(t *testing.T) {
	db, admin, author := openAdminAPIFixture(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	reader, err := db.CreateUser(ctx, "reader", false, store.Identity{Provider: "test", ExternalID: "reader"})
	must(err)
	runner := &programRunner{image: "offline-a", output: "wrong"}
	d := tools.Deps{Store: db, Toolbox: runner, FileRoot: t.TempDir()}
	h := (&Server{store: db, deps: d}).Handler()
	tokens := map[int64]string{}
	for _, u := range []*store.User{admin, author, reader} {
		tokens[u.ID], err = db.IssueAPIToken(ctx, u.ID)
		must(err)
	}
	request := func(u *store.User, path string, body any, want int) string {
		t.Helper()
		method := "GET"
		if body != nil {
			method = "POST"
		}
		raw, err := json.Marshal(body)
		must(err)
		req := httptest.NewRequest(method, "/api/me/programs"+path, strings.NewReader(string(raw)))
		req.Header.Set("Authorization", "Bearer "+tokens[u.ID])
		rw := httptest.NewRecorder()
		h.ServeHTTP(rw, req)
		if rw.Code != want || !strings.Contains(rw.Header().Get("Cache-Control"), "no-store") || strings.Contains(rw.Body.String(), "personal run") {
			t.Fatalf("%s: %d %s", path, rw.Code, rw.Body.String())
		}
		return rw.Body.String()
	}
	request(author, "?mode=mine", nil, 403)
	grant := func(u *store.User) {
		must(db.GrantPerm(ctx, store.Grant{Kind: store.KindActive, UserID: u.ID, Action: perm.ActUseToolbox, Target: store.TargetAll, GrantedBy: admin.ID}))
	}
	grant(author)
	grant(reader)
	st, err := db.CreateScriptTool(ctx, store.ScriptTool{Name: fmt.Sprintf("my_%d_summarize", author.ID), Runtime: "python", Source: "print(9)",
		RequiredAction: perm.ActUseToolbox, Description: "汇总模拟数据", Personal: true, CreatedBy: author.ID, InputSchema: []byte(`{"type":"object","properties":{"file_ids":{"type":"array","items":{"type":"integer"}}},"required":["file_ids"]}`)})
	must(err)
	test := func() { st, err = db.RecordScriptToolTest(ctx, st, runner.String(), "personal run", true); must(err) }
	test()
	preview := fmt.Sprintf("?preview=%d", st.ID)
	request(admin, preview, nil, 404)
	request(reader, preview, nil, 404)
	if !strings.Contains(request(author, preview, nil, 200), "print(9)") || !strings.Contains(request(author, "?mode=mine", nil, 200), "summarize") {
		t.Fatal("missing author preview")
	}
	example := map[string]any{"args": map[string]any{}, "sample": "value\n9", "expected": "9"}
	submit := map[string]any{"id": st.ID, "version": st.Version, "confirmed": true, "example": example}
	for _, args := range []any{map[string]any{"file_ids": []int{17}}, map[string]any{"nested": map[string]any{"File_ID": 4}}, map[string]any{"label": "test@example.org"}} {
		example["args"] = args
		request(author, "", submit, 400)
	}
	example["args"] = map[string]any{}
	send := func() string {
		t.Helper()
		submit["version"] = st.Version
		var item struct{ ID int64 }
		must(json.Unmarshal([]byte(request(author, "", submit, 201)), &item))
		return fmt.Sprintf("/%d", item.ID)
	}
	path := send()
	request(author, "", submit, 409)
	request(reader, path, nil, 404)
	if strings.Contains(request(reader, "?mode=history", nil, 200), "summarize") || !strings.Contains(request(admin, "?mode=open", nil, 200), "summarize") {
		t.Fatal("bad scope")
	}
	act := func(u *store.User, action string, rev int, want int, members ...int64) string {
		t.Helper()
		return request(u, path, map[string]any{"action": action, "revision": rev, "confirmed": true, "members": members, "note": "已查看"}, want)
	}
	act(author, "test", 1, 403)
	act(admin, "publish", 1, 409, reader.ID)
	if !strings.Contains(act(admin, "test", 1, 200), `"passed":false`) {
		t.Fatal("missed mismatch")
	}
	if q := runner.requests[0]; len(q.Inputs) != 1 || q.Inputs[0].Name != "sample.csv" || string(q.Inputs[0].Data) != "value\n9" || !strings.Contains(q.ArgsJSON, `"file_ids":[1]`) {
		t.Fatalf("unexpected mock: %+v", q)
	}
	runner.output = "9\n"
	act(admin, "test", 1, 409)
	act(admin, "test", 2, 200)
	if !strings.Contains(request(admin, path, nil, 200), "reader") {
		t.Fatal("missing recipient list")
	}
	runner.image = "offline-b"
	act(admin, "publish", 3, 409, reader.ID)
	runner.image = "offline-a"
	act(admin, "publish", 3, 403)
	act(admin, "publish", 3, 403, reader.ID, reader.ID)
	act(admin, "publish", 3, 200, reader.ID)
	act(admin, "publish", 3, 409, admin.ID)
	if strings.Contains(request(author, path, nil, 200), `"members"`) {
		t.Fatal("recipient list leaked")
	}
	name := store.ShareDefinition(st).Name
	find := func(u *store.User) *ai.Tool {
		for _, tool := range tools.ForUserContext(ctx, d, u, nil) {
			if tool.Name == name {
				return &tool
			}
		}
		return nil
	}
	current := find(reader)
	if current == nil || !current.AuditMetadataOnly || !current.GroupSensitive || find(author) != nil || find(admin) != nil {
		t.Fatal("recipient-only access failed")
	}
	shared, err := db.ScriptToolByName(ctx, name)
	must(err)
	if shared.LastTestResult != "" || shared.Personal || shared.ShareID == 0 {
		t.Fatal("inherited test data")
	}
	if _, err = db.UpdateScriptTool(ctx, shared.ID, *shared); !errors.Is(err, store.ErrConflict) {
		t.Fatal(err)
	}
	if err = db.SetScriptToolEnabled(ctx, shared.ID, shared.Version, admin.ID, false); !errors.Is(err, store.ErrConflict) {
		t.Fatal(err)
	}
	file := func(user *store.User) *store.File {
		raw := []byte(user.Name)
		must(os.WriteFile(filepath.Join(d.FileRoot, user.Name), raw, 0600))
		f, err := db.CreateFile(ctx, &store.File{Source: store.FileSourceToolbox, OriginalName: "data.csv", MIMEType: "text/csv", SizeBytes: int64(len(raw)),
			SHA256: fmt.Sprintf("%x", sha256.Sum256(raw)), StoragePath: user.Name, CreatedBy: &user.ID})
		must(err)
		return f
	}
	execute := func(tool *ai.Tool, f *store.File, ok bool) {
		t.Helper()
		before := len(runner.requests)
		out, err := tool.Handler(ctx, []byte(fmt.Sprintf(`{"file_ids":[%d]}`, f.ID)))
		if (err == nil && !tools.ToolResultRejected(out)) != ok || (len(runner.requests) > before) != ok {
			t.Fatalf("run %v %q %v", ok, out, err)
		}
	}
	yours, mine := file(author), file(reader)
	execute(current, yours, false)
	execute(current, mine, true)
	if !strings.Contains(request(reader, "?mode=mine", nil, 200), name) {
		t.Fatal("shared tool absent")
	}
	must(db.RevokePerm(ctx, admin.ID, store.KindActive, reader.ID, perm.ActUseToolbox, store.TargetAll))
	execute(current, mine, false)
	grant(reader)
	original := path
	st.Source = "print(9) # revision"
	st, err = db.UpdateScriptTool(ctx, st.ID, *st)
	must(err)
	test()
	path = send()
	if !strings.Contains(request(admin, path, nil, 200), `"prior":`) {
		t.Fatal("no previous definition")
	}
	act(admin, "test", 1, 200)
	test()
	act(admin, "publish", 2, 409, reader.ID)
	act(author, "withdraw", 2, 200)
	act(admin, "publish", 3, 409, reader.ID)
	execute(current, mine, true)
	path = send()
	act(admin, "test", 1, 200)
	act(admin, "publish", 2, 200, admin.ID)
	execute(current, mine, false)
	second := find(admin)
	if second == nil || find(reader) != nil || !strings.Contains(request(author, original, nil, 200), "superseded") {
		t.Fatal("bad upgrade")
	}
	execute(second, yours, false)
	act(admin, "stop", 3, 200)
	if find(admin) != nil {
		t.Fatal("stopped still present")
	}
	execute(second, yours, false)
	path = send()
	act(admin, "reject", 1, 200)
	if !strings.Contains(request(author, path, nil, 200), "已查看") {
		t.Fatal("rejection reason missing")
	}
}
