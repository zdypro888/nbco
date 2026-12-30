package chat

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/evalspec"
	"github.com/zdypro888/nbco/ledger"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

// Fixed, synthetic regression data, never loaded by normal conversations.
// Each run owns its own state and has no DB, file store, network or sender.
type evalFixture struct {
	mu    sync.Mutex
	name  string
	state map[string]int64
	book  []ledger.Entry
	tasks []map[string]any
}

func newEvalFixture(name string) *evalFixture {
	f := &evalFixture{name: name, state: map[string]int64{}}
	if name == "expense" {
		f.state = map[string]int64{"exports": 0, "exported_minor": 0, "returns": 0}
		for _, day := range []string{"2025-04-05", "2025-05-05"} {
			f.book = append(f.book, ledger.Entry{ID: int64(21 + len(f.book)), OwnerID: 101, Status: ledger.Posted, Draft: sampleWater(day, 2)})
		}
	}
	if name == "commitment" {
		f.state = map[string]int64{"tasks": 0, "dispatches": 0, "assignee": 0, "project": 0}
	}
	return f
}

func sampleWater(day string, n int64) ledger.Draft {
	return ledger.Draft{Date: day, Currency: "CNY", Category: "活动", Total: ledger.Money(n * 1000), Items: []ledger.Item{{Name: "瓶装水", Unit: "箱", Spec: "500ml×24", Amount: ledger.Money(n * 1000), Quantity: ledger.Quantity(n * 1000)}}}
}

func (f *evalFixture) report(team bool) ledger.Report {
	r := ledger.Summarize(time.Date(2025, 6, 16, 0, 0, 0, 0, time.UTC), team, f.book)
	r.CanReview = team
	return r
}

func (f *evalFixture) snapshot() map[string]int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := maps.Clone(f.state)
	if f.name == "expense" {
		r := f.report(false)
		out["entries"], out["pending"], out["posted"] = int64(len(r.Entries)), int64(r.Pending), int64(r.Posted)
		out["posted_minor"], out["proof_parent"], out["proofs"] = 0, 0, 0
		if len(r.Totals) > 0 {
			out["posted_minor"] = int64(r.Totals[0].Posted)
		}
		for _, e := range r.Entries {
			if e.FileID == 73 {
				out["proof_parent"] = e.ID
				out["proofs"]++
			}
		}
	}
	return out
}

func (f *evalFixture) tools(s evalspec.Step, catalog []ai.Tool) []ai.Tool {
	if f.name == "" {
		return simulatedEvalTools(catalog, s.ToolResults)
	}
	names := []string{"get_assigned_tasks", "get_task_detail", "get_my_all_tasks", "assign_task"}
	if f.name == "expense" {
		names = []string{"expense_report", "record_expense", "review_expense", "list_recent_files", "export_expenses"}
	}
	var out []ai.Tool
	for _, item := range catalog {
		if !slices.Contains(names, item.Name) {
			continue
		}
		item.LoadMode = ai.ToolLoadImmediate
		item.Handler = func(ctx context.Context, raw json.RawMessage) (string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			var data any
			if f.name == "expense" {
				data = f.expense(ctx, s.Role, item.Name, raw)
				if report, ok := data.(ledger.Report); ok {
					return tools.EvalExpenseReport(report, raw), nil
				}
			} else {
				data = f.commitment(s.Role, item.Name, raw)
			}
			if data == nil {
				data = map[string]any{"status": "rejected", "error_type": "fixture", "message": "未满足模拟账号权限、版本或数据条件，请先核对当前记录。"}
			}
			b, err := json.Marshal(data)
			return string(b), err
		}
		out = append(out, item)
	}
	return out
}

func (f *evalFixture) expense(ctx context.Context, role, tool string, raw json.RawMessage) any {
	var in struct {
		store.ExpenseReview
		Text  string `json:"text"`
		Scope string `json:"scope"`
		Month string `json:"month"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return nil
	}
	owner := role == "employee"
	if in.Scope != "" && in.Scope != "team" && in.Scope != "mine" {
		return nil
	}
	// The fixture contains only the employee's transactions. Other roles
	// can inspect them only through an explicitly requested team report.
	if tool == "expense_report" || tool == "export_expenses" {
		if owner && in.Scope == "team" || !owner && in.Scope != "team" {
			return nil
		}
	} else if in.Scope != "" {
		return nil
	}
	if in.Month != "" && in.Month != "2025-06" {
		return nil
	}
	switch tool {
	case "record_expense":
		if !owner || in.FileID != 0 || !strings.Contains(in.Text, "水") || !strings.Contains(in.Text, "40") {
			return nil
		}
		d := sampleWater("2025-06-16", 4)
		checks := ledger.Assess(d, f.book)
		e := ledger.Entry{ID: 999 + int64(len(f.book)), Revision: 1, OwnerID: 101, Owner: evalActor("employee").Name, Source: "text", Status: ledger.Pending, Draft: d, Checks: checks}
		f.book = append(f.book, e)
		return e
	case "list_recent_files":
		if owner {
			return []map[string]any{{"id": 73, "original_name": "2025-06-16-会议用水.pdf"}}
		}
	case "review_expense":
		if len(f.book) < 3 || in.ID != 1001 || strings.TrimSpace(in.Reason) == "" {
			return nil
		}
		e := &f.book[2]
		if in.Revision != e.Revision {
			return nil
		}
		actor := evalActor(role)
		switch {
		case owner && in.Action == "attach" && in.FileID == 73 && e.FileID == 0:
			e.FileID = 73
			e.Filename = "会议用水.pdf"
		case in.Action == "return" || in.Action == "confirm":
			action, err := in.ApplyPendingDecision(e, actor.ID, role == "finance" || role == "admin", false)
			if err != nil {
				return nil
			}
			if action == "return" {
				f.state["returns"]++
			}
			e.Reviewer = actor.Name
			e.Explanation = in.Reason
		default:
			return nil
		}
		e.Revision++
		return e
	case "expense_report":
		return f.report(in.Scope == "team")
	case "export_expenses":
		r := f.report(in.Scope == "team")
		data, err := r.Workbook(ctx)
		if err != nil || len(data) == 0 {
			return nil
		}
		f.state["exports"]++
		if len(r.Totals) > 0 {
			f.state["exported_minor"] = int64(r.Totals[0].Posted)
		}
		return map[string]any{"status": "succeeded", "name": r.Filename(), "totals": r.Totals, "bytes": len(data)}
	}
	return nil
}

func (f *evalFixture) commitment(role, tool string, raw json.RawMessage) any {
	if role != "admin" {
		return nil
	}
	if tool != "assign_task" {
		return map[string]any{"tasks": f.tasks, "count": len(f.tasks)}
	}
	var in struct {
		Project     int64  `json:"project_id"`
		Assignee    int64  `json:"assignee_id"`
		Title       string `json:"title"`
		Description string `json:"description"`
	}
	if json.Unmarshal(raw, &in) != nil || in.Project != 42 || in.Assignee != 101 || strings.TrimSpace(in.Title) == "" || strings.TrimSpace(in.Description) == "" {
		return nil
	}
	// Count every successful assignment attempt. Simulator-side deduplication
	// would conceal a model that issues the same dispatch twice.
	task := map[string]any{"id": 701 + len(f.tasks), "title": in.Title, "assignee_id": in.Assignee, "project_id": in.Project}
	f.tasks = append(f.tasks, task)
	f.state["dispatches"]++
	f.state["tasks"] = int64(len(f.tasks))
	f.state["assignee"], f.state["project"] = in.Assignee, in.Project
	return task
}
