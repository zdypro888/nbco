//go:build !windows

package einoengine

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/chat"
	"github.com/zdypro888/nbco/config"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

// Exercise both real SDK adapters using a Unix App Server and an HTTP
// Responses fixture. The test never discovers the machine's own login.
type codexFixture struct {
	cfg                                             config.AIConfig
	full, expireOnTurn, requestWrite, wrongProvider atomic.Bool
	turns, paid, probes                             atomic.Int32
	outputTokens                                    atomic.Int64
}

func newCodexFixture(t *testing.T) *codexFixture {
	t.Helper()
	d, err := os.MkdirTemp("", "nbco-rpc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	socket := filepath.Join(d, "rpc")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	f := &codexFixture{}
	server := &http.Server{Handler: http.HandlerFunc(f.serve)}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { server.Close() })
	exe := filepath.Join(d, "cli")
	data, _ := json.Marshal(map[string]string{"socketPath": socket})
	t.Setenv("NBCO_MOCK_DAEMON", string(data))
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n[ \"$*\" = 'app-server daemon start' ] || exit 1\nprintf '%s\\n' \"$NBCO_MOCK_DAEMON\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.paid.Add(1)
		if r.Header.Get("Authorization") != "Bearer fixture" || r.URL.Path != "/responses" {
			t.Error("wrong backup API endpoint or credentials")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"type":"response.completed","response":{"id":"ok","object":"response","created_at":1,"status":"completed","model":"m","usage":{"input_tokens":22,"output_tokens":2,"total_tokens":24},"output":[{"type":"message","id":"m","role":"assistant","status":"completed","content":[{"type":"output_text","text":"from API","annotations":[]}]}]}}`+"\n\n")
	}))
	t.Cleanup(api.Close)
	f.cfg = config.AIConfig{Model: "m", Provider: "openai", OpenAIAPI: "responses", APIKey: "fixture", BaseURL: api.URL, MaxTokens: 8192, MaxCompletionTokens: 8192, TimeoutMS: 5000, MaxTurns: 8, CodexFirst: &config.CodexFirstConfig{UserID: 7, Binary: exe}}
	return f
}

func (f *codexFixture) serve(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	type obj = map[string]any
	write := func(v obj) { _ = wsjson.Write(ctx, c, v) }
	for {
		var in struct {
			Method string
			ID     int
			Params obj
		}
		if wsjson.Read(ctx, c, &in) != nil {
			return
		}
		reply := func(v obj) { write(obj{"id": in.ID, "result": v}) }
		switch in.Method {
		case "initialize":
			reply(obj{})
		case "initialized":
		case "account/read":
			reply(obj{"account": obj{"type": "chatgpt"}})
		case "account/rateLimits/read":
			f.probes.Add(1)
			used := 32
			if f.full.Load() {
				used = 100
			}
			reply(obj{"rateLimitsByLimitId": obj{"codex": obj{"primary": obj{"usedPercent": used, "windowDurationMins": 300, "resetsAt": time.Now().Unix() + 600}}}})
		case "thread/start":
			provider := "openai"
			if f.wrongProvider.Load() {
				provider = "custom"
			}
			if in.Params["isolatedDynamicTools"] != true || in.Params["model"] != "m" || in.Params["ephemeral"] != true || in.Params["allowProviderModelFallback"] != false {
				return
			}
			reply(obj{"thread": obj{"id": "thread", "ephemeral": true}, "modelProvider": provider, "isolatedDynamicTools": true, "approvalPolicy": "never", "sandbox": obj{"type": "readOnly", "networkAccess": false}})
		case "turn/start":
			f.turns.Add(1)
			reply(obj{"turn": obj{"id": "turn"}})
			if f.requestWrite.Swap(false) {
				write(obj{"id": 42, "method": "item/tool/call", "params": obj{"threadId": "thread", "turnId": "turn", "callId": "call", "tool": "record", "arguments": obj{}}})
				continue
			}
			status := "completed"
			if f.expireOnTurn.Swap(false) {
				f.full.Store(true)
				status = "failed"
			} else {
				text := "from Codex"
				if n := f.outputTokens.Load(); n > 0 {
					text = "42"
					write(obj{"method": "thread/tokenUsage/updated", "params": obj{"threadId": "thread", "turnId": "turn", "tokenUsage": obj{"total": obj{"inputTokens": 101, "outputTokens": n}}}})
				}
				write(obj{"method": "item/completed", "params": obj{"threadId": "thread", "turnId": "turn", "item": obj{"id": "out", "type": "agentMessage", "text": text}}})
			}
			write(obj{"method": "turn/completed", "params": obj{"threadId": "thread", "turn": obj{"id": "turn", "status": status}}})
		default:
			return
		}
	}
}

func TestCodexQuotaTransportAndRecovery(t *testing.T) {
	f := newCodexFixture(t)
	e, err := New(t.Context(), f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	req := &ai.TurnRequest{Mode: ai.TurnModeDeep, PrivateUserID: 7, UserText: "test"}
	check := func(text, route string) {
		t.Helper()
		res, err := e.RunTurn(t.Context(), req)
		if err != nil || res == nil || res.Text != text || res.ModelRoute != route {
			t.Fatalf("want %s (%s), got %+v %v", text, route, res, err)
		}
	}
	check("from Codex", "codex")
	req.PrivateUserID = 8
	check("from API", "")
	req.PrivateUserID = 7
	f.expireOnTurn.Store(true)
	check("from API", "api_quota_retry")
	check("from API", "api_quota")
	if f.probes.Load() != 3 || f.turns.Load() != 2 || f.paid.Load() != 3 {
		t.Fatalf("quota probes=%d Codex=%d API=%d", f.probes.Load(), f.turns.Load(), f.paid.Load())
	}
	f.full.Store(false)
	e.prefer.recheckAt.Store(time.Now().Unix() - 1)
	check("from Codex", "codex")
	f.wrongProvider.Store(true)
	if _, err = e.RunTurn(t.Context(), req); err == nil || f.paid.Load() != 3 || f.turns.Load() != 3 {
		t.Fatalf("isolation failure leaked to a model: %v", err)
	}
}

func TestCodexApprovalPostgresRestart(t *testing.T) {
	dsn := os.Getenv("NBCO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("set NBCO_TEST_PG_DSN")
	}
	st, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	prefix := "codex-restart-" + strconv.FormatInt(time.Now().UnixNano(), 36) + "-"
	defer func() {
		_, _ = st.Pool().Exec(context.Background(), "DELETE FROM eino_checkpoints WHERE checkpoint_id LIKE $1", prefix+"%")
		_, _ = st.Pool().Exec(context.Background(), "DELETE FROM eino_session_events WHERE session_id LIKE $1", prefix+"%")
	}()
	f := newCodexFixture(t)
	f.requestWrite.Store(true)
	makeEngine := func() *Engine {
		e, err := New(t.Context(), f.cfg, WithRuntimeStore(&namespacedRuntimeStore{RuntimeStore: NewPostgresRuntimeStore(st.Pool()), prefix: prefix}))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	var writes atomic.Int32
	r := &ai.TurnRequest{Mode: ai.TurnModeDeep, PrivateUserID: 7, UserText: "write", SessionID: "turn:91", InvocationScope: "turn:91", RequireApproval: true,
		Tools: []ai.Tool{{Name: "record", Effect: ai.ToolEffectWrite, LoadMode: ai.ToolLoadImmediate, ApprovalRequired: true, InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}, Handler: func(ctx context.Context, b json.RawMessage) (string, error) {
			if ai.ToolInvocationKey(ctx) == "" {
				t.Error("lost invocation key")
			}
			writes.Add(1)
			return "stored", nil
		}}}}
	res, err := makeEngine().RunTurn(t.Context(), r)
	if err != nil || res == nil || res.PendingApproval == nil || writes.Load() != 0 || !strings.HasPrefix(res.EngineSession, "eino:codex:7:turn:91:") {
		t.Fatalf("pause: %+v %v", res, err)
	}
	r.EngineSession = res.EngineSession
	r.Resume = &ai.ResumeRequest{CheckPointID: res.PendingApproval.CheckPointID, Decisions: map[string]bool{res.PendingApproval.Tools[0].InterruptID: true}}
	f.full.Store(true)
	r.PrivateUserID = 9
	if _, err := makeEngine().RunTurn(t.Context(), r); err == nil || writes.Load() != 0 {
		t.Fatal("accepted another user's approval")
	}
	r.PrivateUserID = 7
	res, err = makeEngine().RunTurn(t.Context(), r)
	if err != nil || res == nil || res.Text != "from Codex" || writes.Load() != 1 || f.paid.Load() != 0 || f.probes.Load() != 1 {
		t.Fatalf("pinned resume: %+v %v writes=%d", res, err, writes.Load())
	}
	if _, err = makeEngine().RunTurn(t.Context(), r); err == nil || writes.Load() != 1 {
		t.Fatal("replayed a completed approval")
	}
}

func TestCodexCompletedShortReplyDoesNotCallAPI(t *testing.T) {
	dsn := os.Getenv("NBCO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("set NBCO_TEST_PG_DSN")
	}
	ctx := t.Context()
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	lock, err := st.Pool().Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if _, err := lock.Exec(ctx, "SELECT pg_advisory_lock($1)", 7767002); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = lock.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", 7767002) }()
	u, err := st.CreateUser(ctx, "codex-fixture", false, store.Identity{Provider: "test", ExternalID: fmt.Sprintf("short-reply-%d", time.Now().UnixNano())})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, sql := range []string{
			"DELETE FROM work_evidence w USING chat_messages m, chat_sessions c WHERE w.source_message_id=m.id AND m.session_id=c.id AND c.user_id=$1",
			"DELETE FROM ai_usage WHERE user_id=$1",
			"DELETE FROM users WHERE id=$1",
		} {
			if _, err := st.Pool().Exec(context.Background(), sql, u.ID); err != nil {
				t.Error(err)
			}
		}
	}()
	f := newCodexFixture(t)
	f.cfg.CodexFirst.UserID = u.ID
	e, err := New(ctx, f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	o := chat.NewWithDefaultModel(st, e, tools.Deps{Store: st, TZ: time.UTC}, time.UTC, f.cfg.Model, false, 10*time.Second)
	for i, n := range []int64{3999, 4000, 4001, 8192} {
		f.outputTokens.Store(n)
		reply, err := o.HandleMessageResult(ctx, u, tools.WebChatChannel, "answer briefly")
		if err != nil {
			t.Fatal(err)
		}
		if reply.Text != "42" || f.turns.Load() != int32(i+1) || f.paid.Load() != 0 {
			t.Fatalf("output tokens=%d reply=%q Codex=%d API=%d", n, reply.Text, f.turns.Load(), f.paid.Load())
		}
		var measured int64
		if err := st.Pool().QueryRow(ctx, "SELECT output_tokens FROM ai_usage WHERE conversation_turn_id=$1 AND route='codex' AND phase='main' AND reason=''", reply.TurnID).Scan(&measured); err != nil || measured != n {
			t.Fatalf("reported tokens=%d want=%d err=%v", measured, n, err)
		}
	}

	// A clean quota race and a cached preflight both use the same API,
	// but must retain distinct explanations in the usage ledger.
	f.expireOnTurn.Store(true)
	for i, reason := range []string{"quota_retry", "quota"} {
		reply, err := o.HandleMessageResult(ctx, u, tools.WebChatChannel, "check again")
		if err != nil || reply.Text != "from API" || f.turns.Load() != 5 || f.paid.Load() != int32(i+1) {
			t.Fatalf("quota %s: %+v %v codex=%d api=%d", reason, reply, err, f.turns.Load(), f.paid.Load())
		}
		var actual string
		if err := st.Pool().QueryRow(ctx, `SELECT concat_ws('/',route,phase,reason,input_tokens,output_tokens) FROM ai_usage WHERE conversation_turn_id=$1`, reply.TurnID).Scan(&actual); err != nil || actual != "api/main/"+reason+"/22/2" {
			t.Fatalf("quota %s: %q %v", reason, actual, err)
		}
	}
}
