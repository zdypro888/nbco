package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/zdypro888/nbco/evalspec"
	"github.com/zdypro888/nbco/store"
)

type evalRunRequest struct {
	CaseID   int64  `json:"case_id"`
	Compare  bool   `json:"compare,omitempty"`
	Model    string `json:"model,omitempty"`
	Guidance string `json:"guidance,omitempty"`
}

func (s *Server) evalAdmin(w http.ResponseWriter, r *http.Request) *store.User {
	w.Header().Set("Cache-Control", "private, no-store")
	u := s.requireSuper(w, r)
	if u != nil && (u.IsWorker || strings.TrimSpace(r.Header.Get("X-Ihtml-User")) != "") {
		writeJSON(w, 403, map[string]string{"error": "请使用管理员本人账号处理评测"})
		return nil
	}
	return u
}

func (s *Server) validateEvalRequest(r *http.Request, req *evalRunRequest) error {
	req.Model = strings.TrimSpace(req.Model)
	req.Guidance = strings.TrimSpace(req.Guidance)
	if req.CaseID < 0 || req.Compare && req.CaseID == 0 || req.Compare != (req.Model != "" || req.Guidance != "") {
		return errors.New("对照评测需指定一条案例及候选模型或经验")
	}
	if !evalspec.Synthetic(req.Guidance, 2500) {
		return errors.New("请使用 2500 字以内的脱敏经验")
	}
	if req.Model != "" {
		if !validRuntimeModelName(req.Model) {
			return errors.New("请核对候选模型")
		}
		loaded, err := s.loadedRuntimeModels(r.Context())
		if err != nil || !runtimeModelInList(req.Model, loaded.Models) {
			return errors.New("无法确认候选模型在当前服务可用")
		}
	}
	return nil
}

func (s *Server) handleReviewEvalCase(w http.ResponseWriter, r *http.Request) {
	u := s.evalAdmin(w, r)
	if u == nil {
		return
	}
	id, err := parseID(r.PathValue("id"))
	var in struct {
		UpdatedAt time.Time `json:"updated_at"`
		Enable    *bool     `json:"enable"`
		Reviewed  bool      `json:"reviewed"`
	}
	if err != nil || decodeJSON(w, r, &in) != nil || in.Enable == nil || in.UpdatedAt.IsZero() || *in.Enable && !in.Reviewed {
		writeJSON(w, 400, map[string]string{"error": "请先核对案例及脱敏状态"})
		return
	}
	if err = s.store.ReviewEvalCase(r.Context(), u.ID, id, in.UpdatedAt, *in.Enable); err != nil {
		writeJSON(w, 409, map[string]string{"error": "案例已变动或不符合脱敏要求，请刷新后查看"})
		return
	}
	writeJSON(w, 200, map[string]bool{"enabled": *in.Enable})
}
