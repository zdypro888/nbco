# 用现有能力扩展 NBCO

向助手说明目标、能用的资料、允许采取的操作和完成条件。助手根据本轮有权使用的工具决定步骤。一次任务可以同时使用多种能力。

| 需求 | 可用方式 | 环境与权限 |
| --- | --- | --- |
| 核对上传的两份表，生成差异文件 | `run_code` 编写程序、运行和验证 | [离线容器](../deploy/toolbox/README.md)，`use_toolbox` 或原有 `manage_worker` |
| 下次遇到类似资料直接复用 | 保存为个人脚本 | 离线容器，`use_toolbox`，本人私聊确认 |
| 在代码库里改代码、用本机软件生成文档 | 将目标交给工作机。可选装本机技能 | 工作机已有权限、执行引擎和本地程序 |
| 在外部系统中查阅材料或执行操作 | 接入现有 MCP 服务 | 管理员配置服务、权限和操作范围 |
| 查公开资料、读动态网页 | `search_web`、`fetch_url`、`browse_web` | 动态网页需要离线容器和中枢受限请求代理 |

## 个人脚本

管理员可以在私聊中说“给员工 #12 授予 `use_toolbox`，目标 `_all`”。这里的 `_all` 是系统能力的权限目标，文件可读范围仍由每个文件的访问控制决定。新权限默认不授予员工，也不包含工作机管理和网页操作。

员工可以说“帮我核对这两张表每行的合计，先用几行样例验证，再把方法保存为我自己能用的工具”。助手可先用 `run_code` 试运行，再使用现有脚本管理工具。举例，以下是 `create_script_tool` 的参数，展示怎样保存一个不依赖具体表格的计算方法。

```json
{
  "scope": "personal",
  "name": "sum_cents",
  "description": "按整数分精确合计，接受含负数的列表，返回总分数。",
  "runtime": "python",
  "input_schema": {
    "type": "object",
    "properties": {"amounts": {"type": "array", "items": {"type": "integer"}}},
    "required": ["amounts"],
    "additionalProperties": false
  },
  "source": "import json\nwith open('args.json') as f:\n    print(sum(json.load(f)['amounts']))"
}
```

- 用返回的编号调用 `test_script_tool`。`args={"amounts":[100,-20,7]}` 预期 `expected_output="87"`，空列表预期 `"0"`。每次测试都会生成新版本，测试产物不进入文件库。
- 检查最新版本、使用范围和测试结果。用户在支持确认的私聊中同意后，`enable_script_tool` 启用指定版本。下一轮可按用途查找，也能通过 `list_script_tools` 和 `get_script_tool` 核对定义。
- 个人程序名自动添加 `my_<员工编号>_`。其他员工可以使用相同的短名称。修改定义后旧版本停用，镜像变更也需要重测和确认。
- 个人脚本只能运行 Python、JavaScript 或 Shell。脚本管理目录按所有者隔离，共享活动记录省略代码及个人脚本输入输出。正常会话、备份和运维数据仍按实例设置保留，程序中不要写入凭据。
- 团队共用时，先移除私有信息，由超级管理员另建并测试 `scope=team` 的工具。团队 Starlark 可组合调用者获准的工具。需要审批的操作必须回到交互入口。个人脚本不会自动转成团队脚本。

## 工作机本地技能

