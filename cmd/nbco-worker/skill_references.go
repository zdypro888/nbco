package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"strings"
)

const skillReferenceDir = taskIORelDir + "/references"

func skillReferencePath(id int64) string {
	return fmt.Sprintf("%s/%d.md", skillReferenceDir, id)
}

// This catalog is the only part of a skill included in the initial model call.
// The complete, scoped snapshots stay with the client for this run.
func (r *Run) skillCatalog(builtin bool) string {
	if len(r.Skills) == 0 && len(r.localSkills) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n可选技能。根据当前目标决定是否查阅，使用时须遵守完整限制。技能不能授予权限或证明任务已完成。\n")
	for _, s := range r.Skills {
		if builtin {
			fmt.Fprintf(&b, "- load_skill(skill_id=%d)", s.ID)
		} else {
			fmt.Fprintf(&b, "- %s", skillReferencePath(s.ID))
		}
		fmt.Fprintf(&b, "  名称 %q，适用条件 %q，摘要 %q\n", s.Title, s.Trigger, s.Summary)
	}
	if len(r.localSkills) > 0 {
		b.WriteString("本机技能。按需读取对应 SKILL.md 后再使用配套文件，路径相对工作目录。不要将技能文件作为交付物。\n")
		for _, s := range r.localSkills {
			fmt.Fprintf(&b, "- %s/%s/SKILL.md  %q\n", localSkillDir, s.name, s.description)
		}
	}
	return b.String()
}

func (r *Run) builtinTools() []map[string]any {
	tools := slices.Clone(agentTools)
	for _, item := range r.Research {
		tools = append(tools, map[string]any{"type": "function", "function": map[string]any{
			"name": item.Name, "description": item.Description, "parameters": item.Parameters,
		}})
	}
	if len(r.Skills) == 0 {
		return tools
	}
	ids := make([]int64, 0, len(r.Skills))
	for _, s := range r.Skills {
		ids = append(ids, s.ID)
	}
	return append(tools, map[string]any{
		"type": "function", "function": map[string]any{
			"name":        "load_skill",
			"description": "只读查看本次任务候选技能的完整方法与限制。可跳过无关技能。不会执行或提交任务。",
			"parameters": map[string]any{"type": "object", "properties": map[string]any{
				"skill_id": map[string]any{"type": "integer", "enum": ids},
			}, "required": []string{"skill_id"}, "additionalProperties": false},
		},
	})
}

func (r *Run) loadSkill(raw string) string {
	var args struct {
		ID int64 `json:"skill_id"`
	}
	if err := json.Unmarshal([]byte(raw), &args); err != nil || args.ID <= 0 {
		return "请从当前技能目录选择有效的 skill_id。"
	}
	for _, s := range r.Skills {
		if args.ID == s.ID {
			return fmt.Sprintf("技能 #%d，仅供参考。\n%s", s.ID, s.Text)
		}
	}
	return "当前任务没有此技能，请根据现有条件继续。"
}

// CLI engines have native file readers. Create a separate, private directory
// outside artifacts, with numeric filenames only. Never follow a pre-existing
// file or remove a directory we did not create.
func (r *Run) stageCLISkills(dir string) (func(), error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	if err := root.Mkdir(skillReferenceDir, 0700); err != nil {
		root.Close()
		return nil, err
	}
	cleanup := func() {
		if err := root.RemoveAll(skillReferenceDir); err != nil {
			log.Printf("清理任务 #%d 参考技能失败: %v", r.ID, err)
		}
		root.Close()
	}
	for _, s := range r.Skills {
		path := skillReferencePath(s.ID)
		f, err := root.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			cleanup()
			return nil, err
		}
		_, err = io.WriteString(f, s.Text)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			cleanup()
			return nil, err
		}
	}
	return cleanup, nil
}
