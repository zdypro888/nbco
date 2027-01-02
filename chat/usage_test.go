package chat

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

type meteredReplyEngine struct {
	finish string
	calls  int
}

func (*meteredReplyEngine) Name() string { return "eino" }
func (e *meteredReplyEngine) RunTurn(_ context.Context, req *ai.TurnRequest) (*ai.TurnResult, error) {
	e.calls++
	if req.SessionID == "repair-visible-reply" {
		return &ai.TurnResult{Text: "42", FinishReason: e.finish, Usage: ai.Usage{InputTokens: 14, OutputTokens: 3}}, nil
	}
	r := &ai.TurnResult{ModelRoute: "codex", Text: "partial", FinishReason: "length", Usage: ai.Usage{InputTokens: 99, OutputTokens: 4096}}
	if e.finish == "failed" {
		return r, errors.New("failed after metering")
	}
	return r, nil
}

func TestTurnUsageSurvivesRecoveryRejectionAndReplay(t *testing.T) {
	dsn := os.Getenv("NBCO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("set NBCO_TEST_PG_DSN")
	}
	ctx := t.Context()
	s, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	conn, err := s.Pool().Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", 7767002); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", 7767002) }()
	for _, finish := range []string{"stop", "max_tokens", "failed"} {
		t.Run(finish, func(t *testing.T) {
			key := fmt.Sprintf("meter-test-%d", time.Now().UnixNano())
			u, err := s.CreateUser(ctx, "meter", false, store.Identity{Provider: "test", ExternalID: key})
			if err != nil {
				t.Fatal(err)
			}
			cleanupChatTestUser(t, s, u.ID)
			defer func() { _, _ = s.Pool().Exec(ctx, "DELETE FROM ai_usage WHERE user_id=$1", u.ID) }()
			e := &meteredReplyEngine{finish: finish}
			o := NewWithDefaultModel(s, e, tools.Deps{Store: s, TZ: time.UTC}, time.UTC, "unit-model", false, 5*time.Second)
			run := func() (TurnReply, error) {
				return o.HandleMessageResult(WithTurnSourceKey(ctx, key), u, tools.WebChatChannel, "brief answer")
			}
			got, err := run()
			if finish == "failed" {
				if err == nil || e.calls != 1 {
					t.Fatalf("failure swallowed or retried: %+v %v", got, err)
				}
			} else {
				if err != nil || got.Text == "" || (got.Text == "42") != (finish == "stop") {
					t.Fatalf("reply: %+v %v", got, err)
				}
				replay, err := run()
				if err != nil || !replay.Replayed || replay.TurnID != got.TurnID || e.calls != 2 {
					t.Fatalf("unexpected replay: %+v calls=%d %v", replay, e.calls, err)
				}
			}
			var summary string
			err = s.Pool().QueryRow(ctx, `SELECT coalesce(string_agg(concat_ws('/',route,phase,reason,input_tokens,output_tokens),',' ORDER BY id),'')
                 FROM ai_usage WHERE conversation_turn_id=$1 AND user_id=$2 AND model=$3 AND turn_attempt=1`, got.TurnID, u.ID, "unit-model").Scan(&summary)
			want := "codex/main//99/4096"
			if finish != "failed" {
				want += ",api/repair/output_limit/14/3"
			}
			if err != nil || summary != want {
				t.Fatalf("ledger=%q want=%q err=%v", summary, want, err)
			}
		})
	}
}

func TestUsageDistinguishesQuotaAndModelOverride(t *testing.T) {
	for _, tc := range []struct{ code, route, reason string }{
		{"", "api", ""}, {"codex", "codex", ""}, {"api_quota", "api", "quota"}, {"api_quota_retry", "api", "quota_retry"}, {"api_model_override", "api", "model_override"},
	} {
		u := turnUsage(&ai.TurnResult{ModelRoute: tc.code}, "telegram", "same-model", "main", "")
		if u.Route != tc.route || u.Reason != tc.reason {
			t.Errorf("%s => %+v", tc.code, u)
		}
	}
}
