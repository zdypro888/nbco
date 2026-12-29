package httpapi

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zdypro888/nbco/store"
)

const bootstrapMaxBody = 16 << 10

// UseTelegramAdmins reserves first setup for the configured Telegram identities. The HTTP
// server doesn't need the IDs and must not expose them on the sign-in page.
func (s *Server) UseTelegramAdmins(configured bool) {
	s.telegramBootstrap = configured && s.telegramToken != ""
}

func validSignupName(name string) bool {
	return name != "" && utf8.RuneCountInString(name) <= 80 && !strings.ContainsAny(name, "\n\r\x00")
}

// The login page only needs to know which entry point to offer. The write
// path rechecks eligibility under the same transaction lock as Telegram.
func (s *Server) handleBootstrapStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if s.store != nil {
		if exists, err := s.store.HasSuperadmin(ctx); err == nil {
			if !exists && s.telegramBootstrap {
				writeJSON(w, http.StatusOK, map[string]bool{"required": false, "via_telegram": true})
				return
			}
			writeJSON(w, http.StatusOK, map[string]bool{"required": !exists})
			return
		}
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "暂时无法检查初始化状态，请稍后重试。"})
}

func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.telegramBootstrap {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "请由已指定的管理员私聊 Telegram 机器人，发送 /start 完成首次设置。"})
		return
	}
	var req struct {
		Name        string `json:"name"`
		AccessToken string `json:"access_token"`
	}
	if err := decodeJSONLimit(w, r, &req, bootstrapMaxBody); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name 必填"})
		return
	}
	name := strings.TrimSpace(req.Name)
	if !validSignupName(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请填写姓名，限单行 1 到 80 个字。"})
		return
	}
	requestKey, err := requestIdempotencyKey(r, true)
	if err != nil {
		writeHTTPActionClaimError(w, err, nil)
		return
	}
	accessToken := strings.TrimSpace(req.AccessToken)
	decoded, decodeErr := hex.DecodeString(accessToken)
	if decodeErr != nil || len(decoded) != 24 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "access_token 必须是客户端预生成的 48 位十六进制随机值"})
		return
	}
	externalID := "bootstrap:" + httpActionKey(0, "bootstrap", requestKey)
	ident := store.Identity{
		Provider:   "api",
		ExternalID: externalID,
		ChatRef:    "api:" + externalID,
	}
	u, token, err := s.store.BootstrapSuperadminWithAPITokenCandidate(r.Context(), name, ident, accessToken)
	if errors.Is(err, store.ErrConflict) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "系统已有活跃超级管理员"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "初始化失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user": map[string]any{
			"id": u.ID, "name": u.Name, "is_superadmin": u.IsSuperadmin,
		},
		"token": token,
		"usage": fmt.Sprintf("Authorization: Bearer %s", token),
	})
}

func (s *Server) handleJoin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		Name        string `json:"name"`
		Code        string `json:"code"`
		AccessToken string `json:"access_token"`
	}
	if err := decodeJSONLimit(w, r, &req, bootstrapMaxBody); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请检查姓名和邀请码。"})
		return
	}
	name := strings.TrimSpace(req.Name)
	if !validSignupName(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请填写姓名，限单行 1 到 80 个字。"})
		return
	}
	requestKey, err := requestIdempotencyKey(r, true)
	if err != nil {
		writeHTTPActionClaimError(w, err, nil)
		return
	}
	if decoded, err := hex.DecodeString(strings.TrimSpace(req.AccessToken)); err != nil || len(decoded) != 24 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "access_token 必须是客户端预生成的 48 位十六进制随机值"})
		return
	}
	u, inviter, err := s.store.JoinWithAPIToken(r.Context(), req.Code, name, httpActionKey(0, "join", requestKey), req.AccessToken)
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrConflict) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "邀请码无效、已使用或已过期。已加入的成员请用保存的 Token 登录，或向管理员申请新邀请。"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "暂时无法加入，请保留当前页面并重试。"})
		return
	}
	if s.bus != nil {
		s.bus.EnqueueRequiredOnce(fmt.Sprintf("employee-joined:%d", u.ID), "员工加入", inviter,
			fmt.Sprintf("新员工「%s」刚通过你的邀请从网页加入公司。", u.Name))
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": map[string]any{"id": u.ID, "name": u.Name}})
}
