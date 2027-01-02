package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

// modelObservation 是本进程观察到的最近一次结果，不代表上游持续可用。
type modelObservation struct {
	Route       string    `json:"route,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	RepairRoute string    `json:"repair_route,omitempty"`
	Model       string    `json:"model"`
	Source      string    `json:"source"`
	CheckedAt   time.Time `json:"checked_at"`
	ElapsedMS   int64     `json:"elapsed_ms,omitempty"`
	OK          bool      `json:"ok"`
	Message     string    `json:"message"`
}

func (s *Server) modelObservation(model string) *modelObservation {
	if model == "" {
		return nil
	}
	test := s.lastModelTest.Load()
	if test != nil && test.Model != model {
		test = nil
	}
	if s.orch != nil {
		call := s.orch.LastEngineCall()
		if call.Model == model && !call.At.IsZero() && (test == nil || call.At.After(test.CheckedAt)) {
			result := &modelObservation{Model: model, Source: "turn", CheckedAt: call.At, OK: call.OK, Message: "最近一次调用成功",
				Route: call.Route, Reason: call.Reason, RepairRoute: call.RepairRoute}
			if !call.OK {
				result.Message = "最近一次调用失败，请核对该通道的状态。"
			}
			return result
		}
	}
	return test
}

func (s *Server) handleTestAIModel(w http.ResponseWriter, r *http.Request) {
	u := s.requireSuper(w, r)
	if u == nil {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		Model string `json:"model"`
	}
	if err := decodeJSON(w, r, &req); err != nil || strings.TrimSpace(req.Model) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请先选择并保存模型"})
		return
	}
	key, err := requestIdempotencyKey(r, true)
	if err != nil {
		writeHTTPActionClaimError(w, err, nil)
		return
	}
	if s.deps.SubcallAI == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "模型服务尚未就绪"})
		return
	}
	if !s.testingModel.CompareAndSwap(false, true) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "正在测试模型，稍后刷新即可查看结果"})
		return
	}
	defer s.testingModel.Store(false)
	current, _, err := s.store.RuntimeAISettings(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "无法确认当前模型，请稍后重试"})
		return
	}
	if current = strings.TrimSpace(current); current == "" {
		current = strings.TrimSpace(s.llm.Model)
	}
	if req.Model != current {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "当前模型已变更，请刷新后再测试"})
		return
	}
	payload, _ := json.Marshal(req)
	receipt, created, err := s.beginHTTPAction(r.Context(), u.ID, "model-test", payload, key)
	if err != nil || !created {
		writeHTTPActionClaimError(w, err, receipt)
		return
	}
	// 首次请求已登记。即使浏览器断开，仍在固定预算内完成并记录，重试只返回回执。
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
	defer cancel()
	start := time.Now()
	text, err := s.deps.SubcallAI(ctx, &store.User{ID: u.ID}, tools.SubcallRequest{
		Model: current, Purpose: "connection_test",
		Prompt: "请只回复 OK。", MaxOutputTokens: 32, Reasoning: ai.ReasoningDisabled,
	})
	result := &modelObservation{Model: current, Source: "test", Route: "api", CheckedAt: time.Now().UTC(), ElapsedMS: time.Since(start).Milliseconds()}
	switch {
	case err != nil:
		result.Message = modelFailureHint(err)
	case strings.TrimSpace(text) == "":
		result.Message = "模型没有返回可见文字。请检查模型的输出和推理设置。"
	default:
		result.OK = true
		result.Message = "模型已返回文字，连接测试成功。"
	}
	s.lastModelTest.Store(result)
	if err := s.completeHTTPActionWithResult(r.Context(), receipt.Key, result); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "测试已完成，回执保存失败，请刷新查看结果"})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// Some providers retain net.Error while a retried Eino node may only carry a
// textual cause. Use the cause to select a fixed hint. Never echo provider data.
func modelFailureHint(err error) string {
	var netErr net.Error
	raw := strings.ToLower(err.Error())
	has := func(markers ...string) bool {
		for _, marker := range markers {
			if strings.Contains(raw, marker) {
				return true
			}
		}
		return false
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout() ||
		has("deadline exceeded", "i/o timeout", "timed out", "client.timeout"):
		return "等待模型响应超时。请检查服务负载和超时设置。"
	case errors.As(err, &netErr) || has("dial tcp", "connection refused", "no such host", "connection reset", "network is unreachable", "tls handshake", "x509:"):
		return "无法连接模型服务。请检查服务地址、网络和运行状态。"
	case has("invalid api key", "invalid_api_key", "unauthorized", "forbidden", "status code: 401", "status code: 403"):
		return "模型服务拒绝访问。请检查访问凭据和该模型的使用权限。"
	case has("insufficient_quota", "rate_limit", "too many requests", "status code: 429"):
		return "模型服务限流或额度不足。请稍后重试或检查用量。"
	case has("model_not_found", "model not found", "status code: 404"):
		return "未找到模型或接口。请核对模型名称和服务地址。"
	default:
		return "模型调用失败。请检查模型名称、访问凭据和可用额度。"
	}
}
