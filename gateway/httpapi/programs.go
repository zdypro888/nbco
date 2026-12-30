package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

func (s *Server) extensionActor(w http.ResponseWriter, r *http.Request, programs bool) *store.User {
	w.Header().Set("Cache-Control", "private, no-store")
	u := s.requireUser(w, r)
	if u == nil {
		return nil
	}
	if u.IsWorker || strings.TrimSpace(r.Header.Get("X-Ihtml-User")) != "" || programs && !tools.CanReviewPrograms(r.Context(), s.deps, u) {
		writeJSON(w, 403, map[string]string{"error": "请使用本人账号并核对工具权限"})
		return nil
	}
	return u
}

func programError(w http.ResponseWriter, err error) {
	status, msg := 500, "操作未完成，请刷新后查看"
	switch {
	case errors.Is(err, store.ErrNotFound):
		status, msg = 404, "未找到可查看的工具或申请"
	case errors.Is(err, store.ErrForbidden):
		status, msg = 403, "请检查操作权限和指定成员的断网执行权限"
	case errors.Is(err, store.ErrConflict):
		status, msg = 409, "工具、申请或运行环境已变化，或已有同名工具、待审申请。请刷新后核对。"
	}
	writeJSON(w, status, map[string]string{"error": msg})
}

func (s *Server) handlePrograms(w http.ResponseWriter, r *http.Request) {
	u := s.extensionActor(w, r, true)
	if u == nil {
		return
	}
	q := r.URL.Query()
	ctx := r.Context()
	if q.Has("preview") {
		id, err := parseID(q.Get("preview"))
		if err != nil {
			programError(w, store.ErrNotFound)
			return
		}
		st, err := s.store.ScriptToolForEditor(ctx, id, u.ID, false)
		if err != nil {
			programError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"program": tools.PersonalScriptOption(s.deps, st), "definition": store.ShareDefinition(st)})
		return
	}
	var before int64
	if q.Has("before") {
		id, err := parseID(q.Get("before"))
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": "无效的分页位置"})
			return
		}
		before = id
	}
	out := map[string]any{"runtime": s.deps.Toolbox != nil}
	switch mode := q.Get("mode"); mode {
	case "mine":
		items, err := s.store.ListActorScriptTools(ctx, u.ID, false, false, before, 21)
		if err != nil {
			programError(w, err)
			return
		}
		if len(items) > 20 {
			items = items[:20]
			out["before"] = items[19].ID
		}
		opts := make([]tools.ScriptOption, 0, len(items))
		for _, st := range items {
			opts = append(opts, tools.PersonalScriptOption(s.deps, st))
		}
		out["items"] = opts
		if before == 0 {
			available, err := s.store.EnabledScriptCatalog(ctx, u.ID, u.IsSuperadmin, []string{"use_toolbox"})
			if err != nil {
				programError(w, err)
				return
			}
			var shared []map[string]string
			for _, v := range available {
				if v.ShareID > 0 && s.deps.Toolbox != nil && v.TestedRuntimeID == s.deps.Toolbox.String() {
					shared = append(shared, map[string]string{"name": v.Name, "description": v.Description})
				}
			}
			out["available"] = shared
		}
	case "open", "history":
		rows, err := s.store.ScriptShares(ctx, u.ID, before, mode == "open")
		if err != nil {
			programError(w, err)
			return
		}
		if len(rows) > 20 {
			rows = rows[:20]
			out["before"] = rows[19].ID
		}
		out["items"] = rows
	default:
		writeJSON(w, 400, map[string]string{"error": "请指定工具列表"})
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleSubmitProgram(w http.ResponseWriter, r *http.Request) {
	u := s.extensionActor(w, r, true)
	if u == nil {
		return
	}
	var in struct {
		ID        int64               `json:"id"`
		Version   int64               `json:"version"`
		Confirmed bool                `json:"confirmed"`
		Example   store.ScriptExample `json:"example"`
	}
	if decodeJSONLimit(w, r, &in, 48<<10) != nil || !in.Confirmed || in.ID <= 0 || in.Version <= 0 {
		writeJSON(w, 400, map[string]string{"error": "请检查示例并确认定义已脱敏"})
		return
	}
	ctx := r.Context()
	st, err := s.store.ScriptToolForEditor(ctx, in.ID, u.ID, false)
	if err != nil {
		programError(w, err)
		return
	}
	if st.Version != in.Version {
		programError(w, store.ErrConflict)
		return
	}
	if err := tools.PrepareScriptShare(ctx, s.deps, u, st, in.Example); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	id, err := s.store.SubmitScriptShare(ctx, u.ID, in.ID, in.Version, s.deps.Toolbox.String(), in.Example)
	if err != nil {
		programError(w, err)
		return
	}
	writeJSON(w, 201, map[string]any{"id": id})
}

func (s *Server) handleProgramReview(w http.ResponseWriter, r *http.Request) {
	u := s.extensionActor(w, r, true)
	if u == nil {
		return
	}
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		programError(w, store.ErrNotFound)
		return
	}
	share, err := s.store.ScriptShare(r.Context(), u.ID, id)
	if err != nil {
		programError(w, err)
		return
	}
	out := map[string]any{"review": share, "runtime": s.deps.Toolbox != nil}
	if u.IsSuperadmin && (share.Status == "tested" || share.Status == "published") {
		people, err := s.store.ScriptRecipients(r.Context(), u.ID)
		if err != nil {
			programError(w, err)
			return
		}
		out["people"] = people
		out["certified"] = s.deps.Toolbox != nil && share.TestedRuntime == s.deps.Toolbox.String()
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleProgramDecision(w http.ResponseWriter, r *http.Request) {
	u := s.extensionActor(w, r, true)
	if u == nil {
		return
	}
	id, err := parseID(r.PathValue("id"))
	var in store.ScriptReview
	if err != nil || decodeJSONLimit(w, r, &in, 8192) != nil || !in.Confirmed || !tools.ShareableText(in.Note, 500) || in.Action == "reject" && strings.TrimSpace(in.Note) == "" {
		writeJSON(w, 400, map[string]string{"error": "请核对操作及脱敏说明"})
		return
	}
	if !u.IsSuperadmin && in.Action != "withdraw" {
		programError(w, store.ErrForbidden)
		return
	}
	ctx := r.Context()
	var result *tools.ShareTestResult
	switch in.Action {
	case "stop", "reject", "withdraw":
	case "test", "publish":
		share, err := s.store.ScriptShare(ctx, u.ID, id)
		if err != nil {
			programError(w, err)
			return
		}
		if share.Revision != in.Revision || !share.Current || s.deps.Toolbox == nil ||
			share.Status != "pending" && share.Status != "tested" {
			programError(w, store.ErrConflict)
			return
		}
		in.RuntimeID = s.deps.Toolbox.String()
		if in.Action == "test" {
			run, err := tools.TestSharedProgram(ctx, s.deps, u, share)
			if err != nil {
				writeJSON(w, 400, map[string]string{"error": err.Error()})
				return
			}
			if !run.Passed {
				in.Action = "failed"
			}
			result = &run
		} else if err := tools.CheckShareRelease(ctx, s.deps, u, share); err != nil {
			writeJSON(w, 409, map[string]string{"error": err.Error()})
			return
		}
	default:
		writeJSON(w, 400, map[string]string{"error": "无效操作"})
		return
	}
	if err = s.store.ReviewScriptShare(ctx, u.ID, id, in); err != nil {
		programError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"id": id, "test": result})
}
