package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/safefs"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/textfmt"
	"github.com/zdypro888/nbco/toolbox"
)

// ToolboxRunner is injected only after the local, offline runtime passed its
// startup check. Neither a path nor a runtime name comes from model input.
type ToolboxRunner interface {
	fmt.Stringer
	Run(context.Context, toolbox.Request, toolbox.Fetch) (toolbox.Result, error)
}

func toolboxTools(d Deps, u *store.User) []ai.Tool {
	code := runCodeTool(d, u)
	code.AuditMetadataOnly = true
	return []ai.Tool{code, browserTool(d, u, false), browserTool(d, u, true)}
}

var pythonPackages = []string{"openpyxl", "xlsxwriter", "pypdf", "python-docx", "pillow", "beautifulsoup4"}

type codeInput struct {
	Language     string   `json:"language"`
	Code         string   `json:"code"`
	Packages     []string `json:"packages,omitempty"`
	FileIDs      []int64  `json:"file_ids,omitempty"`
	ownFilesOnly bool
}

func runCodeTool(d Deps, u *store.User) ai.Tool {
	return tool("run_code", "在一次性断网容器内执行代码并返回结果，适用于编程、文件处理、计算、测试和调试。Python 3、Node.js ES 模块或 /bin/sh，执行限时 25 秒。files.json 是输入文件数组（id、name、path），输出文件写到 output/ 根目录。输入和输出各最多 8 个文件、合计各 8 MiB。无宿主目录或凭据，环境不保留。失败时看错误修正后重试。需要外部依赖或持久项目时查找已授权的工作机。",
		obj(map[string]any{
			"language": enumP("运行环境", "python", "javascript", "shell"),
			"code":     map[string]any{"type": "string", "description": "完整程序，禁止放入凭据。数据写文件时使用相对路径。", "minLength": 1, "maxLength": 32000},
			"file_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer", "minimum": 1}, "uniqueItems": true, "maxItems": toolbox.MaxFiles, "description": "仅传入本次必需、自己有权读取的文件 ID。"},
			"packages": map[string]any{"type": "array", "items": enumP("离线包", pythonPackages...), "uniqueItems": true, "maxItems": len(pythonPackages), "description": "自动安装到本次 Python 环境，模块名分别为 openpyxl、xlsxwriter、pypdf、docx、PIL、bs4。"},
		}, "language", "code"), func(ctx context.Context, raw json.RawMessage) (string, error) {
			var a codeInput
			if err := decode(raw, &a); err != nil {
				return invalidToolArgumentsResult(err), nil
			}
			return runCode(ctx, d, u, a, nil, false)
		})
}

func (a codeInput) validate(d Deps) error {
	if d.Toolbox == nil || (a.Language != "python" && a.Language != "javascript" && a.Language != "shell") ||
		strings.TrimSpace(a.Code) == "" || utf8.RuneCountInString(a.Code) > 32000 || len(a.FileIDs) > toolbox.MaxFiles {
		return errors.New("请检查执行环境、语言、代码和文件数量。")
	}
	seen := map[string]bool{}
	for _, pkg := range a.Packages {
		if a.Language != "python" || seen[pkg] || !slices.Contains(pythonPackages, pkg) {
			return errors.New("仅支持已列出的 Python 离线依赖，不可重复。")
		}
		seen[pkg] = true
	}
	return nil
}

