package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

func TestDurableApprovalToolsRejectUnknownAndChangedArguments(t *testing.T) {
	tool := ai.Tool{Name: "danger", ApprovalRequired: true}
	for _, pending := range [][]ai.ApprovalTool{
		{{InterruptID: "i", ToolName: "missing", Args: json.RawMessage(`{}`)}},
		{{InterruptID: "i", ToolName: "danger", Args: json.RawMessage(`{}`)}, {InterruptID: "i", ToolName: "danger", Args: json.RawMessage(`{}`)}},
		{{InterruptID: "i", ToolName: "danger", Args: json.RawMessage(`invalid`)}},
	} {
		if _, err := durableApprovalTools([]ai.Tool{tool}, pending); err == nil {
			t.Fatal("invalid interrupt accepted")
		}
	}
	pending, err := durableApprovalTools([]ai.Tool{tool}, []ai.ApprovalTool{{InterruptID: "i", ToolName: "danger", Args: json.RawMessage(`{"id":1}`)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := validateResumedTools([]ai.Tool{tool}, pending); err != nil {
		t.Fatal(err)
	}
	changed := tool
	changed.ApprovalBinding = "new-plugin-contract"
	if err := validateResumedTools([]ai.Tool{changed}, pending); err == nil {
		t.Fatal("changed plugin accepted with an older approval")
	}
	bound, err := durableApprovalTools([]ai.Tool{changed}, []ai.ApprovalTool{{InterruptID: "i", ToolName: "danger", Args: pending[0].Args}})
	if err != nil || validateResumedTools([]ai.Tool{changed}, bound) != nil || validateResumedTools([]ai.Tool{tool}, bound) == nil {
		t.Fatal("plugin approval binding", err)
	}
	pending[0].Args = json.RawMessage(`{"id":2}`)
	if err := validateResumedTools([]ai.Tool{tool}, pending); err == nil {
		t.Fatal("changed arguments accepted")
	}
	if err := validateResumedTools(nil, pending); err == nil {
		t.Fatal("revoked tool accepted")
	}
}

func TestNativeRejectionIsNotExecutionEvidence(t *testing.T) {
	step := ai.Step{Kind: ai.StepToolCall, ToolName: "danger", Args: json.RawMessage(`{}`), Result: "arbitrary result", ApprovalRejected: true}
	toolset := []ai.Tool{{Name: "danger", Effect: ai.ToolEffectWrite}}
	res := &ai.TurnResult{Steps: []ai.Step{step}}
	if execution := buildAutomationExecution(toolset, res); execution.SuccessfulToolCalls != 0 || execution.SuccessfulActionCalls != 0 {
		t.Fatalf("execution=%+v", execution)
	}
	if evidence := summarizeToolEvidence(res.Steps); len(evidence) != 1 || evidence[0].HandlerReturned || !evidence[0].Rejected {
		t.Fatalf("evidence=%+v", evidence)
	}
	if _, success := countToolEvidence(res.Steps); success != 0 {
		t.Fatal("rejection counted as success")
	}
	if verifiedMemoryToolEvidence(toolset, res.Steps) != "" {
		t.Fatal("rejection entered learning evidence")
	}
	if outcome := actionTurnOutcome(buildActionAudit("delete", toolset, res), res); outcome != "approval_rejected" {
		t.Fatalf("outcome=%s", outcome)
	}
}

func TestApprovalProgressReplacesUnresolvedCallByIdentity(t *testing.T) {
	previous := &ai.TurnResult{Usage: ai.Usage{InputTokens: 3}, Steps: []ai.Step{
		{Kind: ai.StepToolCall, ToolCallID: "done", ToolName: "read", Result: "evidence"},
		{Kind: ai.StepToolCall, ToolCallID: "waiting", ToolName: "danger", ApprovalPending: true},
	}}
	result := &ai.TurnResult{Usage: ai.Usage{InputTokens: 5}, Steps: []ai.Step{
		{Kind: ai.StepToolCall, ToolCallID: "waiting", ToolName: "danger", Result: ""},
	}}
	previous.ToolExposure = ai.ToolExposure{AgentIterations: 1, ModelCalls: 2, ContextCompactions: 1, PeakToolCount: 1, PeakSchemaChars: 200, PeakTools: []string{"danger"}}
	result.ToolExposure = ai.ToolExposure{AgentIterations: 2, ModelCalls: 3, ContextCompactions: 2, PeakToolCount: 2, PeakSchemaChars: 100, PeakTools: []string{"read", "list"}}
	mergeApprovalProgress(result, previous)
	if x := result.ToolExposure; x.AgentIterations != 3 || x.ModelCalls != 5 || x.ContextCompactions != 3 || x.PeakToolCount != 2 || x.PeakSchemaChars != 200 || len(x.PeakTools) != 1 || x.PeakTools[0] != "danger" {
		t.Fatalf("merged exposure=%+v", x)
	}
	if len(result.Steps) != 2 || result.Steps[1].ApprovalPending || result.Usage.InputTokens != 8 {
		t.Fatalf("merged=%+v", result)
	}
	if total, success := countToolEvidence(result.Steps); total != 2 || success != 2 {
		t.Fatalf("counts=%d %d", total, success)
	}
	previous.Steps[1].ToolCallID = "still-waiting"
	mergeApprovalProgress(result, previous)
	if _, success := countToolEvidence(result.Steps); success != 2 {
		t.Fatal("unresolved pending step counted as success")
	}
}

type approvalLifecycleEngine struct {
	requests []*ai.TurnRequest
}

func (e *approvalLifecycleEngine) Name() string { return "approval-test" }
func (e *approvalLifecycleEngine) RunTurn(ctx context.Context, req *ai.TurnRequest) (*ai.TurnResult, error) {
	e.requests = append(e.requests, req)
	if req.Resume == nil {
		return &ai.TurnResult{EngineSession: "runtime:" + req.SessionID, Usage: ai.Usage{InputTokens: 3},
			PendingApproval: &ai.PendingApproval{CheckPointID: "checkpoint:" + req.SessionID, Tools: []ai.ApprovalTool{{InterruptID: "danger-call", ToolName: "host_danger", Args: json.RawMessage(`{"id":1}`)}}}}, nil
	}
	step := ai.Step{Kind: ai.StepToolCall, ToolName: "host_danger", Args: json.RawMessage(`{"id":1}`)}
	if !req.Resume.Decisions["danger-call"] {
		step.ApprovalRejected = true
	} else {
		for _, tool := range req.Tools {
			if tool.Name == step.ToolName {
				step.Result, _ = tool.Handler(ai.WithToolInvocationKey(ctx, "resume-call"), step.Args)
				break
			}
		}
	}
	return &ai.TurnResult{Text: "finished", EngineSession: req.EngineSession, Steps: []ai.Step{step}, Usage: ai.Usage{InputTokens: 5}}, nil
}

func TestOrchestratorApprovalResumePreservesTurnAndDomainGate(t *testing.T) {
	dsn := os.Getenv("NBCO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("NBCO_TEST_PG_DSN not set")
	}
	ctx := context.Background()
	s, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	conn, err := s.Pool().Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, 7767002); err != nil {
		conn.Release()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, 7767002)
		conn.Release()
	})
	for _, decision := range []string{"approve", "decline", "contract_changed", "removed"} {
		t.Run(decision, func(t *testing.T) {
			approve := decision != "decline"
			u, err := s.CreateUser(ctx, "approval-owner", true, store.Identity{Provider: "test", ExternalID: fmt.Sprintf("approval-%d", time.Now().UnixNano())})
			if err != nil {
				t.Fatal(err)
			}
			cleanupChatTestUser(t, s, u.ID)
			eng := &approvalLifecycleEngine{}
			runs := 0
			extension := TurnExtension{RequireApproval: true, Tools: []ai.Tool{{Name: "host_danger", RequiredAction: "superadmin", ApprovalRequired: true, Effect: ai.ToolEffectWrite,
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "integer"}}, "required": []string{"id"}},
				Handler:     func(context.Context, json.RawMessage) (string, error) { runs++; return "executed", nil }}}}
			o := New(s, eng, tools.Deps{Store: s, TZ: time.UTC}, time.UTC, false, time.Minute)
			reply, err := o.HandleMessageStreamWithExtensionResult(ctx, u, "web:ihtml", "delete", nil, extension)
			if err != nil || reply.PendingApproval == nil || runs != 0 {
				t.Fatalf("pause: %+v %v runs=%d", reply, err, runs)
			}
			turn, _ := s.ConversationTurnByID(ctx, reply.TurnID)
			if turn.Status != "awaiting_approval" || turn.AssistantMessageID != nil || turn.CompletedAt != nil {
				t.Fatalf("premature completion: %+v", turn)
			}
			if !eng.requests[0].RequireApproval || eng.requests[0].PrivateUserID != u.ID {
				t.Fatal("private user or native gate missing")
			}
			// Recreate host ownership as on reconnect; no live session is required.
			o = New(s, eng, tools.Deps{Store: s, TZ: time.UTC}, time.UTC, false, time.Minute)
			pending, err := o.PendingApprovals(ctx, u, "web:ihtml")
			if err != nil || len(pending) != 1 {
				t.Fatalf("restore: %v %v", pending, err)
			}
			var events []ai.Step
			extension.OnEvent = func(step ai.Step) { events = append(events, step) }
			switch decision {
			case "contract_changed":
				extension.Tools[0].ApprovalBinding = "replacement"
			case "removed":
				extension.Tools = nil
			}
			resumed, err := o.ResumeApprovalWithExtension(ctx, u, "web:ihtml", pending[0].ID, map[string]bool{"danger-call": approve}, nil, extension)
			if err != nil || resumed.PendingApproval != nil || resumed.TurnID != reply.TurnID {
				t.Fatalf("resume: %+v %v", resumed, err)
			}
			wantRuns := 0
			if decision == "approve" {
				wantRuns = 1
			}
			if runs != wantRuns {
				t.Fatalf("runs=%d want=%d", runs, wantRuns)
			}
			wantUsage := int64(8)
			if decision == "contract_changed" || decision == "removed" {
				wantUsage = 3
				if len(eng.requests) != 1 || !strings.Contains(resumed.Text, "均未执行") || len(events) != 1 ||
					events[0].ToolName != "host_danger" || !tools.ToolResultRejected(events[0].Result) {
					t.Fatalf("stale approval resumed or lost its outcome: %+v events=%v", resumed, events)
				}
				var grants int
				if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM pending_approvals WHERE user_id=$1`, u.ID).Scan(&grants); err != nil || grants != 0 {
					t.Fatal("unused approvals", grants, err)
				}
			} else if len(eng.requests) != 2 || eng.requests[1].PrivateUserID != u.ID || eng.requests[1].SessionID != eng.requests[0].SessionID || eng.requests[1].InvocationScope != eng.requests[0].InvocationScope || eng.requests[1].EngineSession != turn.EngineSession {
				t.Fatal("resume changed execution identity")
			}
			if _, err := o.ResumeApprovalWithExtension(ctx, u, "web:ihtml", pending[0].ID, map[string]bool{"danger-call": approve}, nil, extension); err == nil {
				t.Fatal("duplicate resume accepted")
			}
			turn, _ = s.ConversationTurnByID(ctx, reply.TurnID)
			if turn.Status != "completed" || turn.ResultText != resumed.Text {
				t.Fatalf("turn=%+v", turn)
			}
			var usage int64
			var calls int
			if err := s.Pool().QueryRow(ctx, `SELECT sum(input_tokens), count(*) FROM ai_usage WHERE conversation_turn_id=$1 AND ((turn_attempt=1 AND phase='main') OR (turn_attempt=2 AND phase='resume'))`, turn.ID).Scan(&usage, &calls); err != nil || usage != wantUsage || calls != len(eng.requests) {
				t.Fatalf("usage=%d err=%v", usage, err)
			}
			messages, _ := s.MessagesAfter(ctx, turn.SessionID, 0, 0)
			if len(messages) != 3 || messages[0].Content != "delete" || !strings.Contains(messages[1].Content, "Authenticated tool consent") || messages[2].Role != "assistant" {
				t.Fatalf("messages=%+v", messages)
			}
		})
	}
}
