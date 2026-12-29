package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/store"
)

func TestWebBootstrapAndInvite(t *testing.T) {
	db, _, _ := openAdminAPIFixture(t)
	ctx := t.Context()
	if _, err := db.Pool().Exec(ctx, "TRUNCATE users RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	h := (&Server{store: db}).Handler()
	request := func(method, path, key, body string, status int) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s = %d, cache %q", method, path, w.Code, w.Header().Get("Cache-Control"))
		}
		return strings.TrimSpace(w.Body.String())
	}
	const setup = "/api/bootstrap"
	const join = "/api/join"
	if got := request("GET", setup, "", "", 200); got != `{"required":true}` {
		t.Fatal(got)
	}
	ownerToken := strings.Repeat("a1", 24)
	create := fmt.Sprintf(`{"name":"林","access_token":%q}`, ownerToken)
	request("POST", setup, "", create, 428)
	first := request("POST", setup, "setup", create, 200)
	if replay := request("POST", setup, "setup", create, 200); first != replay {
		t.Fatal("same bootstrap request gave different results")
	}
	request("POST", setup, "another", create, 409)
	owner, err := db.UserByAPIToken(ctx, ownerToken)
	if err != nil || !owner.IsSuperadmin {
		t.Fatal("initial account missing", err)
	}
	if got := request("GET", setup, "", "", 200); got != `{"required":false}` {
		t.Fatal(got)
	}
	invite, err := db.CreateBindInvite(ctx, owner.ID, time.Hour, "陈果", "产品经理", "")
	if err != nil {
		t.Fatal(err)
	}
	memberToken := strings.Repeat("b2", 24)
	body := func(code, token string) string {
		return fmt.Sprintf(`{"code":%q,"name":"用户","access_token":%q}`, code, token)
	}
	valid := body(invite.Key, memberToken)
	request("POST", join, "", valid, 428)
	request("POST", join, "member", valid+"{}", 400)
	request("POST", join, "member", body(invite.Key, "bad"), 400)
	request("POST", join, "member", body("wbc_invalid", memberToken), 409)
	// A duplicate candidate must roll back the user, identity and invite use.
	request("POST", join, "member", body(invite.Key, ownerToken), 409)
	joined := request("POST", join, "member", valid, 200)
	if !json.Valid([]byte(joined)) || !strings.Contains(joined, "陈果") || strings.Contains(joined, memberToken) || strings.Contains(joined, invite.Key) {
		t.Fatal("join response must only include the new user's public profile")
	}
	if replay := request("POST", join, "member", valid, 200); replay != joined {
		t.Fatal("wrong replay")
	}
	request("POST", join, "member", body(invite.Key, strings.Repeat("c3", 24)), 409)
	request("POST", join, "other", valid, 409)
	member, err := db.UserByAPIToken(ctx, memberToken)
	if err != nil || member.IsSuperadmin || member.IsWorker || member.Info["role"] != "产品经理" {
		t.Fatal("wrong invite profile", err)
	}
	var count int
	if err := db.Pool().QueryRow(ctx, "SELECT COUNT(*) FROM users").Scan(&count); err != nil || count != 2 {
		t.Fatal("unexpected partial accounts", count, err)
	}
	if err := db.RevokeAPIToken(ctx, member.ID); err != nil {
		t.Fatal(err)
	}
	request("POST", join, "member", valid, 409)
	if _, err := db.UserByAPIToken(ctx, memberToken); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("replayed join restored revoked token", err)
	}
	expired, err := db.CreateBindKey(ctx, owner.ID, -time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	request("POST", join, "expired", body(expired.Key, memberToken), 409)
}

func TestDesignatedTelegramAdminsReserveSetup(t *testing.T) {
	db, _, _ := openAdminAPIFixture(t)
	ctx := t.Context()
	if _, err := db.Pool().Exec(ctx, "TRUNCATE users RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		telegram string
		listed   bool
		reserved bool
	}{{"", true, false}, {"configured", false, false}, {"configured", true, true}} {
		s := &Server{store: db, telegramToken: tc.telegram}
		s.UseTelegramAdmins(tc.listed)
		h := s.Handler()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/api/bootstrap", nil))
		var status map[string]bool
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &status) != nil ||
			status["via_telegram"] != tc.reserved || status["required"] == tc.reserved {
			t.Fatal(tc, w.Code, w.Body.String())
		}
		if !tc.reserved {
			continue
		}
		req := httptest.NewRequest("POST", "/api/bootstrap", strings.NewReader(
			fmt.Sprintf(`{"name":"新用户","access_token":%q}`, strings.Repeat("ac", 24))))
		req.Header.Set("Idempotency-Key", "first")
		w = httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if exists, err := db.HasSuperadmin(ctx); w.Code != 403 || exists || err != nil {
			t.Fatal(w.Code, exists, err)
		}
		if _, err := db.CreateUser(ctx, "管理员", true, store.Identity{Provider: "telegram", ExternalID: "15", ChatRef: "15"}); err != nil {
			t.Fatal(err)
		}
		w = httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/api/bootstrap", nil))
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"required":false}` {
			t.Fatal(w.Body.String())
		}
	}
	for _, name := range []string{"", "小\n王", "小\x00王", strings.Repeat("李", 81)} {
		if validSignupName(name) {
			t.Errorf("unexpectedly accepted %q", name)
		}
	}
	if !validSignupName(strings.Repeat("李", 80)) {
		t.Error("expected 80 unicode characters")
	}
}

func TestBootstrapStatusUnavailable(t *testing.T) {
	w := httptest.NewRecorder()
	(&Server{}).Handler().ServeHTTP(w, httptest.NewRequest("GET", "/api/bootstrap", nil))
	if w.Code != 503 || strings.Contains(w.Body.String(), "required") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestEmployeeInvitationConcurrentChannels(t *testing.T) {
	db, boss, _ := openAdminAPIFixture(t)
	ctx := t.Context()
	for i := range 6 {
		invite, err := db.CreateBindKey(ctx, boss.ID, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		results := make(chan error, 2)
		id := fmt.Sprint(i)
		go func() {
			<-start
			_, _, err := db.BindUserWithKey(ctx, invite.Key, "小林", store.Identity{Provider: "telegram", ExternalID: id})
			results <- err
		}()
		go func() {
			<-start
			_, _, err := db.JoinWithAPIToken(ctx, invite.Key, "小林", id, fmt.Sprintf("%048x", i+1))
			results <- err
		}()
		close(start)
		first, second := <-results, <-results
		if first == nil {
			first, second = second, first
		}
		if !errors.Is(first, store.ErrNotFound) || second != nil {
			t.Fatal(first, second)
		}
	}
}
