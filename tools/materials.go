package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/workerproto"
)

const MaterialLearningResultHandler = "material_learning.v1"

const materialLearningResultSchemaJSON = `{
  "type":"object",
  "additionalProperties":false,
  "required":["knowledge","entities","rules","skills","questions"],
  "properties":{
    "knowledge":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["title","content","tags","confidence","evidence"],"properties":{"title":{"type":"string","minLength":1},"content":{"type":"string","minLength":1},"tags":{"type":"array","items":{"type":"string"}},"confidence":{"type":"number","minimum":0,"maximum":1},"evidence":{"type":"object"}}}},
    "entities":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["entity_type","name","content","file_id","confidence","evidence"],"properties":{"entity_type":{"type":"string","enum":["customer","project","contract","policy","contact","asset","system"]},"name":{"type":"string","minLength":1},"content":{"type":"string"},"file_id":{"type":"integer","minimum":0},"confidence":{"type":"number","minimum":0,"maximum":1},"evidence":{"type":"object"}}}},
    "rules":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["title","content","scope","tags","confidence","evidence"],"properties":{"title":{"type":"string","minLength":1},"content":{"type":"string","minLength":1},"scope":{"type":"string","minLength":1},"tags":{"type":"array","items":{"type":"string"}},"confidence":{"type":"number","minimum":0,"maximum":1},"evidence":{"type":"object"}}}},
    "skills":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["title","trigger","summary","procedure","constraints","scope","tags","confidence","evidence"],"properties":{"title":{"type":"string","minLength":1},"trigger":{"type":"string","minLength":1},"summary":{"type":"string","minLength":1},"procedure":{"type":"string","minLength":1},"constraints":{"type":"string"},"scope":{"type":"string","minLength":1},"tags":{"type":"array","items":{"type":"string"}},"confidence":{"type":"number","minimum":0,"maximum":1},"evidence":{"type":"object"}}}},
    "questions":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["title","content","evidence"],"properties":{"title":{"type":"string","minLength":1},"content":{"type":"string","minLength":1},"evidence":{"type":"object"}}}}
  }
}`

func materialLearningResultSchema() json.RawMessage {
	return json.RawMessage(materialLearningResultSchemaJSON)
}

type materialAnalysisArgs struct {
	FileIDs     []int64 `json:"file_ids"`
	Instruction string  `json:"instruction"`
	WorkerID    int64   `json:"worker_id"`
	Title       string  `json:"title"`
}

func materialTools(d Deps, u *store.User) []ai.Tool {
	return []ai.Tool{
		asynchronousTool(tool("analyze_company_materials", fmt.Sprintf("把已上传到 %s 的公司资料文件交给发起人名下的 worker 深度分析，并要求它输出结构化学习候选。适合 PDF/XLSX/TXT/照片等资料整理；%s 会在 worker 提交后抽取候选，供入库审核/发布。简单文本信息直接保存，不必派 worker。", instanceBrand(d), instanceBrand(d)),
			obj(map[string]any{
				"file_ids":    arr("integer", "系统文件 ID 列表（/api/files 上传或任务附件里的真实文件 ID）"),
				"instruction": p("string", "整理目标，例如：提炼公司基本信息、制度、联系人、项目背景、风险点"),
				"worker_id":   p("integer", "指定自己名下 worker，可选；不填自动选择自己名下在线/最近在线 worker"),
				"title":       p("string", "任务标题，可选"),
			}, "file_ids", "instruction"),
			func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args materialAnalysisArgs
				if err := decode(raw, &args); err != nil {
					return err.Error(), nil
				}
				return startMaterialAnalysis(ctx, d, u, args)
			})),
	}
}

