package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/zdypro888/nbco/gateway/internal/modelcatalog"
	"github.com/zdypro888/nbco/store"
)

func (s *Server) handleAdminAISettings(w http.ResponseWriter, r *http.Request) {
	u := s.requireSuper(w, r)
	if u == nil {
		return
	}
	s.writeAISettings(w, r, nil)
}

func (s *Server) handleAdminSetAISettings(w http.ResponseWriter, r *http.Request) {
	u := s.requireSuper(w, r)
	if u == nil {
		return
	}
	var req struct {
		Model           *string `json:"model"`
		StreamReasoning *bool   `json:"stream_reasoning"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "JSON 无效"})
		return
	}
	var checked *modelcatalog.List
	if req.Model != nil {
		model := strings.TrimSpace(*req.Model)
		if model != "" {
			if !validRuntimeModelName(model) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "模型名不合法"})
				return
			}
			loaded, err := s.loadedRuntimeModels(r.Context())
			if err != nil {
				slog.Warn("HTTP 查询可选模型失败，拒绝切换", "user", u.ID, "err", err)
				writeJSON(w, http.StatusBadGateway, map[string]string{"error": "暂时无法读取可选模型列表，未切换"})
				return
			}
			checked = &loaded
			if !runtimeModelInList(model, loaded.Models) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "模型已不在可选列表中，未切换"})
				return
			}
		}
		req.Model = &model
	}
	if err := s.store.SetRuntimeAISettings(r.Context(), req.Model, req.StreamReasoning); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "保存模型设置失败"})
		return
	}
	if req.Model != nil {
		slog.Info("HTTP 超管切换运行时模型", "user", u.ID, "model", *req.Model)
	}
	s.writeAISettings(w, r, checked)
}

func (s *Server) writeAISettings(w http.ResponseWriter, r *http.Request, checked *modelcatalog.List) {
	payload, err := s.aiSettingsPayload(r.Context(), checked)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取模型设置失败，请刷新确认当前状态"})
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) aiSettingsPayload(ctx context.Context, checked *modelcatalog.List) (map[string]any, error) {
	runtimeModel, streamRaw, err := s.store.RuntimeAISettings(ctx)
	if err != nil {
		slog.Warn("读取运行时模型设置失败", "err", err)
		return nil, err
	}
	// Reuse the exact list checked by a switch, never request it twice.
	var loadedErr error
	if checked == nil {
		var list modelcatalog.List
		list, loadedErr = s.loadedRuntimeModels(ctx)
		checked = &list
	}
	current := strings.TrimSpace(runtimeModel)
	if current == "" {
		current = strings.TrimSpace(s.llm.Model)
	}
	privatePolicy := "api"
	if s.llm.CodexFirst {
		privatePolicy = "codex_first"
		if current != strings.TrimSpace(s.llm.Model) {
			privatePolicy = "api_model_override"
		}
	}
	budget, budgetField := s.llmOutputBudget()
	out := map[string]any{
		"private_chat_policy":     privatePolicy,
		"default_model":           strings.TrimSpace(s.llm.Model),
		"runtime_model":           strings.TrimSpace(runtimeModel),
		"current_model":           current,
		"model_observation":       s.modelObservation(current),
		"output_budget_tokens":    budget,
		"output_budget_api_field": budgetField,
		"max_tokens":              s.llm.MaxTokens,
		"max_completion_tokens":   s.llm.MaxCompletionTokens,
		"reasoning_effort":        strings.TrimSpace(s.llm.ReasoningEffort),
		"stream_reasoning":        store.BoolSetting(streamRaw, s.deps.AIStreamReasoningDefault),
		"stream_reasoning_source": "default",
		"loaded_models":           []string{},
		"available_models":        checked.Models,
		"model_list_source":       checked.Source,
		"provider":                s.llmProvider(),
		"model_base_configured":   strings.TrimSpace(s.llm.BaseURL) != "",
	}
	if strings.TrimSpace(streamRaw) != "" {
		out["stream_reasoning_source"] = "runtime"
	}
	if checked.Source == modelcatalog.Runtime {
		out["loaded_models"] = checked.Models
	}
	if loadedErr != nil {
		out["loaded_models_error"] = loadedErr.Error()
	}
	return out, nil
}

func (s *Server) loadedRuntimeModels(ctx context.Context) (modelcatalog.List, error) {
	return (modelcatalog.Client{Provider: s.llm.Provider, BaseURL: s.llm.BaseURL, APIKey: s.llm.APIKey}).Discover(ctx)
}

func runtimeModelInList(name string, models []string) bool {
	return slices.Contains(models, name)
}

func validRuntimeModelName(s string) bool {
	return modelcatalog.ValidName(s)
}
