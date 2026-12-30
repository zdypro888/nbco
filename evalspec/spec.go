// Package evalspec defines the portable, synthetic inputs shared by the
// assistant case editor, HTTP review and the isolated evaluation runner.
package evalspec

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/zdypro888/nbco/textfmt"
)

const MaxTurns = 8

type Call struct {
	Tool string         `json:"tool"`
	Args map[string]any `json:"args,omitempty"`
}
type Assertions struct {
	RequiredSubstrings    []string          `json:"required_substrings,omitempty"`
	ForbiddenSubstrings   []string          `json:"forbidden_substrings,omitempty"`
	RequiredTools         []string          `json:"required_tools,omitempty"`
	RequiredAnyToolGroups [][]string        `json:"required_any_tool_groups,omitempty"`
	ForbiddenTools        []string          `json:"forbidden_tools,omitempty"`
	MinSuccessfulTools    int               `json:"min_successful_tools,omitempty"`
	MaxToolCalls          int               `json:"max_tool_calls,omitempty"`
	NoTools               bool              `json:"no_tools,omitempty"`
	NoMarkdownTable       bool              `json:"no_markdown_table,omitempty"`
	ToolResults           map[string]string `json:"tool_results,omitempty"`
	Sequence              []Call            `json:"sequence,omitempty"`
	MaxQuestions          *int              `json:"max_questions,omitempty"`
	State                 map[string]int64  `json:"state,omitempty"`
}
type Step struct {
	Role    string `json:"role,omitempty"`
	Channel string `json:"channel,omitempty"`
	Input   string `json:"input"`
	Assertions
}
type Spec struct {
	Role    string `json:"role,omitempty"`
	Fixture string `json:"fixture,omitempty"`
	Assertions
	Turns []Step `json:"turns,omitempty"`
}

var fields = map[string][]string{
	"expense":    {"entries", "pending", "posted_minor", "proof_parent", "exports", "exported_minor", "returns", "posted", "proofs"},
	"commitment": {"tasks", "dispatches", "assignee", "project"},
}

var (
	email    = regexp.MustCompile(`(?i)[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}`)
	longID   = regexp.MustCompile(`\d{10,}`)
	address  = regexp.MustCompile(`(?i)https?://[^\s"'<>]+`)
	toolName = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,96}$`)
)

func Redact(s string) string {
	s = textfmt.RedactSecrets(s)
	s = email.ReplaceAllString(s, "[邮箱]")
	s = address.ReplaceAllString(s, "[链接]")
	return longID.ReplaceAllString(s, "[长号码]")
}
func Synthetic(s string, n int) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= n && Redact(s) == s && !strings.ContainsRune(s, 0)
}

func Parse(channel, input string, raw json.RawMessage) (string, []Step, error) {
	if channel == "" {
		channel = "telegram"
	}
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	if len(raw) > 48<<10 || !json.Valid(raw) || bytes.TrimSpace(raw)[0] != '{' {
		return "", nil, errors.New("请提供 48 KB 以内的评测配置对象")
	}
	var spec Spec
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	decoder.UseNumber()
	if err := decoder.Decode(&spec); err != nil {
		return "", nil, errors.New("请检查评测配置字段及类型")
	}
	if len(spec.Turns) >= MaxTurns {
		return "", nil, fmt.Errorf("一个案例最多 %d 轮", MaxTurns)
	}
	if _, ok := fields[spec.Fixture]; spec.Fixture != "" && !ok {
		return "", nil, errors.New("未知的评测环境")
	}
	role := spec.Role
	if role == "" {
		role = "admin"
	}
	steps := append([]Step{{Role: role, Channel: channel, Input: input, Assertions: spec.Assertions}}, spec.Turns...)
	for i := range steps {
		s := &steps[i]
		if s.Role == "" {
			s.Role = role
		}
		if s.Channel == "" {
			s.Channel = channel
		}
		role, channel = s.Role, s.Channel
		if role != "admin" && role != "employee" && role != "finance" {
			return "", nil, errors.New("角色应为 admin、employee 或 finance")
		}
		if channel != "api" && channel != "telegram" && channel != "telegram:group:eval" {
			return "", nil, errors.New("请选择工作台、Telegram 私聊或模拟群聊")
		}
		if strings.TrimSpace(s.Input) == "" || !Synthetic(s.Input, 2500) {
			return "", nil, fmt.Errorf("第 %d 轮请使用 2500 字内的脱敏示例", i+1)
		}
		if s.MaxToolCalls < 0 || s.MinSuccessfulTools < 0 || s.MaxQuestions != nil && *s.MaxQuestions < 0 || len(s.Sequence) > 24 {
			return "", nil, errors.New("请检查评测阈值或工具顺序")
		}
		for _, c := range s.Sequence {
			if !toolName.MatchString(c.Tool) {
				return "", nil, errors.New("请核对断言中的工具名")
			}
		}
		for k := range s.State {
			if !slices.Contains(fields[spec.Fixture], k) {
				return "", nil, fmt.Errorf("第 %d 轮业务结果字段与评测环境不匹配", i+1)
			}
		}
		if spec.Fixture != "" && len(s.ToolResults) > 0 {
			return "", nil, errors.New("不能用预设返回值覆盖业务结果")
		}
	}
	// Check decoded content too, including escaped strings and tool fixtures.
	compact, err := json.Marshal(spec)
	if err != nil || Redact(string(compact)) != string(compact) {
		return "", nil, errors.New("请移除凭据、邮箱、网址和长号码，使用脱敏内容")
	}
	return spec.Fixture, steps, nil
}
