package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/zdypro888/nbco/perm"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/toolbox"
)

func TestScriptDiscoveryBeyondFirstPage(t *testing.T) {
	ctx := t.Context()
	s := openToolsTestStore(t)
	admin := mkToolsUser(t, s, "admin", true)
	viewer := mkToolsUser(t, s, "reader", false)
	const program = `def run(args): return "oldest tool"`
	_, err := s.Pool().Exec(ctx, `INSERT INTO script_tools
		(name,description,runtime,input_schema,source,enabled,created_by,last_test_ok,
		 tested_source_hash,last_test_result,required_action)
		SELECT 'report_'||i,'report','starlark','{"type":"object","properties":{}}',$1,true,$2,true,
		       $3,'private diagnostics',CASE WHEN i>101 THEN 'manage_worker' ELSE '' END
		FROM generate_series(1,105) i ORDER BY i`, program, admin.ID, store.ScriptToolSourceHash(program))
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := s.EnabledScriptCatalog(ctx, viewer.ID, false, nil)
	if err != nil || len(catalog) != 101 || catalog[100].Name != "report_1" ||
		catalog[100].Source != "" || catalog[100].LastTestResult != "" {
		t.Fatal("expected all accessible definitions without code or diagnostics", len(catalog), err)
	}
	ts := ForUser(Deps{Store: s}, viewer, nil)
	if namesOf(ts)["report_102"] || callToolByName(t, ts, "report_1", map[string]any{}) != "oldest tool" {
		t.Fatal("scope or discovery changed with catalog size")
	}
	if _, err := s.Pool().Exec(ctx, `UPDATE script_tools SET source='changed' WHERE name='report_1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := scriptAuditFindTool(t, ts, "report_1").Handler(ctx, json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "已变更") {
		t.Fatal("invocation must validate the loaded source against its tests", err)
	}
}

func TestPersonalScriptLifecycle(t *testing.T) {
	ctx := t.Context()
	s := openToolsTestStore(t)
	admin := mkToolsUser(t, s, "admin", true)
	owner := mkToolsUser(t, s, "owner", false)
	peer := mkToolsUser(t, s, "peer", false)
	d := Deps{Store: s, FileRoot: t.TempDir(), Toolbox: runnerFunc(func(_ context.Context, r toolbox.Request, f toolbox.Fetch) (toolbox.Result, error) {
		if r.Language != "python" || f != nil || !strings.Contains(r.Code, "private-marker") {
			t.Fatal("unexpected runtime or input")
		}
		return toolbox.Result{Stdout: "private-marker 42"}, nil
	})}
	// The same lifecycle can be exercised against a real, networkless container.
	if runtime := os.Getenv("NBCO_TEST_TOOLBOX"); runtime != "" {
		image := os.Getenv("NBCO_TEST_TOOLBOX_IMAGE")
		if image == "" {
			image = "localhost/nbco-toolbox:1"
		}
		var err error
		d.Toolbox, err = toolbox.New(ctx, runtime, image)
		if err != nil {
			t.Fatal(err)
		}
	}
	if namesOf(ForUser(d, owner, nil))["create_script_tool"] {
		t.Fatal("editor visible without grant")
	}
	for _, u := range []*store.User{owner, peer} {
		if err := s.GrantPerm(ctx, store.Grant{Kind: store.KindActive, Action: perm.ActUseToolbox, Target: store.TargetAll, UserID: u.ID, GrantedBy: admin.ID}); err != nil {
			t.Fatal(err)
		}
	}
	ts := ForUser(d, owner, nil)
	names := namesOf(ts)
	if !names["run_code"] || !names["create_script_tool"] || names["browser_action"] || names["create_worker"] || names["run_worker_command"] || namesOf(StripGroupSensitive(ForUser(d, owner, nil)))["create_script_tool"] || namesOf(StripApprovalRequired(ForUser(d, owner, nil)))["enable_script_tool"] {
		t.Fatal("toolbox grant scope")
	}
	draft := func() map[string]any {
		args := scriptFixture("daily_calc")
		args["source"] = `import json
print('private-marker',json.load(open('args.json'))['n']*2)`
		return args
	}
	for k, v := range map[string]any{"scope": "team", "required_action": "none", "candidate_id": 123, "runtime": "starlark"} {
		a := draft()
		a[k] = v
		if out := callToolByName(t, ts, "create_script_tool", a); !ToolResultRejected(out) {
			t.Fatal(k, out)
		}
	}
	if out := callToolByName(t, ts, "get_script_tool", map[string]any{"candidate_id": 1}); !ToolResultRejected(out) {
		t.Fatal(out)
	}
	for _, u := range []*store.User{owner, peer} {
		if out := callToolByName(t, ForUser(d, u, nil), "create_script_tool", draft()); ToolResultRejected(out) || !strings.Contains(out, "仅本人") {
			t.Fatal(out)
		}
	}
	name := fmt.Sprintf("my_%d_daily_calc", owner.ID)
	load := func() *store.ScriptTool {
		v, e := s.ScriptToolByName(ctx, name)
		if e != nil {
			t.Fatal(e)
		}
		return v
	}
	st := load()
	if !st.Personal || st.CreatedBy != owner.ID || st.RequiredAction != perm.ActUseToolbox || st.Runtime != "python" {
		t.Fatal("invalid personal defaults")
	}
	if items, e := s.ListScriptTools(ctx, false, 100); e != nil || len(items) > 0 {
		t.Fatal("personal script in team list", e)
	}
	for _, u := range []*store.User{peer, admin} {
		others := ForUser(d, u, nil)
		if strings.Contains(callToolByName(t, others, "list_script_tools", map[string]any{}), name) {
			t.Fatal("visible to another editor")
		}
		for _, op := range []string{"get_script_tool", "test_script_tool", "update_script_tool"} {
			args := map[string]any{"id": st.ID}
			if op == "update_script_tool" {
				args["version"] = st.Version
				args["source"] = "print(0)"
			}
			if out := callToolByName(t, others, op, args); !ToolResultRejected(out) || strings.Contains(out, "private-marker") {
				t.Fatal(op, out)
			}
		}
		if err := s.SetScriptToolEnabled(ctx, st.ID, st.Version, u.ID, false); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("nonowner could change state", err)
		}
	}
	if out := callToolByName(t, ts, "test_script_tool", map[string]any{"id": st.ID, "args": map[string]any{"n": 21}, "expected_output": "private-marker 42"}); ToolResultRejected(out) {
		t.Fatal(out)
	}
	st = load()
	if !strings.Contains(changeScriptState(t, ts, st, 10, true), "pending_approval") || load().Enabled || !strings.Contains(changeScriptState(t, ts, st, 11, true), "已启用") {
		t.Fatal("confirmation failed")
	}
	for _, u := range []*store.User{peer, admin} {
		if namesOf(ForUser(d, u, nil))[name] {
			t.Fatal("callable by another user")
		}
	}
	current := ForUser(d, owner, nil)
	if out := callToolByName(t, current, name, map[string]any{"n": 21}); !strings.Contains(out, "private-marker 42") {
		t.Fatal(out)
	}
	if items, e := s.ListAuditActivity(ctx, store.AuditActivityFilter{UserID: owner.ID, Limit: 100}); e != nil || len(items) == 0 {
		t.Fatal(e)
	} else {
		for _, item := range items {
			if strings.Contains(string(item.Args)+item.Result, "private-marker") {
				t.Fatal("program leaked to activity feed")
			}
		}
	}
	if err := s.RevokePerm(ctx, admin.ID, store.KindActive, owner.ID, perm.ActUseToolbox, store.TargetAll); err != nil {
		t.Fatal(err)
	}
	for op, args := range map[string]json.RawMessage{
		name:              json.RawMessage(`{"n":21}`),
		"get_script_tool": json.RawMessage(fmt.Sprintf(`{"id":%d}`, st.ID)),
		"run_code":        json.RawMessage(`{"language":"python","code":"print(0)"}`),
	} {
		if namesOf(ForUser(d, owner, nil))[op] {
			t.Fatal("still exposed", op)
		}
		if _, err := scriptAuditFindTool(t, current, op).Handler(ctx, args); !errors.Is(err, store.ErrForbidden) {
			t.Fatal("stale grant", op, err)
		}
	}
}
