package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/zdypro888/nbco/evalspec"
	"github.com/zdypro888/nbco/perm"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/textfmt"
	"github.com/zdypro888/nbco/toolbox"
)

func managedShareResult() (string, error) {
	return rejectedToolResult("managed_share", "此工具限指定成员使用。请在首页的「工具与连接」查看审核记录、提交新版本或停用。"), nil
}

func CanReviewPrograms(ctx context.Context, d Deps, u *store.User) bool {
	if u == nil || u.IsWorker || u.Status != store.UserActive || d.Store == nil {
		return false
	}
	if u.IsSuperadmin {
		return true
	}
	gs, err := d.Store.PermsOf(ctx, u.ID)
	if err != nil {
		return false
	}
	for _, g := range gs {
		if g.Kind == store.KindActive && g.Action == perm.ActUseToolbox && g.Target == store.TargetAll {
			return true
		}
	}
	return false
}

type ScriptOption struct {
	ID      int64  `json:"id"`
	Version int64  `json:"version"`
	Name    string `json:"name"`
	Ready   bool   `json:"ready"`
}

func PersonalScriptOption(d Deps, st *store.ScriptTool) ScriptOption {
	return ScriptOption{ID: st.ID, Version: st.Version, Name: st.Name, Ready: st.Personal && scriptTestCurrent(d, st)}
}

// Screen the literal content as well as decoded JSON strings. The author's
// explicit confirmation and human code review are still required.
var privateProgramData = regexp.MustCompile(`(?i)(/Users/|/home/|[a-z]:[\\/]+users[\\/]|\.config[/\\]credentials|-----BEGIN [^\n]*PRIVATE KEY|(?:password|token|secret|api[_-]?key|authorization)["']?\s*[:=]\s*["']?[^\s,}]+)`)

func ShareableText(s string, n int) bool {
	return publicText(s) && evalspec.Synthetic(s, n) && !privateProgramData.MatchString(s)
}
func safeShareValue(v any, example bool) bool {
	switch val := v.(type) {
	case map[string]any:
		for k, x := range val {
			if !ShareableText(k, 300) || example && (strings.EqualFold(k, "file_ids") || strings.EqualFold(k, "file_id")) || !safeShareValue(x, example) {
				return false
			}
		}
	case []any:
		for _, x := range val {
			if !safeShareValue(x, example) {
				return false
			}
		}
	case string:
		return ShareableText(val, 12000)
	}
	return true
}

func shareInput(ctx context.Context, d Deps, u *store.User, s store.ScriptSnapshot, example store.ScriptExample) (json.RawMessage, []toolbox.File, error) {
	st := &store.ScriptTool{Name: s.Name, Description: s.Description, Runtime: s.Runtime, Source: s.Source, InputSchema: s.Schema,
		Packages: s.Packages, RequiredAction: perm.ActUseToolbox}
	if st.Runtime == "starlark" || d.Toolbox == nil {
		return nil, nil, errors.New("需要可用的断网运行环境")
	}
	if message := validateScriptToolSpec(ctx, d, u, st); message != "" {
		return nil, nil, errors.New(message)
	}
	var schema map[string]any
	var args map[string]any
	if len(example.Args) > 8192 || json.Unmarshal(example.Args, &args) != nil || args == nil || json.Unmarshal(s.Schema, &schema) != nil ||
		strings.TrimSpace(example.Expected) == "" {
		return nil, nil, errors.New("请填写模拟参数对象和预期输出")
	}
	if !ShareableText(s.Source, 32000) || !ShareableText(s.Description, 2400) || !ShareableText(string(s.Schema), 18000) || !safeShareValue(schema, false) ||
		!ShareableText(string(example.Args), 8192) || !safeShareValue(args, true) || !ShareableText(example.Expected, 2000) || !ShareableText(example.Sample, 4096) {
		return nil, nil, errors.New("请移除凭据、网址、邮箱、长号码、私人路径及文件编号，缩短示例后再提交")
	}
	var inputs []toolbox.File
	if example.Sample != "" {
		// The ID exists only inside this isolated process. Never resolve a
		// file from either the reviewer's or author's file catalog.
		args["file_ids"] = []int64{1}
		inputs = []toolbox.File{{ID: 1, Name: "sample.csv", Data: []byte(example.Sample)}}
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, nil, errors.New("示例参数无效")
	}
	raw, err = checkedScriptArgs(s.Name, schema, raw)
	if err != nil {
		return nil, nil, errors.New("模拟参数与脚本输入格式不符，file_ids 由模拟文件自动生成")
	}
	return raw, inputs, nil
}

func PrepareScriptShare(ctx context.Context, d Deps, u *store.User, st *store.ScriptTool, example store.ScriptExample) error {
	if !st.Personal || st.CreatedBy != u.ID || !scriptTestCurrent(d, st) {
		return errors.New("请先由作者测试当前版本")
	}
	_, _, err := shareInput(ctx, d, u, store.ShareDefinition(st), example)
	return err
}

type ShareTestResult struct {
	Passed bool     `json:"passed"`
	Output string   `json:"output"`
	Files  []string `json:"files,omitempty"`
}

// Test only the frozen definition, without a file-store handle, previous
// test args, plugin callbacks or an ambient authorization context.
func TestSharedProgram(ctx context.Context, d Deps, u *store.User, r *store.ScriptShare) (ShareTestResult, error) {
	var result ShareTestResult
	if u == nil || !u.IsSuperadmin || u.IsWorker || !r.Current {
		return result, store.ErrForbidden
	}
	args, inputs, err := shareInput(ctx, d, u, r.Snapshot, r.Example)
	if err != nil {
		return result, err
	}
	s := r.Snapshot
	out, err := d.Toolbox.Run(ctx, toolbox.Request{Mode: "code", Language: s.Runtime, Code: s.Source,
		ArgsJSON: string(args), Inputs: inputs, Packages: s.Packages}, nil)
	if err != nil {
		return result, errors.New("隔离试跑未完成，请检查运行环境并重试")
	}
	text := strings.TrimSpace(out.Stdout)
	result.Passed = out.ExitCode == 0 && !out.Truncated && validToolOutputs(out.Files) && text == strings.TrimSpace(r.Example.Expected)
	for _, f := range out.Files {
		result.Files = append(result.Files, textfmt.RedactSecrets(fmt.Sprintf("%s · %d 字节", f.Name, len(f.Data))))
	}
	if out.Stderr != "" {
		text += "\n" + out.Stderr
	}
	result.Output = textfmt.TruncateRunes(textfmt.RedactSecrets(text), 2400)
	return result, nil
}

func CheckShareRelease(ctx context.Context, d Deps, u *store.User, r *store.ScriptShare) error {
	if !r.Current || d.Toolbox == nil || r.TestedRuntime != d.Toolbox.String() || r.Status != "tested" {
		return errors.New("请重新测试最新版本并核对运行环境")
	}
	_, _, err := shareInput(ctx, d, u, r.Snapshot, r.Example)
	return err
}
