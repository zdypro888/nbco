package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/perm"
	"github.com/zdypro888/nbco/scripttool"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/textfmt"
	"go.starlark.net/starlark"
)

const (
	scriptToolListLimit   = 15
	scriptNestedToolLimit = 16
	scriptNestedAILimit   = 4
)

var scriptToolNameRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{2,63}$`)

func scriptToolManagementTools(d Deps, u *store.User) []ai.Tool {
	if u == nil || u.IsWorker || !u.IsSuperadmin && d.Toolbox == nil {
		return nil
	}
	ts := []ai.Tool{
		tool("list_script_tools", "查看可复用程序的状态、版本、运行环境和测试结果。可用 get_script_tool 核对定义。",
			obj(map[string]any{"enabled_only": p("boolean", "是否只看已启用脚本工具，可选"), "before_id": p("integer", "续读上一页返回的位置")}),
			func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args struct {
					EnabledOnly bool  `json:"enabled_only"`
					BeforeID    int64 `json:"before_id"`
				}
				if err := decode(raw, &args); err != nil {
					return invalidToolArgumentsResult(err), nil
				}
				items, err := d.Store.ListActorScriptTools(ctx, u.ID, u.IsSuperadmin, args.EnabledOnly, args.BeforeID, scriptToolListLimit+1)
				if err != nil {
					return "", err
				}
				return renderScriptToolList(d, items), nil
			}),

		getScriptTool(d, u),
		saveScriptTool(d, u, false),
		saveScriptTool(d, u, true),
		testScriptTool(d, u),
		enableScriptTool(d, u),
	}
	for i := range ts {
		ts[i].AuditMetadataOnly = ts[i].Name != "enable_script_tool"
		if !u.IsSuperadmin {
			ts[i].RequiredAction = perm.ActUseToolbox
		}
	}
	return ts
}

func dynamicScriptTools(ctx context.Context, d Deps, u *store.User, grants []store.Grant) []ai.Tool {
	if d.Store == nil || u == nil || u.IsWorker {
		return nil
	}
	var actions []string
	for _, g := range grants {
		if g.Kind == store.KindActive {
			actions = append(actions, g.Action)
		}
	}
	items, err := d.Store.EnabledScriptCatalog(ctx, u.ID, u.IsSuperadmin, actions)
	if err != nil {
		slog.Warn("加载动态脚本工具失败，本轮按无脚本工具降级", "user", u.ID, "err", err)
		return nil
	}
	var out []ai.Tool
	for _, script := range items {
		if IsBuiltinTool(script.Name) || !scriptRuntimeCurrent(d, &script) {
			continue
		}
		schema := map[string]any{}
		if err := decodeToolJSON(script.InputSchema, &schema); err != nil || schema["type"] != "object" {
			continue
		}
		if _, err := compileToolSchema(script.Name, schema); err != nil {
			continue
		}
		toolDef := tool(script.Name, script.Description, schema, func(ctx context.Context, raw json.RawMessage) (string, error) {
			current, err := d.Store.ScriptToolByID(ctx, script.ID)
			if err != nil {
				return "", err
			}
			if !current.Enabled || current.Version != script.Version || !scriptTestCurrent(d, current) ||
				current.ShareID != script.ShareID || current.ShareID != 0 && !slices.Contains(current.SharedWith, u.ID) ||
				current.Personal != script.Personal || current.Personal && current.CreatedBy != u.ID ||
				current.Name != script.Name || current.TestedSourceHash != script.TestedSourceHash || current.RequiredAction != script.RequiredAction ||
				current.Runtime != script.Runtime || !bytes.Equal(current.InputSchema, script.InputSchema) {
				return "", errors.New("脚本工具已停用或定义已变更，请重新加载工具")
			}
			if script.Runtime != scripttool.RuntimeStarlark {
				return runIsolatedScript(ctx, d, u, current, raw, false)
			}
			const timeout = 2 * time.Minute
			runCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			out, err := scripttool.Run(runCtx, script.Name, current.Source, raw, scripttool.RunOptions{
				Timeout:     timeout,
				Predeclared: scriptBuiltins(runCtx, d, u, grants, script.Name),
			})
			if err != nil {
				return rejectedToolResult("script_error", "脚本工具执行失败，"+textfmt.TruncateRunes(textfmt.RedactSecrets(err.Error()), 1400)), nil
			}
			return truncate(out, 12000), nil
		})
		// 脚本可组合领域工具和 AI，保守地按执行型能力审计。
		toolDef.Effect = ai.ToolEffectExecute
		toolDef.Domain = CapabilityAutomation
		toolDef.Maturity = ai.ToolMaturityExperimental
		toolDef.RequiredAction = script.RequiredAction
		toolDef.GroupSensitive = true
		toolDef.AuditMetadataOnly = script.Personal || script.ShareID != 0
		out = append(out, toolDef)
	}
	return out
}

func scriptValidationBuiltins(ctx context.Context, d Deps, u *store.User, grants []store.Grant, selfName string) starlark.StringDict {
	allowed := make(map[string]ai.Tool)
	for _, tool := range filterByPerm(staticToolsForScript(ctx, d, u), u, grants) {
		allowed[tool.Name] = tool
	}
	toolCalls, aiCalls := 0, 0
	return starlark.StringDict{
		"nbco_tool": starlark.NewBuiltin("nbco_tool", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var name string
			var input starlark.Value = starlark.NewDict(0)
			if err := starlark.UnpackArgs("nbco_tool", args, kwargs, "name", &name, "args?", &input); err != nil {
				return nil, err
			}
			name = strings.TrimSpace(name)
			target, ok := allowed[name]
			if name == "" || name == selfName || !ok {
				return nil, fmt.Errorf("当前用户不可调用工具 %s", name)
			}
			goVal, err := scripttool.FromStarlark(input)
			if err != nil {
				return nil, err
			}
			raw, err := json.Marshal(goVal)
			if err != nil {
				return nil, err
			}
			if _, err := checkedScriptArgs(name, target.InputSchema, raw); err != nil {
				return nil, err
			}
			toolCalls++
			if toolCalls > scriptNestedToolLimit {
				return nil, fmt.Errorf("脚本单次运行最多调用 %d 次 nbco_tool", scriptNestedToolLimit)
			}
			return starlark.String("{}"), nil
		}),
		"nbco_ai": starlark.NewBuiltin("nbco_ai", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var prompt string
			if err := starlark.UnpackArgs("nbco_ai", args, kwargs, "prompt", &prompt); err != nil {
				return nil, err
			}
			if d.SubcallAI == nil {
				return nil, fmt.Errorf("脚本 AI 能力未配置")
			}
			aiCalls++
			if aiCalls > scriptNestedAILimit {
				return nil, fmt.Errorf("脚本单次运行最多调用 %d 次 nbco_ai", scriptNestedAILimit)
			}
			return starlark.String(""), nil
		}),
	}
}

func scriptBuiltins(ctx context.Context, d Deps, u *store.User, grants []store.Grant, selfName string) starlark.StringDict {
	toolCalls, aiCalls := 0, 0
	return starlark.StringDict{
		"nbco_tool": starlark.NewBuiltin("nbco_tool", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var name string
			var input starlark.Value = starlark.NewDict(0)
			if err := starlark.UnpackArgs("nbco_tool", args, kwargs, "name", &name, "args?", &input); err != nil {
				return nil, err
			}
			name = strings.TrimSpace(name)
			if name == "" {
				return nil, fmt.Errorf("tool name 不能为空")
			}
			if name == selfName {
				return nil, fmt.Errorf("脚本不能递归调用自己")
			}
			toolCalls++
			if toolCalls > scriptNestedToolLimit {
				return nil, fmt.Errorf("脚本单次运行最多调用 %d 次 nbco_tool", scriptNestedToolLimit)
			}
			goVal, err := scripttool.FromStarlark(input)
			if err != nil {
				return nil, err
			}
			raw, err := json.Marshal(goVal)
			if err != nil {
				return nil, err
			}
			for _, t := range filterByPerm(staticToolsForScript(ctx, d, u), u, grants) {
				if t.Name != name {
					continue
				}
				if d.Store != nil {
					t = withAudit(d.Store, u.ID, nil,
						withCurrentPermission(d.Store, u, withInvocationIdempotency(d.Store, u.ID, withApproval(d.Store, u.ID, t))))
				}
				inner := t.Handler
				t.Handler = func(callCtx context.Context, args json.RawMessage) (string, error) {
					if parent := ai.ToolInvocationKey(callCtx); parent != "" {
						callCtx = ai.WithToolInvocationKey(callCtx, parent+":nested:"+canonicalArgsHash(args))
					}
					return inner(callCtx, args)
				}
				t = withArgumentNormalization(t)
				out, err := t.Handler(ctx, raw)
				if err != nil {
					return nil, err
				}
				if ToolResultRejected(out) {
					return nil, fmt.Errorf("嵌套工具 %s 拒绝了请求，%s", name, truncate(out, 400))
				}
				return starlark.String(out), nil
			}
			return nil, fmt.Errorf("当前用户不可调用工具 %s", name)
		}),
		"nbco_ai": starlark.NewBuiltin("nbco_ai", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var prompt string
			if err := starlark.UnpackArgs("nbco_ai", args, kwargs, "prompt", &prompt); err != nil {
				return nil, err
			}
			if d.SubcallAI == nil {
				return nil, fmt.Errorf("脚本 AI 能力未配置")
			}
			aiCalls++
			if aiCalls > scriptNestedAILimit {
				return nil, fmt.Errorf("脚本单次运行最多调用 %d 次 nbco_ai", scriptNestedAILimit)
			}
			out, err := d.SubcallAI(ctx, u, SubcallRequest{
				Purpose: "script", Prompt: prompt, MaxOutputTokens: 4096,
			})
			if err != nil {
				return nil, err
			}
			return starlark.String(out), nil
		}),
	}
}

func normalizeScriptToolSchema(schema map[string]any) ([]byte, string) {
	if schema == nil {
		schema = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	if typ, _ := schema["type"].(string); typ == "" {
		schema["type"] = "object"
	} else if typ != "object" {
		return nil, "input_schema 顶层 type 必须是 object。"
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil, "input_schema 不是合法 JSON 对象。"
	}
	if len(raw) > 12000 {
		return nil, "input_schema 太长。"
	}
	if _, err := compileToolSchema("draft_script", schema); err != nil {
		return nil, "input_schema 无法编译，请检查字段类型与约束。"
	}
	return raw, ""
}

func validateScriptToolSpec(ctx context.Context, d Deps, u *store.User, st *store.ScriptTool) string {
	name, desc, source, requiredAction := st.Name, st.Description, st.Source, st.RequiredAction
	if !scriptToolNameRe.MatchString(name) {
		return "工具名必须是 3-64 位 snake_case/标识符格式。"
	}
	if staticToolNames(d, u)[name] {
		return "工具名与内置工具重名，请换一个名字。"
	}
	if strings.TrimSpace(desc) == "" || strings.TrimSpace(source) == "" {
		return "description 和 source 都不能为空。"
	}
	if len(source) > 32000 || len(desc) > 2400 || len(st.InputSchema) == 0 || !publicText(desc) || !publicText(source) || !publicText(string(st.InputSchema)) {
		return "请提供完整且不含凭据的定义。源码上限 32000 字节，说明上限 2400 字节。"
	}
	if st.Personal && (st.CreatedBy != u.ID || st.CandidateID != nil || st.Runtime == scripttool.RuntimeStarlark || requiredAction != perm.ActUseToolbox) {
		return "个人脚本只允许本人在断网容器执行，不能关联团队候选或更换权限。"
	}
	if st.Runtime != scripttool.RuntimeStarlark {
		if !isolatedScriptAccess(st) {
			return "隔离脚本只能使用 use_toolbox 或 manage_worker 权限。"
		}
		if err := (codeInput{Language: st.Runtime, Code: source, Packages: st.Packages}).validate(d); err != nil {
			return err.Error()
		}
		return ""
	}
	if len(st.Packages) > 0 {
		return "Starlark 不接受额外依赖。"
	}
	requiredAction = strings.TrimSpace(requiredAction)
	if requiredAction != "" && !perm.ValidActiveAction(requiredAction) {
		return "required_action 不是合法主动权限。"
	}
	grants, err := scriptValidationGrants(ctx, d, u)
	if err != nil {
		return "加载脚本权限失败：" + err.Error()
	}
	if err := scripttool.Validate(ctx, name, source, scripttool.RunOptions{Predeclared: scriptValidationBuiltins(ctx, d, u, grants, name)}); err != nil {
		return "脚本自检失败：" + err.Error()
	}
	return ""
}

func scriptValidationGrants(ctx context.Context, d Deps, u *store.User) ([]store.Grant, error) {
	if u == nil || u.IsSuperadmin || d.Store == nil {
		return nil, nil
	}
	return d.Store.PermsOf(ctx, u.ID)
}

func staticToolNames(d Deps, u *store.User) map[string]bool {
	out := map[string]bool{}
	for name := range toolEffect {
		out[name] = true
	}
	for _, t := range baseStaticTools(d, u) {
		out[t.Name] = true
	}
	return out
}

func staticToolsForScript(ctx context.Context, d Deps, u *store.User) []ai.Tool {
	ts := []ai.Tool{}
	ts = append(ts, profileTools(d, u)...)
	ts = append(ts, permTools(d, u)...)
	ts = append(ts, taskTools(d, u)...)
	ts = append(ts, reviewTools(d, u)...)
	ts = append(ts, scheduleTools(d, u)...)
	ts = append(ts, roleTools(d, u)...)
	ts = append(ts, knowledgeTools(d, u)...)
	ts = append(ts, memoryTools(d, u)...)
	ts = append(ts, fileTools(d, u)...)
	ts = append(ts, ruleTools(d, u)...)
	ts = append(ts, skillTools(d, u)...)
	ts = append(ts, learningTools(d, u)...)
	ts = append(ts, workerTools(d, u)...)
	ts = append(ts, materialTools(d, u)...)
	ts = append(ts, dataReadTools(d, u)...)
	ts = append(ts, telegramGroupTools(d, u)...)
	ts = append(ts, adminTools(d, u)...)
	ts = withPermissionTargetResolvers(ts, d)
	return StripApprovalRequired(bindConnectionAccess(ctx, d.Store, u, d.withExtensions(ts)))
}

func checkedScriptArgs(name string, schema map[string]any, raw json.RawMessage) (json.RawMessage, error) {
	validator, err := compileToolSchema(name, schema)
	if err != nil {
		return nil, err
	}
	raw = normalizeToolArgs(raw, schema)
	if err := validateToolArgs(raw, validator); err != nil {
		return nil, err
	}
	return raw, nil
}

func runStoredScriptTool(ctx context.Context, d Deps, u *store.User, grants []store.Grant, st *store.ScriptTool, args any) (string, error) {
	if args == nil {
		args = map[string]any{}
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return "", err
	}
	if string(raw) == "null" {
		raw = []byte("{}")
	}
	schema := map[string]any{"type": "object"}
	if len(st.InputSchema) > 0 {
		if err := decodeToolJSON(st.InputSchema, &schema); err != nil || schema["type"] != "object" {
			return "", errors.New("脚本输入格式无效")
		}
	}
	raw, err = checkedScriptArgs(st.Name, schema, raw)
	if err != nil {
		return "", err
	}
	if st.Runtime != scripttool.RuntimeStarlark {
		out, err := runIsolatedScript(ctx, d, u, st, raw, true)
		if err == nil && ToolResultRejected(out) {
			return "", errors.New(out)
		}
		return out, err
	}
	return scripttool.Run(ctx, st.Name, st.Source, raw, scripttool.RunOptions{
		Predeclared: scriptValidationBuiltins(ctx, d, u, grants, st.Name),
	})
}

func scriptRuntimeID(d Deps, st *store.ScriptTool) string {
	if st.Runtime == scripttool.RuntimeStarlark || d.Toolbox == nil {
		return ""
	}
	return d.Toolbox.String()
}

func isolatedScriptAccess(st *store.ScriptTool) bool {
	return st.RequiredAction == perm.ActUseToolbox || !st.Personal && st.RequiredAction == perm.ActManageWorker
}

func scriptTestCurrent(d Deps, st *store.ScriptTool) bool {
	return st.LastTestOK && st.TestedSourceHash == store.ScriptToolSourceHash(st.Source) && scriptRuntimeCurrent(d, st)
}

func scriptRuntimeCurrent(d Deps, st *store.ScriptTool) bool {
	if st.Runtime == scripttool.RuntimeStarlark {
		return !st.Personal
	}
	return isolatedScriptAccess(st) && st.TestedRuntimeID != "" && st.TestedRuntimeID == scriptRuntimeID(d, st)
}

func runIsolatedScript(ctx context.Context, d Deps, u *store.User, st *store.ScriptTool, raw json.RawMessage, testing bool) (string, error) {
	if !isolatedScriptAccess(st) || st.Personal && u.ID != st.CreatedBy || d.Toolbox == nil {
		return rejectedToolResult("script_unavailable", "隔离执行权限或运行环境不可用。"), nil
	}
	var fields struct {
		FileIDs []int64 `json:"file_ids"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return invalidToolArgumentsResult(err), nil
	}
	return runCode(ctx, d, u, codeInput{Language: st.Runtime, Code: st.Source, FileIDs: fields.FileIDs, ownFilesOnly: st.ShareID != 0, Packages: st.Packages}, raw, testing)
}

func renderScriptToolList(d Deps, items []*store.ScriptTool) string {
	if len(items) == 0 {
		return "暂无脚本工具。"
	}
	var b strings.Builder
	b.WriteString("脚本工具：\n")
	for i, st := range items {
		if i == scriptToolListLimit {
			fmt.Fprintf(&b, "续读 before_id=%d\n", items[i-1].ID)
			break
		}
		state := "disabled"
		if st.Enabled {
			state = "enabled"
		}
		fmt.Fprintf(&b, "- %s：%s（%s，version=%d，runtime=%s，required_action=%s）：%s\n",
			internalRef("脚本工具", st.ID), st.Name, state, st.Version, st.Runtime, scriptAccess(st), truncate(st.Description, 100))
		if st.TestedSourceHash != "" {
			state := "失败"
			if scriptTestCurrent(d, st) {
				state = "通过"
			} else if st.LastTestOK {
				state = "运行环境变化，需重新测试"
			}
			fmt.Fprintf(&b, "  最近测试（%s）：%s\n", state, truncate(st.LastTestResult, 300))
		}
	}
	return strings.TrimSpace(b.String())
}
