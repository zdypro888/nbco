package httpapi

import (
	"net/http"
	"strings"

	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
	"github.com/zdypro888/nbco/workerproto"
)

func (s *Server) workerResearchCatalog(u *store.User) []workerproto.ResearchTool {
	var catalog []workerproto.ResearchTool
	for _, t := range tools.WorkerResearchTools(s.deps, u) {
		catalog = append(catalog, workerproto.ResearchTool{Name: t.Name, Description: t.Description, Parameters: t.InputSchema})
	}
	return catalog
}

func (s *Server) handleWorkerResearch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u := s.requireWorker(w, r)
	if u == nil {
		return
	}
	var in workerproto.ResearchRequest
	if err := decodeJSON(w, r, &in); err != nil || in.RunID <= 0 || strings.TrimSpace(in.ClaimID) == "" || !workerproto.IsResearchTool(in.Name) || len(in.Args) > 32768 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "公开查询参数无效"})
		return
	}
	run, err := s.store.WorkerRunByID(r.Context(), in.RunID)
	if err != nil || run.WorkerID != u.ID || run.Executor != workerproto.ExecutorAgent || run.Status != store.WorkerRunClaimed || run.ClaimID != in.ClaimID {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "当前没有匹配的执行任务"})
		return
	}
	deps := s.deps
	deps.Store = s.store
	for _, t := range tools.WorkerResearchTools(deps, u) {
		if t.Name != in.Name {
			continue
		}
		out, err := t.Handler(r.Context(), in.Args)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "公开查询未完成"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"result": out})
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "此查询能力不可用"})
}
