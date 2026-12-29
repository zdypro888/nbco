# 从 0100 升级到 0107

本次升级保留原任务接口和既有配置读取方式。新版本在启动时自动迁移数据库，Web 静态资源随中枢一起发布。先用测试实例演练，再安排生产切换。

## 切换前

1. 留存旧二进制、部署参数和配置。停止向旧实例写入，备份 PostgreSQL 和 `file_store_path` 内的原件。恢复时数据库记录和文件原件必须对应。参见 [备份说明](../deploy/backup/README.md)。
2. 使用 Go 1.27.5 构建，或使用仓库内的 Dockerfile。执行 `go build -o nbco ./cmd/nbco` 后，在**实际服务账户**下运行 `./nbco -config nbco.json -check-config`。它只检查本地配置、凭据引用与时区，数据库连通性、模型授权和 Telegram 投递另行验证。
3. 保留 `~/.config/credentials` 原有 JSON 结构。只在配置中填写对应的 `credential:/…` 路径。自托管 Qdrant 或本地 Telegram Bot API 若采用新版 systemd 模板，先安装 [启动器及服务配置](../deploy/README.md)。两个服务的字段名和 Bot token 含义不同。
4. Compose 保持 PostgreSQL 17 和 Qdrant 1.18，更新到 17.12 和 1.18.3。Qdrant Go 客户端固定 1.19.4。自行维护集群时按 [官方升级顺序](https://qdrant.tech/documentation/operations/upgrades/) 逐个小版本升级，客户端与服务端版本差控制在一个小版本内。
5. Eino 采用本次 [ihtml 依赖组合](https://github.com/zdypro888/ihtml/blob/ad22e2927b7c48a833ae7daef414ca49e533c887/go.mod) 对应的 `269a188d3782`。更新 Eino 时同时验证 Claude 适配器、模型使用量、会话读写、跨重启审批和上下文压缩。单独改为 `v0.10.0-alpha.35` 在这套依赖下缺少 Claude 适配器使用的 `CacheWriteTokens` 字段。
6. 更新部署文件时一并保留 `docker-compose.local.yml`，完整版 `docker-compose.yml` 会继承其中的 PostgreSQL 和中枢服务定义。原项目仍使用 `nbco.json` 和原来的命名卷。不要把 `nbco-local` 的全新实例当作旧项目的升级入口。
7. 若启用 Telegram 且填写了 `superadmins`，核对其中的正整数用户 ID。首次设置请用指定账号私聊 `/start`，旧示例里的演示 ID 应删掉。已有的活跃管理员继续沿用。没有指定名单时，在开放外部访问前完成首次设置。

### 旧 Compose 实例的附件

旧版默认 `files` 目录位于中枢容器的 `/files`。如果之前未挂卷，这些文件会随容器删除而丢失。**在重建旧容器前**执行下列步骤。已有自定义挂载的实例应保留原路径和卷，并相应修改 Compose 映射。

1. 用原部署的 Compose 项目名和参数停止中枢，保留原容器。用 `docker cp <旧容器名>:/files/. <空的备份目录>/` 复制附件并核对文件数和容量。自定义了 `file_store_path` 时使用实际路径。不要把备份放进源码目录。
2. 完成备份后，使用 [README 中的 Compose 文件组合和环境变量](../README.md#使用-docker-compose)，先 `docker compose … create --build nbco` 创建中枢。此时不要启动服务。新建的 `files` 命名卷应挂到 `/files`。
3. 确认新卷为空，执行 `docker cp <备份目录>/. <新中枢容器名>:/files/`，核对读取权限与文件数。使用同一个 Compose 项目名运行 `up -d --wait`，打开历史任务并下载一份旧附件。保留原备份，避免执行 `down -v`。

## 从网页领取工作机绑定码

本版网页对话新签发的工作机绑定码由发起人在「AI 员工」详情里主动查看。模型和网页对话记录只接收领取说明。绑定码在原有 `worker_bind_codes` 行中保留到兑换、补发、停用或到期清理，最长有效期 24 小时。读取时重新检查发起人的有效委托、账号状态和员工归属。旧对话、旧码和其他渠道的领取方式保持原样。

可通过 `GET /api/admin/workers?downloads=1` 的 `binding_expires_at` 查看可领取状态。由控制中心按需请求 `POST /api/admin/workers/{id}/binding-code`，不缓存响应。接口不创建账号、签发新码或授予权限。动态工作台代理不能读取该值。

## 已使用工作机容器时

`deploy/worker-sandbox` 的默认 Compose 现在从源码构建内置智能体，构建上下文需要整个仓库。如果要保留 Codex 或 Claude CLI，请在更新前按[工作机容器说明](../deploy/worker-sandbox/README.md#需要-codex-或-claude-cli-时)叠加 `docker-compose.cli.yml`，确认中枢已提供对应平台客户端及 `.sha256` 文件。保留原 Compose 项目名和两份命名卷。已有工作机先执行 `doctor`，无需重新绑定。确认旧配置里没有留存绑定码。

## 启动与回归

`0101_review_revision.sql` 为决策添加 `review_revision` 和未关闭任务的引用索引。已处理的当前提交继续关闭。打回后重提的任务在刷新决策队列时重新开放，沿用原决策编号。旧的逾期、孤儿等决策保留原处理方式。迁移会更新历史验收记录并创建索引，大表请安排维护窗口。

| 版本 | 升级内容 | 复查要点 |
| --- | --- | --- |
| `0102_web_inbox.sql` | 为个人通知增加站内记录及未读、文件与任务索引 | 没有绑定 Telegram 但有 Web 登录凭据的成员可以接收后续通知。历史外部投递不会重新发一遍 |
| `0103_web_chat_history.sql` | 为已完成的对话轮次增加按用户和渠道分页的索引 | 旧 Web 对话可继续查看，REST 和 Telegram 的会话保持分开。对话量较大时为索引构建预留时间 |
| `0104_inbox_context.sql` | 站内通知可记录业务发生时间和对应验收版本 | 旧通知的新增字段允许为空。新通知可以提示延迟和已经处理的验收 |
| `0105_review_feedback.sql` | 给正式验收记录标注结论，按任务建立部分索引 | 历史进度原样保留。既有文字不会自动变成正式返工要求。进度表较大时给索引构建预留维护窗口 |
| `0106_worker_practices.sql` | 增加项目经验、发布版本、试用记录和工作机用量关联 | 旧验收不生成草稿或试用记录，旧用量的执行关联保持为空。参见[项目经验与工作机兼容性](#项目经验与工作机兼容性) |
| `0107_telegram_followups.sql` | 新增群聊跟进处理记录及工作证据索引 | 沿用现有事件监控，发起人私聊 `/followups` 或进入[群聊跟进](telegram-followups.md)复查。近 30 天旧风险可见，不自动派发或补发提醒 |

`schema_migrations` 已包含部分版本时只会继续应用尚未执行的文件。生产切换前可在**独立测试库**中运行以下回归。它在临时 schema 内依次写入 0100 的任务、历史验收、对话和附件，0102 的站内信、0104 的普通进度、0105 的正式验收和用量记录，再验证迁移到最新版本和重复启动的结果。

```bash
go test -p 1 -count=1 -run '^TestUpgradeFrom0100PreservesWork$' ./store
```

需先按 [测试说明](../README.md#测试) 设置 `NBCO_TEST_PG_DSN`。不设置时该用例会跳过。

```bash
curl -fsS http://127.0.0.1:8900/healthz
curl -fsS http://127.0.0.1:8900/readyz
curl -fsS http://127.0.0.1:8900/version
```

`/healthz` 检查数据库。`/readyz` 在启用 Telegram 时还检查网关就绪。随后在 Web 刷新看板，核对旧决策、文件、对话和 Worker 在线状态。模型与外部投递需要用自己的测试实例单独验收。

**先升级中枢，再升级工作机。** 新版 `nbco-worker doctor` 会为内置智能体查询 `GET /api/worker/runtime?engine=builtin`，旧中枢只认识 `codex`。请在重启前检查 `ai.base_url`。如果它为空，主对话仍可使用服务商默认地址，内置智能体和 Codex 中枢模式的代理通道保持关闭。找不到本机 CLI 时工作机会回退到内置智能体。详见[工作机引擎选择](../README.md#选择工作机引擎)。

- 首页需保持 `no-store`。若反向代理对文件名有限制，请允许 `/assets/<版本>/<文件名>` 和 `/ui/`。站内未读数使用有界等待，反向代理读取超时建议大于 25 秒。已打开的旧标签页请刷新。
- 从公网打开“AI 员工”，下载工作机客户端和对应的 `.sha256` 文件，核对校验值。两者都应返回 `Cache-Control: no-store`。如果 Windows 旧直链仍命中缓存，请使用刷新后的页面链接，并检查 CDN 对 `/downloads/worker/` 的缓存设置。校验不一致时不要运行下载的文件。
- 网页登录按标签页保存。旧浏览器凭据首次成功登录后转入当前标签页，确认个人 Token 已妥善保管再退出。另开标签页验证成员邀请、令牌登录和已读状态。不同用户应各自只看到自己的通知。
- 在“对话”连续完成两次问答，刷新后检查问题和答案仍逐一对应。若有未过期的确认卡，重新打开对话应只展示预览。核对后只有明确选择确认才会授权。若升级前打开的卡片已失效，请刷新并重新核对。
- 用非生产账号派发一条任务，记录进度后带文件提交，打回补充并重新提交，核对原文件、历史意见和本次验收版本。交付专用上传不会额外生成一条待处理材料。
- 在隔离环境可运行 `python3 scripts/smoke-local.py`。该命令用新建的测试卷验证实际镜像和容器重建。可加 `--workers` 一并校验六种客户端，验证工作机重建后接单、交付和通知。旧实例仍需抽查一份升级前的真实附件。

若启动失败，先停止新实例，查启动日志和最后一个成功的 `schema_migrations.version`。每个文件的 SQL 和版本记录一起提交，失败后可以修复原因再启动。需要回退时，恢复原二进制、配置和对应挂载。切回 0100 的程序后，旧版不会按提交版本处理验收，也不会显示新增的站内信。涉及数据库恢复时先保留当前状态，在隔离库验证备份，核对升级后新增数据后再决定切换，避免覆盖新写入。

## 模型目录与日志

先用超管打开运营总览，核对当前模型，再到“模型管理”查看列表来源。点击“测试当前模型”会调用已保存的模型并可能产生少量费用。模型未验证、最近成功、最近失败分别展示，重启后需等待新的观察结果。Web 与 Telegram `/model` 使用相同的查询和校验规则，整个查询最多等待 8 秒。

- 自定义 OpenAI 兼容地址先查询网关的 `/ollama/api/ps`。网关声明空列表时保持为空。网关不支持该接口时查询兼容目录，遇到鉴权失败、限流或服务故障则报告失败。使用官方默认端点时直接查询 [OpenAI 模型目录](https://developers.openai.com/api/reference/resources/models/methods/list/)。
- `ai.provider=claude` 直接使用 [Claude 模型目录](https://platform.claude.com/docs/en/api/models/list)，包括自定义端点。列表只说明该模型可见。先用非生产实例验证新模型的流式对话、工具调用、审批恢复和 Worker 兼容性。
- 目录临时不可用时，可单独调整推理展示开关，或显式选择“使用默认模型”。接口字段见 [模型与运行日志](../README.md#模型与运行日志)。展开日志时，旧记录中缺失的调用或压缩次数不会被推算为零。

## 预览与派发

已有项目和里程碑后，给 `preview_milestone` 传入下面的示例参数，将编号替换为实际值。也可以在对话中说“先预览本次发布的开发和复核分工，复核等开发验收通过再开始，先别下发”。

```json
{
  "milestone_id": 7,
  "project_id": 12,
  "tasks": [
    {
      "title": "实现发票导出",
      "description": "导出指定账期的明细和汇总。",
      "kind": "engineering",
      "acceptance": "金额和行数与账单一致。"
    },
    {
      "title": "复核导出结果",
      "description": "用两个结算周期对照账单，并附上差异清单。",
      "kind": "review",
      "depends_on_steps": [1]
    }
  ]
}
```

- 预览返回每项工作的人选、`assignee_id`、`kind` 和依赖。它可能产生模型用量和调用审计，不创建任务、Worker 执行记录或通知。
- 确认后用 `decompose_milestone` 提交相同结构。要固定预览人选，需把预览返回的 `assignee_id` 和 `kind` 填回每一项。省略人选时会按当时的权限、负载和能力重新匹配。
- `depends_on_steps` 从 1 开始，只允许引用前面的步骤。`depends_on` 引用同项目中已存在的任务。每个前置都达到 `accepted` 后，依赖它的 Worker 才能领取执行。
- 普通派单人须同时是目标负责人和项目创建者，对派给他人的每项任务持有 `create_project` 授权。批量任务和初始执行一起提交。通知在事务成功后发出。
- 自动匹配每次最多处理 8 项工作、100 个任务与员工组合，单份 JSON 上限 64 KiB，整批匹配共享 30 秒预算。超过候选上限时保留全部员工，改用历史与负载在本地排序。没有模型响应的步骤也可以派发。

## 验收与复测

在工作中心选中“待我验收”，核对实际交付后通过或填写理由打回。第三方调用者可从 `GET /api/task-board?filter=review` 读取任务的 `revision`，将其作为 `expected_revision` 随 `accept_task` 或 `reject_task` 一起提交。收到 `status=rejected` 后应先读取最新版本。兼容旧调用时可省略该字段，此时无法辨别页面打开后是否已经返工重提。

升级后打回一条任务，追加进度再重新提交。详情里应保留上次正式退回意见和这次更新，验收通过后返工提示消失。`last_rejection` 是可选字段，`latest_progress_id` 可用来避免重复展示同一条进度。新工作机用 `GET /api/worker/next?feedback=separate` 单独获取 `run.review_feedback`，旧工作机仍从 `history` 读取有长度上限的意见。升级前的旧记录可在任务历史中查看。

在独立测试数据库中按 [测试说明](../README.md#测试) 设置环境变量后，可重复测量已有库的迁移检查。

```bash
go test -run '^$' -bench '^BenchmarkMigrateCurrent$' -benchtime=300x -benchmem -count=3 ./store
```

基准排除建连和首次执行迁移的时间。本次在 Apple M3 Ultra、PostgreSQL 18 本地 Unix socket、101 条迁移记录下，三组各 300 次的中位数从 2.45 ms 降到约 58 μs，每次分配从 1235 次降到 131 次。以 105 条迁移记录复测，三组中位数约 57 μs，每次 135 次分配。该结果只衡量已有库的迁移检查，应用完整启动和日常请求需单独测量。

## 项目经验与工作机兼容性

先升级中枢。`0106_worker_practices.sql` 新增经验、版本、任务试用记录及 `ai_usage.worker_attempt_id`。历史验收和用量保留，旧记录不补造试用样本。随后更新工作机。无需新服务、新凭据或训练任务。

- 旧工作机继续领单和提交。新版通过 `GET /api/worker/next?feedback=separate&practice=v1&engine=builtin` 声明支持，`engine` 按实际配置填写。只有下发组和直接匹配的任务收到 `run.practice`，其内容为 `id`、`version`、`text`。未命中或可选查询超时仍可执行任务。
- 交付时可提交布尔字段 `practice_used`。内置执行通过 `task_done` 填写。外部 CLI 在本次带随机标记的经验段开头填写 `practice_used=true` 或 `practice_used=false`。省略表示未知。中枢仅按本任务、当前领取和实际下发情况记录。
- 更新后，已有版本的采纳统计只计成功交付的报告。失败提交中的原始报告保留，未交付和缺少人工验收的任务分开显示。首次人工验收的计算方式不变。
- 发布前可用 **试匹配历史任务** 验证适用范围。`POST /api/admin/practices/{id}/preview` 只需 `revision` 和 `trigger`，合并改版时另传 `base_id` 和 `base_revision`。接口沿用审核权限，仅读取本地数据库，不需要另做迁移。
- 超级管理员在 **学习与评测 → 项目经验** 按[示例](../README.md#从验收中改进项目经验)复测。用测试项目完成一条修正后通过的交付，先选“匹配时下发”验证下一条同类任务能收到步骤。再确认其他项目收不到、旧版统计保留、暂停后不再下发。已领取的任务不会被远程撤回。
- 需要停止试用时可先暂停相应版本。审核请求携带 `revision`，合入还校验目标经验的 `base_id` 与 `base_revision`。遇到 HTTP 409 应重新载入最新版本，避免重放旧决定。

## 主动提醒与调度复测

先在“提醒”里建一条短时单次提醒，随后改期，检查旧时间不再发信。本人已收到的消息可在顶部“通知”查看。再验证工作日提醒在页面上标注的公司时区，以及本人退订可选提醒后其他接收者仍有效。单次日程状态变为 `done` 说明已生成各接收人的投递记录，需另看最近投递结果。

如果 Telegram 明确返回机器人被屏蔽，接收人可以在提醒详情的“最近一次给我的投递”看到原因。该提示仅描述上一次投递。解除屏蔽后不会补发旧消息，下一次投递会更新这里的状态。

继续使用原来的 `daily_summary_hour` 和业务时区。原有发送记录照常生效。日报包含需本人补充信息和受托验收的任务。超过 20 项时先显示需要本人决策和临近截止的工作。阻塞任务的一次性提醒会注明未通过的前置数量，周期性催办等到前置通过且至少 48 小时无动静后再触发。

下列命令在测试库的独立 schema 中模拟 100 名活跃成员，预先写入当天已经处理的日报记录。

```bash
go test -p 1 -run '^$' -bench '^BenchmarkDailySummarySettled$' -benchtime=50x -benchmem -count=3 ./sched
```

同一台 Apple M3 Ultra 和 PostgreSQL 18 上，用相同的依赖、数据和测试代码对照原主线 `30a44b2` 的调度逻辑，三组各 50 次的中位数从 15.64 ms 降至约 78 μs。每次分配从 6749 次降到 15 次。测量范围是当日日报已处理完的单次检查，排除了初始化、内容生成与渠道发送。
