package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

func TestManualModelCheck(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	clear := func() {
		if _, err := db.Pool().Exec(t.Context(), `DELETE FROM kv_state WHERE key=$1`, store.KVAIModel); err != nil {
			t.Error(err)
		}
	}
	clear()
	defer clear()
	admin, other := newTeamClient(t, db, boss), newTeamClient(t, db, member)
	const path = "/api/admin/ai-settings/test"
	const body = `{"model":"primary"}`
	var calls atomic.Int64
	started, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	s := &Server{store: db, llm: LLMConfig{Model: "primary"}}
	s.deps.SubcallAI = func(ctx context.Context, u *store.User, call tools.SubcallRequest) (string, error) {
		if u.ID != boss.ID || u.Name != "" || call.Prompt != "请只回复 OK。" || call.Purpose != "connection_test" ||
			call.MaxOutputTokens != 32 || call.Reasoning != ai.ReasoningDisabled || call.JSONOutput {
			t.Error("unexpected user or prompt in connection check")
		}
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 30*time.Second {
			t.Error("missing upstream deadline")
		}
		switch calls.Add(1) {
		case 1:
			if call.Model != "primary" {
				t.Errorf("initial model %q", call.Model)
			}
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return "", ctx.Err()
			}
			return "private response", nil
		case 2:
			if call.Model != "other" {
				t.Errorf("runtime model %q", call.Model)
			}
			return "", errors.New("private error")
		case 3:
			return "", context.DeadlineExceeded
		default:
			return "   ", nil
		}
	}
	admin.h, other.h = s.Handler(), s.Handler()
	other.request("POST", path, body, "blocked", http.StatusForbidden)
	admin.request("POST", path, body, "", http.StatusPreconditionRequired)
	admin.request("POST", path, `{"model":"other"}`, "stale", http.StatusConflict)
	admin.request("POST", path, `{"model":"primary","prompt":"override"}`, "invalid", http.StatusBadRequest)
	if got := admin.request("GET", "/api/me", "", "", 200); !strings.Contains(got, `"model_observation":null`) || calls.Load() != 0 {
		t.Fatal("opening the app must not test the model")
	}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+admin.token)
	req.Header.Set("Idempotency-Key", "test1")
	done := make(chan struct{})
	w := httptest.NewRecorder()
	go func() {
		defer close(done)
		admin.h.ServeHTTP(w, req)
	}()
	select {
	case <-started:
	case <-done:
		t.Fatalf("test call stopped early, status %d", w.Code)
	case <-time.After(5 * time.Second):
		t.Fatal("call did not start")
	}
	admin.request("POST", path, body, "concurrent", 409)
	close(release)
	<-done
	if got := admin.request("POST", path, body, "test1", 200); w.Code != 200 || strings.TrimSpace(w.Body.String()) != strings.TrimSpace(got) ||
		calls.Load() != 1 || strings.Contains(got, "private") || !strings.Contains(got, `"ok":true`) || !strings.Contains(got, `"route":"api"`) {
		t.Fatalf("expected a single replayable test, status %d calls %d", w.Code, calls.Load())
	}
	if got := other.request("GET", "/api/me", "", "", 200); strings.Contains(got, "model_observation") || strings.Contains(got, "primary") {
		t.Fatal("member received model settings")
	}
	if got := admin.request("GET", "/api/me", "", "", 200); !strings.Contains(got, `"ok":true`) || !strings.Contains(got, `"route":"api"`) {
		t.Fatal("test not reflected in header")
	}
	model := "other"
	if err := db.SetRuntimeAISettings(t.Context(), &model, nil); err != nil {
		t.Fatal(err)
	}
	if got := admin.request("GET", "/api/me", "", "", 200); !strings.Contains(got, `"model_observation":null`) {
		t.Fatal("model change reused a previous result")
	}
	admin.request("POST", path, body, "staleAfterSwitch", 409)
	const next = `{"model":"other"}`
	admin.request("POST", path, next, "test1", 409)
	for i, want := range []string{"访问凭据", "超时", "没有返回可见文字"} {
		raw := admin.request("POST", path, next, want, 200)
		var observed modelObservation
		if err := json.Unmarshal([]byte(raw), &observed); err != nil || observed.OK || observed.Model != model || observed.CheckedAt.IsZero() ||
			!strings.Contains(observed.Message, want) || strings.Contains(raw, "private") || calls.Load() != int64(i+2) {
			t.Errorf("missing %q in sanitized result %s", want, raw)
		}
	}
}

func TestModelFailureHint(t *testing.T) {
	for input, want := range map[string]string{
		"[NodeRunError] exceeds max retries: last error: dial tcp 127.0.0.1:1: connect: connection refused": "无法连接",
		"upstream error: invalid_api_key": "拒绝访问",
		"context deadline exceeded":       "超时",
		"status code: 429":                "限流",
		"model_not_found":                 "未找到模型",
	} {
		msg := modelFailureHint(errors.New(input + " private"))
		if !strings.Contains(msg, want) || strings.Contains(msg, "private") {
			t.Errorf("unexpected hint %q", msg)
		}
	}
}