func startMaterialAnalysis(ctx context.Context, d Deps, u *store.User, args materialAnalysisArgs) (string, error) {
	if d.Store == nil {
		return "资料分析工作流需要可用的存储服务；当前入口未装配 Store。", nil
	}
	if len(args.FileIDs) == 0 {
		return "file_ids 不能为空。请先通过 /api/files 上传文件，或使用已有系统文件 ID。", nil
	}
	instruction := strings.TrimSpace(args.Instruction)
	if instruction == "" {
		return "instruction 不能为空。", nil
	}
	if msg, err := checkWorkerInputs(ctx, d, u, args.FileIDs); err != nil || msg != "" {
		return msg, err
	}
	job := dispatchJob{Kind: store.TaskKindMaterials, Text: dispatchBrief(args.Title, instruction, "", "")}
	worker, err := pickOwnedWorker(ctx, d, u, args.WorkerID, job, args.FileIDs)
	if err != nil {
		return err.Error(), nil
	}
	pj, err := d.Store.EnsureCompanyIntelligenceProject(ctx, u.ID)
	if err != nil {
		return "", err
	}
	title := strings.TrimSpace(args.Title)
	if title == "" {
		title = "整理公司资料"
	}
	t, err := d.Store.CreateMaterialTaskWithWorkerRun(ctx, &store.Task{
		ProjectID: pj.ID, AssignerID: u.ID, AssigneeID: worker.ID, Kind: job.Kind,
		Title:       title,
		Goal:        fmt.Sprintf("把公司资料读成可复用、可审计、可检索的 %s 学习资产。", instanceBrand(d)),
		Description: materialAnalysisPrompt(instanceBrand(d), instruction),
		Acceptance:  "提交自然语言摘要，并按本次 Worker Run 下发的结构化结果契约提供可审计的学习候选。",
		Priority:    "high",
	}, args.FileIDs, "公司资料分析输入", store.WorkerRunSpec{
		Executor: workerproto.ExecutorAgent, ScopeType: "materials",
		ScopeKey: "materials:company-intelligence", ScopeTitle: "Company material analysis",
		ResultRequired: true, ResultSchema: materialLearningResultSchema(), ResultHandler: MaterialLearningResultHandler,
	}, store.MaterialTaskSpec{
		OwnerID: u.ID, Title: title, Instruction: instruction, FileScope: interactionChannel(ctx),
	})
	if err != nil {
		return "", err
	}
	wakeWorker(d, worker)
	return acceptedTaskResult(ctx, t.ID, fmt.Sprintf("已创建资料分析任务（%s），分配给 AI 员工 %s（%s），附带 %d 个文件。提交结果后 %s 会抽取学习候选。", internalRef("任务", t.ID), worker.Name, internalRef("worker", worker.ID), len(args.FileIDs), instanceBrand(d))), nil
}

func checkWorkerInputs(ctx context.Context, d Deps, u *store.User, ids []int64) (string, error) {
	for _, id := range ids {
		ok, err := userCanAccessFile(ctx, d, u, id)
		if err != nil {
			return "", err
		}
		if !ok {
			return fmt.Sprintf("你无权访问%s。", internalRef("文件", id)), nil
		}
	}
	return "", nil
}

func pickOwnedWorker(ctx context.Context, d Deps, u *store.User, workerID int64, job dispatchJob, fileIDs []int64) (*store.User, error) {
	if workerID > 0 {
		w, err := d.Store.UserByID(ctx, workerID)
		if err != nil || !w.IsWorker {
			return nil, errors.New("指定的 worker 不存在")
		}
		if !u.IsSuperadmin && (w.OwnerID == nil || *w.OwnerID != u.ID) {
			return nil, errors.New("只能指定自己名下的 worker")
		}
		if w.Status != store.UserActive {
			return nil, errors.New("指定 worker 已停用")
		}
		return w, nil
	}
	// 自动选择严格按发起人 owner 维度：谁安排资料分析，就调用谁名下的
	// worker。超管也默认用自己名下 worker；确需调别人的 worker 时显式传 worker_id。
	ws, err := d.Store.ListWorkers(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	if len(ws) == 0 {
		return nil, errors.New("你名下没有可用 worker。请先 create_worker 并完成绑定")
	}
	var active []*store.User
	for _, w := range ws {
		if w.Status == store.UserActive {
			active = append(active, w)
		}
	}
	if len(active) == 0 {
		return nil, errors.New("你名下 worker 都已停用")
	}
	pool, err := loadDispatchPool(ctx, d, active)
	if err != nil {
		return nil, err
	}
	if len(fileIDs) > 0 && len(active) > 1 && d.SubcallAI != nil {
		job.FileTypes, err = d.Store.DispatchFileTypes(ctx, fileIDs)
		if err != nil {
			return nil, err
		}
	}
	plan := planDispatchBatch(ctx, d, u, []dispatchJob{job}, pool.workers, pool.caps)[0]
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return pool.pick(d, plan).w, nil
}

func materialAnalysisPrompt(brandName, instruction string) string {
	return strings.TrimSpace(fmt.Sprintf(`请分析本任务附件中的公司资料。

用户目标：
%s

工作要求：
1. 下载并阅读 worker 任务提示中列出的全部附件路径；PDF、XLSX、TXT、图片都要尽力提取事实。
2. 输出一份简洁摘要：资料讲了什么、确认了哪些公司事实、有哪些疑问或冲突。
3. 只提取有长期价值的信息，不要把一次性状态、寒暄、无证据猜测写成学习候选。
4. 对每条候选保留 evidence，写明来自哪个文件/工作表/页码/图片观察；不确定时降低 confidence。
5. 不要直接改系统数据库；由 %s 中枢接收机器结果后入库或进入审核。
6. 按任务下发的 JSON Schema 分别给出 knowledge、entities、rules、skills、questions；没有内容的类别使用空数组，不要把机器结果混进自然语言摘要。`, instruction, brandName))
}