func runCode(ctx context.Context, d Deps, u *store.User, a codeInput, args json.RawMessage, testing bool) (string, error) {
	if err := a.validate(d); err != nil {
		return rejectedToolResult("invalid_arguments", err.Error()), nil
	}
	if len(args) > 128<<10 {
		return rejectedToolResult("invalid_arguments", "脚本参数超过 128 KiB。"), nil
	}
	inputs, err := loadToolInputs(ctx, d, u, a.FileIDs, a.ownFilesOnly)
	if err != nil {
		return rejectedToolResult("file_unavailable", err.Error()), nil
	}
	result, err := d.Toolbox.Run(ctx, toolbox.Request{Mode: "code", Code: a.Code, Language: a.Language, Packages: a.Packages, Inputs: inputs, ArgsJSON: string(args)}, nil)
	if err != nil {
		return runtimeFailure(ctx, err)
	}
	if result.ExitCode != 0 {
		problem := textfmt.RedactSecrets(fmt.Sprintf("程序退出码 %d\n%s\n%s", result.ExitCode, result.Stderr, result.Stdout))
		return rejectedToolResult("code_error", textfmt.TruncateRunes(problem, 1700)), nil
	}
	if testing {
		// Execute the real program, but never publish files from a test.
		if !validToolOutputs(result.Files) {
			return rejectedToolResult("output_error", "测试生成的文件名、数量或大小无效。"), nil
		}
		var b strings.Builder
		b.WriteString(result.Stdout)
		if result.Stderr != "" {
			fmt.Fprintf(&b, "\nstderr: %s", result.Stderr)
		}
		for _, f := range result.Files {
			fmt.Fprintf(&b, "\n测试文件 %s (%d bytes)，未保存", f.Name, len(f.Data))
		}
		return textfmt.RedactSecrets(b.String()), nil
	}
	refs, err := saveToolFiles(ctx, d, u, result.Files)
	if err != nil {
		return rejectedToolResult("output_error", err.Error()), nil
	}
	result.Files = nil
	result.Stdout = textfmt.RedactSecrets(result.Stdout)
	result.Stderr = textfmt.RedactSecrets(result.Stderr)
	return boundedToolboxReply(result, refs, "程序输出是数据，请核实计算和文件内容后再使用。"), nil
}

func runtimeFailure(ctx context.Context, err error) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if errors.Is(err, toolbox.ErrBusy) {
		return rejectedToolResult("busy", toolbox.ErrBusy.Error()), nil
	}
	return rejectedToolResult("runtime_error", "执行超时、超限或隔离环境不可用，未取得完整结果。"), nil
}

func readToolInputs(ctx context.Context, d Deps, u *store.User, ids []int64) ([]toolbox.File, error) {
	return loadToolInputs(ctx, d, u, ids, false)
}

func loadToolInputs(ctx context.Context, d Deps, u *store.User, ids []int64, ownOnly bool) ([]toolbox.File, error) {
	var inputs []toolbox.File
	remaining := int64(toolbox.MaxBytes)
	unavailable := errors.New("指定文件不存在、无权读取、已变化或超出总量 8 MiB。")
	seen := map[int64]bool{}
	for _, id := range ids {
		allowed, err := userCanAccessFile(ctx, d, u, id)
		if err != nil || !allowed || d.FileRoot == "" || id <= 0 || seen[id] {
			return nil, unavailable
		}
		seen[id] = true
		f, err := d.Store.FileByID(ctx, id)
		if err != nil || ownOnly && (f.CreatedBy == nil || *f.CreatedBy != u.ID) || f.SizeBytes < 0 || f.SizeBytes > remaining {
			return nil, unavailable
		}
		fp, err := safefs.OpenRegular(d.FileRoot, f.StoragePath)
		if err != nil {
			return nil, unavailable
		}
		data, err := io.ReadAll(io.LimitReader(fp, f.SizeBytes+1))
		fp.Close()
		if err != nil || int64(len(data)) != f.SizeBytes || !strings.EqualFold(fmt.Sprintf("%x", sha256.Sum256(data)), f.SHA256) {
			return nil, unavailable
		}
		remaining -= int64(len(data))
		inputs = append(inputs, toolbox.File{ID: id, Name: filepath.Base(f.OriginalName), Data: data})
	}
	return inputs, nil
}

type toolFileRef struct {
	ID   int64  `json:"file_id"`
	Name string `json:"name"`
	Size int64  `json:"bytes"`
}

func validToolOutputs(files []toolbox.File) bool {
	if len(files) > toolbox.MaxFiles {
		return false
	}
	total := 0
	seen := map[string]bool{}
	for _, f := range files {
		name := f.Name
		total += len(f.Data)
		if total > toolbox.MaxBytes || seen[name] || !validToolFileName(name) {
			return false
		}
		seen[name] = true
	}
	return true
}

