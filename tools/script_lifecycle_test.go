package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/perm"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/toolbox"
)

func scriptFixture(name string) map[string]any {
	return map[string]any{"name": name, "description": "将输入整数翻倍", "input_schema": obj(map[string]any{"n": p("integer", "输入")}, "n"), "source": `def run(args): return str(args["n"] * 2)`}
}

func changeScriptState(t *testing.T, ts []ai.Tool, st *store.ScriptTool, turn int64, enabled bool) string {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"id": st.ID, "version": st.Version, "enabled": enabled})
	out, err := scriptAuditFindTool(t, ts, "enable_script_tool").Handler(WithApprovalTurn(t.Context(), 90, turn), raw)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestScriptApprovalVersionAndScope(t *testing.T) {
	ctx := t.Context()
	s := openToolsTestStore(t)
	admin := mkToolsUser(t, s, "admin", true)
	actor := mkToolsUser(t, s, "employee", false)
	d := Deps{Store: s}
	ts := ForUser(d, admin, nil)
	for _, name := range []string{"run_code", "list_capabilities", "search_web", "get_script_tool", "browser_action"} {
		if out := callToolByName(t, ts, "create_script_tool", scriptFixture(name)); !ToolResultRejected(out) {
			t.Fatal("accepted reserved name", name, out)
		}
	}
	draft := scriptFixture("double_integer")
	bad := scriptFixture("bad_schema")
	bad["input_schema"] = map[string]any{"type": "object", "properties": map[string]any{"n": map[string]string{"type": "nonexistent"}}}
	if out := callToolByName(t, ts, "create_script_tool", bad); !ToolResultRejected(out) {
		t.Fatal("invalid schema accepted")
	}
	if out := callToolByName(t, ts, "create_script_tool", draft); ToolResultRejected(out) {
		t.Fatal(out)
	}
	load := func() *store.ScriptTool {
		st, err := s.ScriptToolByName(ctx, "double_integer")
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	st := load()
	if st.Enabled || namesOf(ForUser(d, actor, nil))[st.Name] {
		t.Fatal("draft was exposed")
	}
	detail := callToolByName(t, ts, "get_script_tool", map[string]any{"id": st.ID})
	if !strings.Contains(detail, "def run") || !strings.Contains(detail, "version=1") {
		t.Fatal(detail)
	}
	if namesOf(StripGroupSensitive(ForUser(d, admin, nil)))["get_script_tool"] || namesOf(StripApprovalRequired(ForUser(d, admin, nil)))["enable_script_tool"] {
		t.Fatal("management scope")
	}
	test := func(args map[string]any, expected string) string {
		return callToolByName(t, ts, "test_script_tool", map[string]any{"id": st.ID, "args": args, "expected_output": expected})
	}
	if out := test(map[string]any{}, ""); !ToolResultRejected(out) || load().LastTestOK {
		t.Fatal("missing required parameter", out)
	}
	if out := test(map[string]any{"n": 2}, "5"); !ToolResultRejected(out) || load().LastTestOK {
		t.Fatal("expected result ignored", out)
	}
	if out := test(map[string]any{"n": "2"}, "4"); ToolResultRejected(out) || !load().LastTestOK {
		t.Fatal(out)
	}
	tested := load()
	if out := changeScriptState(t, ts, tested, 1, true); !strings.Contains(out, "pending_approval") || load().Enabled {
		t.Fatal(out)
	}
	// Identical source, different schema. Neither the first test nor the prior
	// human approval can be reused for the newly tested release.
	draft["input_schema"] = obj(map[string]any{"n": p("integer", "整数"), "note": p("string", "说明")}, "n")
	draft["id"] = st.ID
	draft["version"] = tested.Version
	if out := callToolByName(t, ts, "update_script_tool", draft); ToolResultRejected(out) || load().LastTestOK {
		t.Fatal(out)
	}
	if _, err := s.RecordScriptToolTest(ctx, tested, "", "stale", true); !errors.Is(err, store.ErrConflict) {
		t.Fatal("stale test", err)
	}
	if out := test(map[string]any{"n": 4}, "8"); ToolResultRejected(out) {
		t.Fatal(out)
	}
	if out := changeScriptState(t, ts, tested, 2, true); !ToolResultRejected(out) || load().Enabled {
		t.Fatal("previous approval survived edit", out)
	}
	current := load()
	if out := changeScriptState(t, ts, current, 3, true); !strings.Contains(out, "pending_approval") {
		t.Fatal(out)
	}
	if out := changeScriptState(t, ts, current, 4, true); !strings.Contains(out, "已启用") || !load().Enabled {
		t.Fatal(out)
	}
	visible := ForUser(d, actor, nil)
	if out := callToolByName(t, visible, st.Name, map[string]any{"n": 5}); out != "10" {
		t.Fatal(out)
	}
	if info := scriptAuditFindTool(t, visible, st.Name); info.Domain != CapabilityAutomation || info.Effect != ToolEffectExecute {
		t.Fatal("bad domain or effect")
	}
	if namesOf(StripGroupSensitive(visible))[st.Name] || namesOf(ForUser(d, &store.User{IsWorker: true}, nil))[st.Name] {
		t.Fatal("dynamic tool leaked")
	}
	if out := test(map[string]any{"n": 4}, "7"); !ToolResultRejected(out) || load().Enabled {
		t.Fatal("failed test did not disable")
	}
}

func TestScriptCandidateAccessAndRejection(t *testing.T) {
	s := openToolsTestStore(t)
	ctx := t.Context()
	admin := mkToolsUser(t, s, "admin", true)
	ts := ForUser(Deps{Store: s}, admin, nil)
	for i, scope := range []string{"user:1", "worker", "global", "global"} {
		name := fmt.Sprintf("proposal_%d", i)
		candidate, err := s.CreateLearningCandidate(ctx, store.LearningCandidateInput{Kind: store.LearningKindScript, Title: name, Content: "对输入做变换", Scope: scope, SourceType: "tool"})
		if err != nil {
			t.Fatal(err)
		}
		draft := scriptFixture(name)
		draft["candidate_id"] = candidate.ID
		result := callToolByName(t, ts, "create_script_tool", draft)
		if scope != "global" {
			if !ToolResultRejected(result) {
				t.Fatal("expanded private scope", result)
			}
			continue
		}
		if ToolResultRejected(result) {
			t.Fatal(result)
		}
		draft["name"] = name + "_dup"
		if out := callToolByName(t, ts, "create_script_tool", draft); !ToolResultRejected(out) {
			t.Fatal("duplicate draft")
		}
		st, err := s.ScriptToolByName(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		st, err = s.RecordScriptToolTest(ctx, st, "", "ok", true)
		if err != nil {
			t.Fatal(err)
		}
		if c, err := s.LearningCandidateByID(ctx, candidate.ID); err != nil || c.Status != store.LearningStatusPending {
			t.Fatal("published before approval")
		}
		if i == 2 {
			if err := s.RejectLearningCandidate(ctx, candidate.ID, admin.ID); err != nil {
				t.Fatal(err)
			}
			if err := s.SetScriptToolEnabled(ctx, st.ID, st.Version, admin.ID, true); !errors.Is(err, store.ErrConflict) {
				t.Fatal("enabled rejected proposal", err)
			}
			if current, _ := s.ScriptToolByID(ctx, st.ID); current.Enabled {
				t.Fatal("partially activated")
			}
		} else {
			if err := s.SetScriptToolEnabled(ctx, st.ID, st.Version, admin.ID, true); err != nil {
				t.Fatal(err)
			}
			c, err := s.LearningCandidateByID(ctx, candidate.ID)
			if err != nil || c.Status != store.LearningStatusPublished || c.ReviewedBy == nil || *c.ReviewedBy != admin.ID || c.PublishedKnowledgeID != nil {
				t.Fatal("script linked as knowledge", err)
			}
		}
	}
}

func TestLiveReusableSandboxTool(t *testing.T) {
	engine := os.Getenv("NBCO_TEST_TOOLBOX")
	if engine == "" {
		t.Skip("requires an isolated runtime")
	}
	image := os.Getenv("NBCO_TEST_TOOLBOX_IMAGE")
	if image == "" {
		image = "localhost/nbco-toolbox:1"
	}
	ctx := t.Context()
	r, err := toolbox.New(ctx, engine, image)
	if err != nil {
		t.Fatal(err)
	}
	s := openToolsTestStore(t)
	admin := mkToolsUser(t, s, "admin", true)
	actor := mkToolsUser(t, s, "actor", false)
	d := Deps{Store: s, Toolbox: r, FileRoot: t.TempDir()}
	ts := ForUser(d, admin, nil)
	draft := scriptFixture("reusable_calculation")
	draft["source"] = `import json
from openpyxl import Workbook
n=json.load(open("args.json"))["n"]
w=Workbook()
w.active["A1"]=n*2
w.save("output/result.xlsx")
print(n*2)`
	draft["runtime"] = "python"
	draft["packages"] = []string{"openpyxl"}
	if out := callToolByName(t, ts, "create_script_tool", draft); ToolResultRejected(out) {
		t.Fatal(out)
	}
	st, err := s.ScriptToolByName(ctx, "reusable_calculation")
	if err != nil || st.RequiredAction != perm.ActManageWorker {
		t.Fatal(err, st)
	}
	out := callToolByName(t, ts, "test_script_tool", map[string]any{"id": st.ID, "args": map[string]any{"n": 42}})
	if !strings.Contains(out, "84") || !strings.Contains(out, "未保存") || ToolResultRejected(out) {
		t.Fatal(out)
	}
	if files, err := os.ReadDir(d.FileRoot); err != nil || len(files) > 0 {
		t.Fatal("test published output")
	}
	st, err = s.ScriptToolByID(ctx, st.ID)
	if err != nil || st.TestedRuntimeID != r.String() {
		t.Fatal("missing runtime identity", err)
	}
	_ = changeScriptState(t, ts, st, 1, true)
	if out := changeScriptState(t, ts, st, 2, true); !strings.Contains(out, "已启用") {
		t.Fatal(out)
	}
	if namesOf(ForUser(d, actor, nil))[st.Name] {
		t.Fatal("tool visible without grant")
	}
	if err := s.GrantPerm(ctx, store.Grant{Kind: store.KindActive, UserID: actor.ID, Action: perm.ActManageWorker, Target: store.TargetAll, GrantedBy: admin.ID}); err != nil {
		t.Fatal(err)
	}
	tools := ForUser(d, actor, nil)
	out = callToolByName(t, tools, st.Name, map[string]any{"n": 7})
	if !strings.Contains(out, "14") || !strings.Contains(out, "file_id") || !strings.Contains(out, "result.xlsx") {
		t.Fatal(out)
	}
	d.Toolbox = runnerFunc(func(context.Context, toolbox.Request, toolbox.Fetch) (toolbox.Result, error) {
		return toolbox.Result{}, errors.New("test only")
	})
	if namesOf(ForUser(d, actor, nil))[st.Name] {
		t.Fatal("retagged image remained certified")
	}
	d.Toolbox = nil
	if namesOf(ForUser(d, actor, nil))[st.Name] {
		t.Fatal("missing runtime still exposed")
	}
}
