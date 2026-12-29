package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

func (s *Server) handleTaskOptions(w http.ResponseWriter, r *http.Request) {
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	options, err := tools.AssignmentOptions(r.Context(), s.store, u)
	switch {
	case errors.Is(err, store.ErrForbidden):
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "需要项目创建和派单权限。"})
	case err != nil:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取可用项目和负责人失败。"})
	default:
		writeJSON(w, http.StatusOK, options)
	}
}

func (s *Server) handleTaskBoard(w http.ResponseWriter, r *http.Request) {
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	params := r.URL.Query()
	q := store.TaskBoardQuery{
		Filter: params.Get("filter"), Role: params.Get("role"), Search: params.Get("q"), Limit: 20,
	}
	for key, dst := range map[string]*int64{"project_id": &q.ProjectID, "assignee_id": &q.AssigneeID} {
		if params.Has(key) {
			id, err := parseID(params.Get(key))
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": store.ErrTaskBoardQuery.Error()})
				return
			}
			*dst = id
		}
	}
	for key, dst := range map[string]*int{"limit": &q.Limit, "offset": &q.Offset} {
		if params.Has(key) {
			n, err := strconv.Atoi(params.Get(key))
			if err != nil || n > 1<<31-1 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": store.ErrTaskBoardQuery.Error()})
				return
			}
			*dst = n
		}
	}
	ctx := r.Context()
	board, err := s.store.TaskBoardPage(ctx, u, q)
	if errors.Is(err, store.ErrTaskBoardQuery) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	var tasks []taskJSON
	if err == nil {
		tasks, err = s.tasksJSON(ctx, board.Tasks)
	}
	if err != nil {
		slog.Error("读取工作中心失败", "user", u.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取工作中心失败"})
		return
	}
	for i, task := range board.Tasks {
		tasks[i].DependencyCount = len(task.DependsOn)
		tasks[i].RemainingDependencies = board.Remaining[task.ID]
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tasks": tasks, "counts": board.Counts, "as_of": board.AsOf, "limit": q.Limit, "offset": q.Offset,
	})
}