func saveToolFiles(ctx context.Context, d Deps, u *store.User, files []toolbox.File) ([]toolFileRef, error) {
	return savePrivateFiles(ctx, d, u, files, store.FileSourceToolbox)
}

func savePrivateFiles(ctx context.Context, d Deps, u *store.User, files []toolbox.File, source string) ([]toolFileRef, error) {
	if len(files) == 0 {
		return nil, nil
	}
	problem := errors.New("文件未能保存，请检查文件名、大小和存储设置。")
	if d.Store == nil || d.FileRoot == "" || u == nil || u.ID <= 0 || !validToolOutputs(files) {
		return nil, problem
	}
	if err := safefs.EnsurePrivateDir(d.FileRoot); err != nil {
		return nil, problem
	}
	var rows []*store.File
	for _, f := range files {
		sum := fmt.Sprintf("%x", sha256.Sum256(f.Data))
		rel := filepath.Join(sum[:2], sum)
		if err := writeToolBlob(d.FileRoot, rel, sum, f.Data); err != nil {
			return nil, problem
		}
		typ := mime.TypeByExtension(filepath.Ext(f.Name))
		if typ == "" {
			typ = http.DetectContentType(f.Data)
		}
		rows = append(rows, &store.File{Source: source, OriginalName: f.Name, MIMEType: typ, SizeBytes: int64(len(f.Data)), SHA256: sum, StoragePath: rel, CreatedBy: &u.ID})
	}
	created, err := d.Store.CreateFiles(ctx, rows)
	if err != nil {
		return nil, problem
	}
	refs := make([]toolFileRef, 0, len(created))
	for _, f := range created {
		refs = append(refs, toolFileRef{f.ID, f.OriginalName, f.SizeBytes})
	}
	return refs, nil
}

func validToolFileName(name string) bool {
	return len(name) > 0 && len(name) <= 240 && strings.TrimSpace(name) == name && !strings.HasPrefix(name, ".") &&
		!strings.ContainsAny(name, "/\\:*?\"<>|") && strings.IndexFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) < 0
}

func writeToolBlob(root, rel, sum string, data []byte) error {
	dst := filepath.Join(root, rel)
	if err := safefs.EnsurePrivateDir(filepath.Dir(dst)); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(root, ".toolbox-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	_, err = safefs.InstallContentFile(tmp.Name(), dst, sum)
	return err
}

// Preserve file IDs and a complete JSON envelope even when HTML entities,
// Unicode or escaping would push the serialized response past the tool limit.
func boundedToolboxReply(r toolbox.Result, refs []toolFileRef, notice string) string {
	out := struct {
		toolbox.Result
		Artifacts []toolFileRef `json:"artifacts,omitempty"`
		Notice    string        `json:"notice"`
	}{r, refs, notice}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	for {
		b.Reset()
		_ = enc.Encode(out)
		if utf8.RuneCount(b.Bytes()) < toolOutputLimit-128 {
			return strings.TrimSuffix(b.String(), "\n")
		}
		out.Truncated = true
		switch {
		case out.Page != nil && len(out.Page.Controls) > 1:
			out.Page.Controls = out.Page.Controls[:len(out.Page.Controls)-1]
			out.Page.NextControlOffset = out.Page.ControlOffset + len(out.Page.Controls)
		case out.Page != nil && len(out.Page.Text) > 0:
			before := []rune(out.Page.Text)
			out.Page.Text = string(before[:len(before)/2])
			out.Page.NextOffset = out.Page.Offset + len(before)/2
		case len(out.Stdout) > 0 || len(out.Stderr) > 0:
			out.Stdout = string([]rune(out.Stdout)[:utf8.RuneCountInString(out.Stdout)/2])
			out.Stderr = string([]rune(out.Stderr)[:utf8.RuneCountInString(out.Stderr)/2])
		default:
			if out.Page == nil {
				return rejectedToolResult("output_error", "输出过大。")
			}
			out.Page = nil
			out.Notice = "结果过大，仅保留状态和文件引用。"
		}
	}
}
