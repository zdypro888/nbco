package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/store"
)

type approvalTurnKey struct{}

type approvalTurn struct {
	SessionID int64
	MessageID int64
}

// WithApprovalTurn 标记本轮对话对应的用户消息。高危工具只能在后续用户消息
// 明确确认之后执行，避免模型在同一个 tool loop 内登记后立刻自我核销。
func WithApprovalTurn(ctx context.Context, sessionID, messageID int64) context.Context {
	if sessionID <= 0 || messageID <= 0 {
		return ctx
	}
	return context.WithValue(ctx, approvalTurnKey{}, approvalTurn{SessionID: sessionID, MessageID: messageID})
}

func approvalTurnFromContext(ctx context.Context) (approvalTurn, bool) {
	t, ok := ctx.Value(approvalTurnKey{}).(approvalTurn)
	return t, ok && t.SessionID > 0 && t.MessageID > 0
}

// approvalRequired 两段式确认的破坏性工具清单：第一次调用只登记待确认动作，
// AI 必须向用户复述并获得明确同意后，以完全相同参数再次调用才真正执行。
// 防两类事故：模型单轮冲动执行、提示注入一击即中（注入者拿不到第二轮确认）。
// 可逆或有目标级权限校验兜底的操作不进清单——确认步骤有对话成本，只留给不可逆的。
var approvalRequired = map[string]bool{
	"browser_action":         true, // 点击、填写、下载或外部提交，需按具体参数确认
	"enable_script_tool":     true, // 确认指定的脚本版本和启停状态
	"generate_api_token":     true, // 签发并展示长期凭据，且会替换旧 token
	"revoke_api_token":       true, // 撤销长期凭据
	"create_worker":          true, // 创建机器账号并展示一次性绑定码
	"issue_worker_bind_code": true, // 补发一次性 worker 绑定码
	"disable_user":           true, // 停用账号
	"revoke_worker":          true, // 吊销 AI 员工 token
	"delete_project":         true, // 连带删除项目全部任务
	"delete_knowledge":       true, // 删除知识/规则/skill 后不可恢复
	"delete_role":            true,
	"remove_info_field":      true, // 连带删除全员该字段数据
	"low_level_db_exec":      true, // 最终兜底写库，必须跨轮确认
}

func requiresApproval(t ai.Tool) bool {
	return t.ApprovalRequired || approvalRequired[t.Name]
}

// withApproval 给破坏性工具包上两段式确认（在审计层内侧，两次调用都留审计）。
func withApproval(s *store.Store, userID int64, t ai.Tool) ai.Tool {
	if !requiresApproval(t) {
		return t
	}
	inner := t.Handler
	name := t.Name
	t.Description += "【两阶段审批：不要在首次调用前口头询问确认；先用最终参数调用一次，系统只登记待确认动作、不会执行。收到待确认结果后向用户复述；下一条用户消息明确同意后，再以完全相同参数调用才执行】"
	if s == nil {
		t.Handler = func(context.Context, json.RawMessage) (string, error) {
			return "高危操作需要可用的存储审批状态；当前入口未装配存储，不能执行。", nil
		}
		return t
	}
	t.Handler = func(ctx context.Context, args json.RawMessage) (string, error) {
		turn, ok := approvalTurnFromContext(ctx)
		if !ok {
			return "高危操作需要在当前对话里由用户下一条消息明确确认后执行；当前入口没有可验证的用户确认轮次。", nil
		}
		hash := ApprovalHash(t, args)
		ok, err := s.ConsumePendingApproval(ctx, userID, name, hash, turn.SessionID, turn.MessageID)
		if err != nil {
			return "", err
		}
		if ok {
			return inner(ctx, args)
		}
		id, err := s.CreatePendingApproval(ctx, userID, name, hash, turn.SessionID, turn.MessageID)
		if err != nil {
			return "", err
		}
		return pendingApprovalResult(fmt.Sprintf("⚠️ 高危操作已登记为待确认动作（%s，10 分钟内有效）。"+
			"请向用户复述将要执行的具体操作并征得明确同意；只有收到用户下一条明确确认消息后，才能以完全相同的参数再次调用本工具执行。"+
			"同一轮里不要再次调用；用户不同意或未回应就不要再调用。", internalRef("确认动作", id))), nil
	}
	return t
}

// canonicalArgsHash 参数规范化哈希：经 map 反序列化再序列化（键有序），
// 模型两次调用只要语义参数一致，键顺序/空白差异不影响匹配。
func canonicalArgsHash(raw json.RawMessage) string {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if json.Valid(raw) && dec.Decode(&v) == nil {
		if canon, err := json.Marshal(v); err == nil {
			raw = canon
		}
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ApprovalArgsHash exposes the domain gate's exact canonical matching rule to
// trusted durable consent producers. The caller must normalize with its tool.
func ApprovalArgsHash(raw json.RawMessage) string { return canonicalArgsHash(raw) }

// ApprovalHash keeps the existing hash for built-ins and pins a dynamic
// operation to the same contract on both chat resume and direct invocation.
func ApprovalHash(t ai.Tool, raw json.RawMessage) string {
	hash := canonicalArgsHash(raw)
	if t.ApprovalBinding == "" {
		return hash
	}
	sum := sha256.Sum256([]byte(hash + "\x00" + t.ApprovalBinding))
	return hex.EncodeToString(sum[:])
}
