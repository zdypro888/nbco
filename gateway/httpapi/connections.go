package httpapi

import (
	"errors"
	"net/http"

	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

func (s *Server) handleConnections(w http.ResponseWriter, r *http.Request) {
	u := s.extensionActor(w, r, false)
	if u == nil {
		return
	}
	views, err := tools.ConnectionViews(r.Context(), s.deps, u)
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "暂时无法读取账号授权"})
		return
	}
	writeJSON(w, 200, map[string]any{"connections": views})
}

func (s *Server) handleConnectionDecision(w http.ResponseWriter, r *http.Request) {
	u := s.extensionActor(w, r, false)
	if u == nil {
		return
	}
	var in struct {
		Name      string `json:"name"`
		Enable    *bool  `json:"enable"`
		Confirmed bool   `json:"confirmed"`
		Preview   string `json:"preview"`
		Revision  int64  `json:"revision"`
	}
	if decodeJSONLimit(w, r, &in, 4096) != nil || in.Enable == nil || !in.Confirmed || in.Name == "" || in.Revision < 0 {
		writeJSON(w, 400, map[string]string{"error": "请核对账号和访问范围后确认"})
		return
	}
	err := tools.DecideConnection(r.Context(), s.deps, u, in.Name, in.Revision, *in.Enable, in.Preview)
	switch {
	case errors.Is(err, store.ErrForbidden):
		writeJSON(w, 403, map[string]string{"error": "没有此连接的使用权限"})
	case errors.Is(err, store.ErrConflict):
		writeJSON(w, 409, map[string]string{"error": "连接范围或授权状态已变，请刷新后重新核对"})
	case err != nil:
		writeJSON(w, 503, map[string]string{"error": "暂时无法更新授权，请刷新后核对"})
	default:
		writeJSON(w, 200, map[string]bool{"enabled": *in.Enable})
	}
}
