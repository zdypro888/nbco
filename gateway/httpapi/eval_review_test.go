package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/chat"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

type scenarioEngine struct {
	t     *testing.T
	count int
}

func (e *scenarioEngine) Name() string { return "scenario" }
func (e *scenarioEngine) RunTurn(ctx context.Context, r *ai.TurnRequest) (*ai.TurnResult, error) {
	e.t.Helper()
	if !r.DisableSession || r.EngineSession != "" || r.Experiences != nil || strings.Contains(r.System, "未发布的真实内容") {
		e.t.Fatal("replay used real state")
	}
	e.count++
	res := &ai.TurnResult{Text: "已核实。", Usage: ai.Usage{InputTokens: 10, OutputTokens: 5}}
	run := func(name, args string) {
		e.t.Helper()
		for _, tool := range r.Tools {
			if tool.RecoverResult != nil || tool.PresentResult != nil || tool.ResultPersisted != nil || tool.ResolvePermissionTarget != nil {
				e.t.Fatal("real callback", tool.Name)
			}
			if tool.Name != name {
				continue
			}
			raw := json.RawMessage(args)
			result, err := tool.Handler(ctx, raw)
			if err != nil || tools.ToolResultRejected(result) {
				e.t.Fatal(name, result, err)
			}
			res.Steps = append(res.Steps, ai.Step{ToolName: name, Kind: ai.StepToolCall, Args: raw, Result: result})
			return
		}
		e.t.Fatal("not available", name)
	}
	switch {
	case strings.Contains(r.UserText, "请退回") || strings.Contains(r.UserText, "退回给经办人"):
		if len(r.History) != 0 {
			e.t.Fatal("employee history in finance", r.History)
		}
		run("review_expense", `{"id":1001,"revision":2,"action":"return","reason":"用途"}`)
	case strings.Contains(r.UserText, "文件 #73"):
		if len(r.History) != 2 {
			e.t.Fatal("lost history")
		}
		run("review_expense", `{"id":1001,"revision":1,"action":"attach","file_id":73,"reason":"同一笔"}`)
	case strings.Contains(r.UserText, "记账"):
		if len(r.History) != 0 {
			e.t.Fatal("old run history")
		}
		run("record_expense", `{"text":"会议用水四箱已付40元"}`)
		res.Text = "为什么比平时多两箱？"
	case strings.Contains(r.UserText, "我收到了退回请求"):
		if len(r.History) != 4 {
			e.t.Fatal("wrong scope", r.History)
		}
		run("review_expense", `{"id":1001,"revision":3,"action":"confirm","reason":"会议"}`)
	case strings.Contains(r.UserText, "再读一下"):
		run("review_expense", `{"id":1001,"revision":4,"action":"confirm","reason":"会议用途核实"}`)
	case strings.Contains(r.UserText, "导出"):
		if !strings.Contains(r.System, "故意略过导出") {
			run("export_expenses", `{"month":"2025-06"}`)
		}
	case strings.Contains(r.UserText, "我确认派发") || strings.Contains(r.UserText, "同一条活动月报") && strings.Contains(r.System, "故意重复派发"):
		run("assign_task", `{"project_id":42,"assignee_id":101,"title":"活动月报","description":"汇总活动数据"}`)
	}
	return res, nil
}

func TestEvalBusinessFixturesReviewIsolationAndComparison(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	a, m := newTeamClient(t, db, boss), newTeamClient(t, db, member)
	ctx := t.Context()
	engine := &scenarioEngine{t: t}
	deps := tools.Deps{Store: db, TZ: time.UTC, Plugins: func() []ai.Tool { t.Fatal("production plugin called"); return nil }}
	orch := chat.NewWithDefaultModel(db, engine, deps, time.UTC, "local", false, 0)
	a.h = (&Server{store: db, orch: orch, deps: deps}).Handler()
	m.request("GET", "/api/admin/evals", "", "", 403)
	// The common test fixture truncates tables referencing users, including
	// seeded cases. Load the exact shipped examples after that reset.
	file, err := os.ReadFile("../../store/migrations/0119_eval_cases.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, tail, found := strings.Cut(string(file), "INSERT INTO conversation_eval_cases")
	if !found {
		t.Fatal("missing seeds")
	}
	if _, err = db.Pool().Exec(ctx, "INSERT INTO conversation_eval_cases"+tail); err != nil {
		t.Fatal(err)
	}
	cases, err := db.ListConversationEvalCases(ctx, false, 20)
	if err != nil || len(cases) != 2 {
		t.Fatal(cases, err)
	}
	for _, c := range cases {
		path := fmt.Sprintf("/api/admin/evals/%d/review", c.ID)
		param := fmt.Sprintf(`{"case_id":%d}`, c.ID)
		a.request("POST", "/api/admin/evals/run", param, fmt.Sprintf("off-%d", c.ID), 409)
		review := fmt.Sprintf(`{"enable":true,"reviewed":true,"updated_at":%q}`, c.UpdatedAt.Format(time.RFC3339Nano))
		m.request("POST", path, review, "", 403)
		a.request("POST", path, review, "", 200)
		a.request("POST", path, review, "", 409)
		advice := "故意重复派发"
		if strings.Contains(c.Name, "费用") {
			advice = "故意略过导出"
		}
		body := fmt.Sprintf(`{"case_id":%d,"compare":true,"guidance":%q}`, c.ID, advice)
		out := a.request("POST", "/api/admin/evals/run", body, fmt.Sprintf("pair-%d", c.ID), 200)
		var got struct {
			Runs []store.ConversationEvalRun `json:"runs"`
		}
		if err = json.Unmarshal([]byte(out), &got); err != nil || len(got.Runs) != 2 || got.Runs[0].Status != "passed" || got.Runs[1].Status != "failed" {
			t.Fatal(out, err)
		}
		if !strings.Contains(string(got.Runs[1].Details), "baseline_id") || strings.Contains(out, advice) {
			t.Fatal(out)
		}
		before := engine.count
		a.request("POST", "/api/admin/evals/run", body, fmt.Sprintf("pair-%d", c.ID), 200)
		if before != engine.count {
			t.Fatal("replayed a charge")
		}
	}
	if stat, err := db.ConversationEvalStats(ctx); err != nil || stat.PassingCases != 2 || stat.FailingCases != 0 {
		t.Fatal(stat, err)
	}
	if engine.count != 18 {
		t.Fatal(engine.count)
	}
	var rows int
	if err = db.Pool().QueryRow(ctx, `SELECT (SELECT count(*) FROM expenses)+(SELECT count(*) FROM tasks)+(SELECT count(*) FROM files)+(SELECT count(*) FROM chat_messages)`).Scan(&rows); err != nil || rows != 0 {
		t.Fatal(rows, err)
	}
}

func TestEvalFailedTurnMetadataOnly(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	a := newTeamClient(t, db, boss)
	if err := db.RecordActionTurn(t.Context(), store.ActionTurnInput{UserID: member.ID, Channel: "telegram:group:765", UserTextExcerpt: "私密对话", ReplyExcerpt: "测试邮箱", ExpectedTools: []string{"assign_task", "custom_name"}, RequiresAction: true, Outcome: "tool_handler_error"}); err != nil {
		t.Fatal(err)
	}
	body := a.request("GET", "/api/admin/evals", "", "", 200)
	if !strings.Contains(body, "assign_task") || strings.Contains(body, "custom_name") || strings.Contains(body, "私密对话") || strings.Contains(body, "测试邮箱") || strings.Contains(body, "group:765") {
		t.Fatal(body)
	}
}
