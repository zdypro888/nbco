package einoengine

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/config"
)

// Exercise the real shared engine. In particular a disabled reasoning request
// is created inside Eino, after the host has passed the configured effort.
func TestResponsesEffortFollowsEffectiveModel(t *testing.T) {
	for _, tc := range []struct {
		name, initial, override, configured, want string
		reasoning                                 ai.ReasoningMode
	}{
		{"connection_test", "gpt-6.3-astra", "", "medium", "low", ai.ReasoningDisabled},
		{"normal", "gpt-6.3-astra", "", "medium", "medium", ai.ReasoningDefault},
		{"disabled in config", "gpt-6.3-astra", "", "none", "low", ai.ReasoningDefault},
		{"switch into 6.3", "other", "gpt-6.3-astra", "high", "low", ai.ReasoningDisabled},
		{"switch out of 6.3", "gpt-6.3-astra", "other", "medium", "none", ai.ReasoningDisabled},
		{"custom alias", "gpt-6.3-astra-custom", "", "medium", "none", ai.ReasoningDisabled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const prompt = "Return the requested JSON. Keep this literal: \"effort\":\"none\""
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, err := io.ReadAll(r.Body)
				var body struct {
					Model     string
					Reasoning struct{ Effort string }
					Text      struct{ Format struct{ Type string } }
					Max       int `json:"max_output_tokens"`
				}
				if err != nil || json.Unmarshal(b, &body) != nil || r.URL.Path != "/v1/responses" || r.ContentLength != int64(len(b)) {
					t.Error("invalid Responses request")
				}
				if body.Model != cmp.Or(tc.override, tc.initial) || body.Reasoning.Effort != tc.want {
					t.Errorf("got %s effort %q, want %q", body.Model, body.Reasoning.Effort, tc.want)
				}
				if body.Max != 32 || body.Text.Format.Type != "json_object" || !strings.Contains(string(b), `\"effort\":\"none\"`) {
					t.Error("lost output budget, JSON format or input")
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"id":"resp_fixture","object":"response","status":"completed","output":[{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"{\"ok\":true}"}]}],"usage":{"input_tokens":12,"output_tokens":4,"total_tokens":16}}`)
			}))
			defer srv.Close()
			e, err := New(t.Context(), config.AIConfig{
				Provider: "openai", OpenAIAPI: "responses", Model: tc.initial,
				BaseURL: srv.URL + "/v1", APIKey: "fixture",
				ReasoningEffort: tc.configured, MaxCompletionTokens: 8192,
			})
			if err != nil {
				t.Fatal(err)
			}
			got, err := e.RunTurn(t.Context(), &ai.TurnRequest{
				Mode: ai.TurnModeOneShot, SessionID: "subcall:connection_test",
				UserText: prompt, Model: tc.override, Reasoning: tc.reasoning,
				JSONOutput: true, MaxOutputTokens: 32,
			})
			if err != nil || got == nil || got.Text != `{"ok":true}` {
				t.Fatalf("failed to read model reply: %v", err)
			}
		})
	}
}

func TestResponsesSummaryLeavesMainEffortIntact(t *testing.T) {
	var summaries, turns atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Reasoning struct{ Effort string }
			Max       int `json:"max_output_tokens"`
			Stream    bool
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		switch {
		case in.Max == 4096 && in.Reasoning.Effort == "low":
			summaries.Add(1)
		case in.Max == 8192 && in.Reasoning.Effort == "medium":
			turns.Add(1)
		default:
			t.Errorf("unexpected effort or budget: %+v", in)
		}
		const reply = `{"id":"resp_history","object":"response","status":"completed","output":[{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"OK"}]}],"usage":{"input_tokens":16,"output_tokens":3,"total_tokens":19}}`
		if in.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":%s}\n\n", reply)
		} else {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, reply)
		}
	}))
	defer srv.Close()
	e, err := New(t.Context(), config.AIConfig{
		Provider: "openai", OpenAIAPI: "responses", Model: "gpt-6.3-astra",
		BaseURL: srv.URL + "/v1", APIKey: "fixture", ReasoningEffort: "medium",
		SummarizeAfterMessages: 2, MaxCompletionTokens: 8192,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := &ai.TurnRequest{Mode: ai.TurnModeDeep, SessionID: "turn:42", UserText: "Continue the summary."}
	for range 6 {
		req.History = append(req.History, ai.Message{Role: ai.RoleUser, Content: "Earlier question"}, ai.Message{Role: ai.RoleAssistant, Content: "Earlier answer"})
	}
	got, err := e.RunTurn(t.Context(), req)
	if err != nil || got == nil || got.Text != "OK" || summaries.Load() == 0 || turns.Load() != 1 {
		t.Fatalf("summaries=%d main turns=%d err=%v", summaries.Load(), turns.Load(), err)
	}
}

func TestResponsesClientKeepsProtocolBoundaries(t *testing.T) {
	for _, slow := range []bool{false, true} {
		// Stop the turn after the first HTTP timeout. The agent has a
		// separate retry budget and may otherwise retry a transient timeout.
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		var forwarded, requests atomic.Int32
		var timedOut atomic.Bool
		dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { forwarded.Add(1) }))
		defer dest.Close()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			if slow {
				_, _ = io.Copy(io.Discard, r.Body)
				select {
				case <-r.Context().Done():
					timedOut.Store(ctx.Err() == nil)
					cancel()
				case <-time.After(2 * time.Second):
				}
				return
			}
			http.Redirect(w, r, dest.URL, http.StatusTemporaryRedirect)
		}))
		defer srv.Close()
		cfg := config.AIConfig{Provider: "openai", OpenAIAPI: "auto", BaseURL: srv.URL + "/v1", Model: "gpt-6.3-astra", APIKey: "fixture", TimeoutMS: 200}
		e, err := New(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		_, err = e.RunTurn(ctx, &ai.TurnRequest{Mode: ai.TurnModeOneShot, UserText: "hello"})
		if err == nil || requests.Load() != 1 || forwarded.Load() != 0 || timedOut.Load() != slow {
			t.Fatalf("expected timeout or redirect refusal, slow=%t err=%v redirected=%d", slow, err, forwarded.Load())
		}
	}
}