用 [Agent Skills](https://agentskills.io/specification) 的 `SKILL.md` 格式提供名称、用途、说明和配套文件。适用于已有命令行、桌面软件的受信任适配器、项目专用检查脚本等。NBCO 沿用现有内置执行器或选定的 Codex、Claude、DSH 和自定义引擎，无需为每个应用增加中枢代码。

试用 [CSV 比对技能](../examples/skills/compare-csv/SKILL.md) 时，把整个 `compare-csv` 目录放到工作机的可信位置，保留原工作机配置中的其他字段，合并下面的设置。

```json
{
  "skill_paths": ["/opt/nbco-skills/compare-csv"],
  "report_tools": ["python3"]
}
```

重启工作机，用 `nbco-worker doctor -config <原配置路径>` 检查 `skill:compare-csv` 和解释器。员工可提供两份测试文件，要求“在这台工作机上核对两次导出的 CSV，允许顺序不同，检查重复次数，只告诉我增减行数”。要替换或卸载技能，更新相应文件或列表并重启工作机。

工作机只装载逐个指定的绝对目录。每包须有不超过 64 KiB 的 UTF-8 `SKILL.md`，名称与目录名一致，限小写英文字母、数字和单连字符。可选 `scripts/`、`references/`、`assets/`。最多 16 包，每包最多 64 个普通文件、合计 1 MiB。隐藏文件和其他目录忽略，不支持资源链接。

启动只读文件。能力上报中只添加技能名称。任务初始提示提供简介和相对路径，模型决定是否查阅或执行。任务副本位于 `.nbco-task/current/skills/`，结束后清理，不计入交付物或验收证据。内容变更会使旧的原生会话指纹失效。

**本机技能沿用工作机账号的实际权限。** 放在只有管理员能改的目录。技能内容、命令输出可能进入模型上下文，包内不得存放凭据或私有样例。涉及浏览器登录、桌面控制或外部系统时，需要先在相应环境安装适配器、授权账号并满足操作系统权限。添加说明本身不会获得这些权限。

## 外接 MCP 服务

在中枢配置中加入已审核的 Streamable HTTP 服务。下面的地址、工具名和凭据路径是示例。换成服务实际提供的名称，凭据继续放在服务账号的 `~/.config/credentials` 中。

```json
{
  "mcp_servers": [{
    "name": "office",
    "url": "https://office.example.com/mcp",
    "headers": {"Authorization": "Bearer credential:/nbco/office/token"},
    "required_action": "superadmin",
    "allow_in_groups": false,
    "tools": {"read_document": "read", "submit_form": "write"}
  }]
}
```

修改中枢配置后，先用 `nbco -config nbco.json -check-config` 核对，再重启中枢。打开新对话，通过 `list_capabilities` 查 `office`。上游服务变更目录时，可通过 [MCP 列表变更通知](https://modelcontextprotocol.io/specification/2026-07-28/server/tools) 更新。中枢还会定期检查目录，离线服务恢复后自动重连。完整列表可用后才生效。调用通信失败时应先核对外部状态，目录刷新不会重放业务操作。

- `tools` 使用上游原名。`{}` 禁用该服务的全部工具。**省略这个字段会沿用旧版行为，接入该服务的全部工具并标记为执行型，不额外要求逐项确认。** 建议显式列出所需工具。
- 白名单中的 `read` 仅用于经核实无副作用的读取。`write` 和 `execute` 需逐次确认，群聊、直接工具 API 和脚本内部不能代为批准。服务地址、权限、操作说明或参数定义变化后要重新确认。
- `required_action` 作用于整个连接，默认 `superadmin`。不同授权范围应拆开连接，使用独立且权限最小的上游身份。中枢的用户授权不会自动映射成对方系统的逐条数据权限。
- 服务自报的只读提示不能改变本地策略。只连接可信服务，外部返回内容作为待核实的数据处理。

## 工作成果

在成员目录选择近 7、30 或 90 天，或在私聊中让助手用 `get_user_stats` 查看近 1 至 90 天的记录。本人可看自己的近期统计，超级管理员可指定 `team=true` 分页查看。既有 `view_self_intro` 授权仅保留原来的基础履历范围。普通员工看不到别人的详细成果。

- 通过和退回按周期内的验收记录归属到当时的责任人，分别按任务去重。同一任务可先退回后通过。首次通过的分母只包含首次有验收记录的任务，跨期返工不重算。
- 按时提交使用最终提交时间对照截止时间。仅统计已通过且两个时间都有记录的任务。没有样本时不显示百分比。
- 自行归档、独立委托成功单独展示。工作机独立执行从发起人和执行机各看一次，不相加。正式任务关联的执行和失败重试不计入独立成功数。
- 未提交、逾期、待补充和待验收反映当前情况。任务数量不能体现难度、贡献分配或实际耗时。用成员行的“负责任务”查看允许访问的具体工作。
