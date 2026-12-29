package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

type teamClient struct {
	t     *testing.T
	h     http.Handler
	token string
}

func newTeamClient(t *testing.T, db *store.Store, user *store.User) teamClient {
	t.Helper()
	token, err := db.IssueAPIToken(t.Context(), user.ID)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{store: db, deps: tools.Deps{Store: db, TZ: time.UTC}, fileStorePath: t.TempDir()}
	return teamClient{t, s.Handler(), token}
}

func (c teamClient) request(method, path, body, key string, status int) string {
	c.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+c.token)
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	if w.Code != status {
		c.t.Fatalf("%s %s = %d, want %d", method, path, w.Code, status)
	}
	return w.Body.String()
}

type teamResponse struct {
	Status    string         `json:"status"`
	Result    string         `json:"result"`
	ErrorType string         `json:"error_type"`
	Data      map[string]any `json:"data"`
}

func (c teamClient) tool(name, body, key string) teamResponse {
	c.t.Helper()
	raw := c.request("POST", "/api/tools/"+name, body, key, 200)
	var response teamResponse
	if err := json.Unmarshal([]byte(raw), &response); err != nil {
		c.t.Fatal(err)
	}
	return response
}

func TestWebTeamTools(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	admin := newTeamClient(t, db, boss)
	user := newTeamClient(t, db, member)
	const body = `{"name":"田","role":"设计师"}`
	user.request("POST", "/api/tools/invite_employee", body, "new-member", 404)
	resp := admin.tool("invite_employee", body, "new-member")
	code, _ := resp.Data["invite_code"].(string)
	if resp.Status != "succeeded" || code == "" || !strings.Contains(resp.Result, code) {
		t.Fatal("missing typed result or readable fallback", resp.Status)
	}
	if again := admin.tool("invite_employee", body, "new-member"); again.Data["invite_code"] != code {
		t.Fatal("retry changed the code")
	}
	admin.request("POST", "/api/tools/invite_employee", `{"name":"另一人"}`, "new-member", 409)
	// Machine accounts and long-lived credentials still need a verified second turn.
	for _, name := range []string{"create_worker", "issue_worker_bind_code", "generate_api_token"} {
		admin.request("POST", "/api/tools/"+name, "{}", "not-allowed", 404)
	}
}
