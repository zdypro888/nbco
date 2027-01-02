# nbco — AI 公司运营中枢

nbco 把团队的目标、任务、文件和 AI 员工放进一个工作中心。可以在 Web、Telegram 或 MCP 里让 Agent 预览里程碑分工、派发任务、跟进交付。负责人在看板上处理逾期、阻塞和待验收工作。

中枢是一个 Go 二进制，包含 Telegram、HTTP API、MCP、动态工作台、AI 引擎和调度器。PostgreSQL 保存业务记录与可恢复的会话。文件原件保存在 `file_store_path`，需要单独持久化并备份。Qdrant 只保存可重建的语义索引。

想让 AI 自己写脚本，或者在工作机上接入新的应用，可以从[扩展指南](docs/extensions.md)开始。

已有实例先看 [升级与验证](docs/upgrade.md)，尤其是 Compose 用户的附件迁移。另见 [能力地图](docs/system-map.md) 和 [规划](PLAN.md)。

## 本机快速启动

全新实例只需 Docker Compose、PostgreSQL 和一个支持工具调用的对话模型。Compose 会启动数据库和中枢。Telegram、Qdrant、向量模型和 AI 员工均可后续接入。已有实例请沿用原来的项目名、配置和数据卷，按[升级步骤](docs/upgrade.md)操作。

1. 在项目根目录执行 `cp -n nbco.local.json.example nbco.local.json`，然后打开 `nbco.local.json`。填写 `ai.model`，使用服务商实际提供的模型 ID。OpenAI 兼容服务使用 `ai.provider=openai`，自定义服务还要填写 `ai.base_url`，例如 `https://gateway.example.com/v1`。Claude 接口使用 `ai.provider=claude`。容器内的 `127.0.0.1` 指向容器自己。
2. 将 `ai.api_key` 的引用指向运行账户 `~/.config/credentials` 的已有字段。默认引用为 `credential:/nbco/ai/api_key`，详见[配置](#配置)。只在可信容器中使用以下命令，凭据覆盖文件会把整个统一凭据文件只读挂载给中枢。
3. 在项目根目录启动。第一条命令验证本地配置，成功后再启动完整服务。

```bash
docker compose -f docker-compose.local.yml -f docker-compose.credentials.yml \
  run --build --rm --no-deps nbco -config /etc/nbco/nbco.json -check-config
docker compose -f docker-compose.local.yml -f docker-compose.credentials.yml up -d --wait
curl -fsS http://127.0.0.1:8900/readyz
```

打开 [本机工作中心](http://127.0.0.1:8900/)。首次设置完成前请保持仅部署负责人可访问。本机方案使用独立的 `nbco-local` 项目，数据库和附件分别保存在 `pgdata` 和 `files` 命名卷。停止时使用相同的两个 `-f` 参数，将 `up -d --wait` 换成 `down`。加 `-v` 会删除这些数据。若要接入 Qdrant，请在原项目上规划迁移，直接换用另一个 Compose 项目会看到另一套数据库。

### 第一次交付

1. **创建管理员**。在首页填写姓名，复制并妥善保存个人登录 Token，勾选已保存后创建账号。网页只在当前标签页保持登录。关闭标签页后请使用已保存的 Token。
2. **验证模型**。进入“模型管理”，核对当前模型后点击“测试当前模型”。只发送固定短消息，可能产生少量费用。打开首页不会自动发起这项测试。
3. **邀请成员**。在“团队成员”中选择“邀请成员”。同事可在网页点击“使用邀请码加入”，填写邀请码和姓名，保存自己的 Token。若只想单人体验，可直接把任务派给自己。
4. **派发工作**。在首页或“任务”中点击“创建任务”，选择或新建项目，填写任务、责任人和验收标准。对方从“通知”或“负责或协作”进入任务，点击“开始处理”，记录进度，附交付说明或文件后“提交验收”。
5. **验收**。发起人或受托验收人在“待我验收”里查看说明、进度和附件，选择“验收通过”或填写原因后“打回”。打回意见会保留在任务详情，追加进度不会把它挤掉。重新提交后可在待验收列表对照上次意见复核。无需他人验收的自派任务可直接“完成并归档”。

网页收到新的站内通知时，首页和任务页会自动复查当前看板，保留尚未提交的搜索词。正在填写的任务有了新版本时，请点“查看最新任务”核对后再操作。验收评语和取消原因分开保存，未提交的草稿只留在当前网页，重载页面或退出会丢失。仅使用 Telegram 接收通知时，可主动刷新看板。

### 从一句话到个人页面

1. 在首页选“对话”，输入“帮我按紧急程度整理今天的工作，列出需要我决定的事项”。快捷建议只填入草稿，确认内容再发送。若已有操作等待确认，先核对原操作。
2. 在“任务”里查看详情时，点“问助手”可以带上这条任务的编号。在“费用”里会显示当前月份和范围。点关联标签上的 × 可取消关联。关闭助手后，原来的工作页面仍在。对话记录、清屏和新话题在 AI 助手右上角的“…”菜单里。
3. 反复要看的结果可以在对话里点“生成页面”，也可以从首页直接选“生成页面”。试试“给我一张交付清单，展示任务名、编号、截止时间和更新时间，方便用手机搜索”。发送后，助手会按当前账号的权限检查数据源和已存在的页面。
4. 打开助手提供的页面链接。下次可以从“我的页面”按标题或页面名查找，在“页面助手”里提出修改。手机底栏的“更多”里可以找到文件、费用和其他已授权的功能。

“我的页面”默认跟随工作台外观。让页面助手“把周报改成手机上按人分组，保留字段名和状态色”即可，无需说明颜色或模糊参数。已有页面中常见的白底表格会在显示时适配，保存的源码和修订记录保持不变。

自定义页面优先组合 `ui-page`、`ui-table-wrap` 和 `ui-table`，用 `var(--ui-surface)`、`var(--ui-border)`、`var(--ui-text-muted)` 分别设置卡片、分隔线和辅助文字。吸顶表头可用 `var(--ui-surface-sticky, var(--ui-surface))` 遮挡滚动内容。需要纸张底色时，只给预览区域加 `data-nbco-paper`，例如 `<article data-nbco-paper>…</article>`。

实时清单通过 `ui_publish_page` 的 `views` 声明标题、来源、字段和可选筛选条件。页面只保存配置，打开、搜索或刷新时按当前账号重新取数。展开“数据范围”可以核对来源、固定筛选和已应用的搜索词。读取时间指本地收到结果的时间。列表只显示当前分页，不能当作总量。任务的“待验收”和“已完成”与任务看板一致。有效的任务、提醒、负责人和项目编号可以打开详情或已筛选的任务列表。业务操作仍走原有权限和确认流程。自定义图表或更复杂的交互仍可使用 `items`。一次发布只选择一种方式。

在“提醒”里可以给自己设置一次性或重复提醒。单次时间按本机显示，按天和工作日重复的时间按页面标注的公司时区执行。未绑定 Telegram 的网页用户可从顶部“通知”查看派单和提醒。日程已触发后，还可以在详情里查看最近一次发给本人的投递结果。

如果同类工作会反复交付，超级管理员可在 **学习与评测 → 项目经验** 核对工作机总结和返工意见，发布后让同项目的其他工作机复用。详见[从验收中改进项目经验](#从验收中改进项目经验)。

### 网页助手

展开回答里的“处理过程”，可以看出助手调用了哪些工具。异步工作显示“已接收”后，点“任务进度”就能跟踪后台执行。任务派发人和超级管理员可暂停或恢复尚未领取的任务，也可以让等待重试的任务提前重试。暂停不会打断已领取的工作。点“去验收”打开交付详情，核对后再通过或打回。

可以直接问“把本周我负责的任务按状态分组，列出数量并画条形图”。当助手返回结构化报表时，可在表格和图表间切换、搜索和排序。可用“对话记录”跨话题查看问答。“清屏”只清理当前显示，“新话题”会让后续提问从新的上下文开始。

如果在确认前关闭了页面，重新回到“对话”就能看到原问题和未过期的操作。点“核对并恢复确认”可取回当前账号的待确认卡。核对本身不执行操作，请检查卡片中的目标和影响，再选择确认或拒绝。升级前已经打开的旧卡如果失效，刷新对话重新核对。

## 架构

```
┌─ 入口层（皆可换）────────────────────────────┐
│  gateway/telegram  gateway/httpapi(Web+REST+MCP+ihtml)│
├─ 编排层 ─────────────────────────────────────┤
│  chat（会话落库·系统提示·引擎调度）       │
│  sched（DB 驱动定时·截止提醒·每日汇总/日报）│
├─ AI 引擎（可换）─────────────────────────────┤
│  ai.Engine 接口                               │
│   └─ einoengine：DeepAgent + OneShot·原生 session/skill/tool search│
├─ 领域层 ─────────────────────────────────────┤
│  tools（工具即权限边界·全量审计）         │
│  perm（双维度权限纯逻辑·单测覆盖）        │
├─ 存储层 ─────────────────────────────────────┤
│  store（pgx·内嵌迁移）→ PostgreSQL（事实源）│
│  semantic/vectorstore → Qdrant（可重建语义索引）│
└──────────────────────────────────────────────┘
```

核心设计：

- **自有 Tool 抽象**（`ai.Tool`：名称 + JSON Schema + handler），不绑任何框架。eino、对外 MCP、HTTP API 都是同一套工具的薄适配。
- **中枢使用 Eino 编排**。默认调用模型 API。可为一位登录账号持有人启用[私聊优先使用 Codex](deploy/codex/README.md)，额度耗尽时自动使用原 API。中枢只向隔离线程提供本轮授权工具。工作机任务仍由 `nbco-worker` 驱动，Codex 和 Claude 用交互式 PTY，DSH 用双向 ACP。任务正文不进入命令行。
- **Eino 双执行模式**：主对话和可能产生动作的系统轮次只经过一个 `DeepAgent`，由其原生循环负责规划、工具选择、skill 加载、连续执行与最终回答；`tool_search` 延迟发现权限内业务工具，summarization 管理长上下文，patchtoolcalls 修复中断会话的悬空工具调用。nbco 不在 Agent 前再跑意图分类或工具路由，也不在 Agent 后重写正常答复。Memory Miner、摘要压缩和受控内部分析使用普通 `ChatModelAgent` 的 `OneShot` 模式，严格禁止工具和 skill，只做一次生成。Deep 会话事件和 interrupt/cancel checkpoint 持久化到 PostgreSQL，服务重启后继续使用同一 agent 上下文；OneShot 仅用于独立的结构化分析和终端输出截断修复，不参与业务决策。
- **工具即权限边界**：每个工具 handler 内部做权限校验（超管专属工具只组装给超管），每次调用写审计日志。
- **分渠道排版**：系统提示按会话渠道注入格式指引——Telegram 使用 HTML 子集，发送失败时可降级为纯文本。网页助手使用 Markdown，支持只读的 `ihtml-view` 报表。普通 API 继续用纯文本。
- **[iHTML v0.8.3](https://github.com/zdypro888/ihtml/tree/v0.8.3) 动态工作台**。中枢将同一版本的聊天和编辑器资源嵌入 `/ui/`，打开工作台时才加载编辑器。Item、页面、KV 和修订与 nbco 共用 PostgreSQL，按稳定的内部用户 ID 隔离。通过 `chat.TurnExtension` 将当前用户有权使用的 `ui_*` 工具接入同一个 Orchestrator/Eino DeepAgent，复用模型、会话、权限、知识、技能、审计和上下文压缩。控制中心每次响应签发 CSP nonce，动态脚本无需放开全站 `unsafe-inline`。

## 配置

完整示例 `nbco.json.example` 展示 Telegram、Qdrant 和模型等选项。使用前请填写实际参数并移除未使用的凭据引用。已有实例请保留现有配置，按需调整字段。

示例使用 `credential:/nbco/ai/api_key` 引用运行账户的 `~/.config/credentials`。路径按 JSON Pointer 解析，例如 `/nbco/ai/api_key` 对应嵌套字段 `nbco.ai.api_key`。按现有 JSON 结构调整引用即可，保留其他服务的字段。支持数组下标，键名中的 `/` 和 `~` 分别写成 `~1` 和 `~0`。

- 支持引用的字段包括 `ai.api_key`、`ai.embed_api_key`、`ai.stt_api_key`、`telegram_token`、`qdrant.api_key`、整条 `postgres_dsn` 和 `mcp_servers[].headers` 的值。MCP 请求头也可以使用 `Bearer credential:/nbco/docs/token`。
- 进程加载配置时读取一次凭据。引用必须指向有效的单行非空字符串。旧配置仍可读取，更新统一凭据后需重启服务。
- 本机体验可以只配 PostgreSQL 和主模型，把 `telegram_token`、`public_base_url`、`qdrant.url`、`qdrant.api_key`、`ai.embed_model`、`ai.embed_api_key` 留空，并将 `superadmins` 改为空数组。按实际供应商填写可用的模型名和端点，删除未启用的凭据引用。


| 字段 | 说明 |
|------|------|
| `brand_name` | 当前实例面向用户的显示名称，默认 `nbco`；Web、Telegram 和 Agent 身份会使用它，内部协议标识保持不变 |
| `telegram_token` | Bot token；可留空，留空则不启动 Telegram 网关，HTTP/API/MCP/worker 仍可用 |
| `telegram_api_url` | 可选的自建 `telegram-bot-api` 基地址；为空使用 Telegram 云端。云端只能下载不超过 20MB 的文件，本机服务可接收更大的 Telegram 文件 |
| `telegram_update_mode` | `auto`（默认）在配置 HTTPS `public_base_url` 时启用持久化 webhook，否则使用长轮询；也可显式设为 `webhook` 或 `polling` |
| `telegram_webhook_url` | 可选的完整 HTTPS webhook 地址；通常留空，由 `public_base_url` 自动生成 `/api/telegram/webhook` |
| `superadmins` | 启用 Telegram 且填写正整数用户 ID 后，首次设置仅由指定账号私聊机器人发送 `/start` 完成。名单为空时，首次 Web 创建或私聊 `/superadmin` 可开通首位管理员 |
| `postgres_dsn` | PostgreSQL 连接串（首次启动自动建表） |
| `qdrant.url` | Qdrant gRPC 地址，例如 `https://127.0.0.1:6334`；空值禁用并回退 PostgreSQL 旧向量/词法路径 |
| `qdrant.api_key` | 自托管 Qdrant API Key；仅回环网络可留空 |
| `qdrant.tls_ca_file` | 可选的 PEM 信任文件，仅用于 Qdrant HTTPS。留空使用系统信任库。[本机 systemd 配置与换证](deploy/qdrant/README.md) |
| `qdrant.collection_prefix` | collection 前缀，默认 `nbco_semantic`；模型、维度与实际输出指纹的哈希自动追加 |
| `qdrant.sync_interval_seconds` | 项目、任务、文件元数据、画像等结构化数据与 Qdrant 增量同步间隔，默认 120 秒；完整删除对账每 6 小时执行 |
| `qdrant.sync_timeout_seconds` | 单轮完整对账最长时间，默认 3600 秒；慢速本地 embedding 或大数据集可调高 |
| `ai.embed_revision` | 可选的 embedding 运行策略版本；上下文长度、池化方式等改变但模型名不变时更新它，强制使用新 collection |
| `listen` | HTTP 监听地址，默认 `127.0.0.1:8900` |
| `log_level` | `debug` / `info` / `warn` / `error`，默认 `info`（debug 只记录消息长度与短哈希，不记录对话/工具明文） |
| `file_store_path` | 文件存储目录，默认 `files`；相对路径按进程工作目录解释。上传后始终异步提取正文并保存 PostgreSQL 分块；启用 Qdrant 后再异步建立向量索引 |
| `worker_download_path` | `nbco-worker` 多平台发行物目录，默认 `downloads`；服务端通过 `/downloads/worker/...` 提供下载 |
| `public_base_url` | 外部可访问的 HTTPS 基地址；Telegram Mini App 文件中心等入口需要配置 |
| `timezone` | IANA 时区，默认 `Asia/Shanghai` |
| `daily_summary_hour` | 每日待办推送小时（0-23），-1 关闭 |
| `sched_ai_concurrency` | 调度器同时进行的 AI 轮次上限（催办/周报/定时 AI 推送），默认 4；防「全员问候」几百轮齐发打爆后端 |
| `maintenance.enabled` | 统一数据生命周期维护，默认开启；关闭后只停止自动维护，不改变业务数据 |
| `maintenance.*_retention_days` | 终态投递、Telegram 传输、Eino 运行载荷、自动化快照和维护运行记录的保留期；默认分别为 90/30/30/365/365 天 |
| `maintenance.file_blob_grace_hours` | 孤儿 Blob 和中断上传的回收宽限，默认 24 小时；权威 `files.storage_path` 引用永不按文件名猜测删除 |
| `mcp_servers` | 外接 MCP 服务。默认仅超管可用。建议通过 [`tools` 白名单](docs/extensions.md)选定允许的操作和影响范围 |
| `ai.engine` | 仅支持 `eino`，默认走 API |
| `ai.codex_first` | 可选。`user_id` 绑定本机登录持有人的 NBCO 身份，`binary` 指向绝对路径。仅本人网页助手和 Telegram 私聊优先用 Codex。详见[额度切换与部署](deploy/codex/README.md) |
| `ai.provider` | eino 引擎：`claude` 或 `openai`（兼容网关） |
| `ai.api_key` / `ai.model` | eino 引擎必填 |
| `ai.timeout_ms` | 单次模型 API 请求超时，默认 `300000`（5 分钟）；长上下文/慢模型可调大 |
| `ai.turn_timeout_ms` | 一整轮对话总时限（含排队、路由、工具与重试），默认 `600000`（10 分钟），最大 30 分钟 |
| `ai.max_turns` | Eino DeepAgent 单轮模型生成生命周期上限，默认 `64`；不是工具调用次数限制，同一工具可按任务需要重复或并行调用 |
| `ai.summarize_after_tokens` / `ai.summarize_after_messages` | Eino 原生上下文摘要触发阈值，任一达到即压缩 agent 上下文；默认 `24000` tokens / `80` messages，不删除产品聊天或审计记录 |
| `ai.stream_reasoning` | 是否在流式回复阶段展示模型推理内容，默认 `false`；超管可通过对话修改，运行时设置优先于配置文件默认值 |
| `ai.embed_model` | 语义检索的 embedding 模型（可选）；空=知识检索走词法。指向 OpenAI 兼容 embeddings 端点 |
| `ai.embed_base_url` / `ai.embed_api_key` | embedding 端点地址/密钥；仅 `ai.provider=openai` 时空值才回退 `ai.base_url` / `ai.api_key`，Claude/Anthropic 兼容主模型必须显式配置 |
| `ai.stt_model` | 语音转写模型（可选，如本地 whisper）；空=TG 语音提示改用文字。指向 OpenAI 兼容 /audio/transcriptions 端点 |
| `ai.stt_base_url` / `ai.stt_api_key` | 转写端点地址/密钥；仅 `ai.provider=openai` 时空值才回退 `ai.base_url` / `ai.api_key`，Claude/Anthropic 兼容主模型必须显式配置 |

## 构建与运行

直接运行二进制时，使用 Go 1.27.5 或兼容的更新工具链。先准备好 PostgreSQL 数据库。在本机可将 `nbco.local.json.example` 复制为 `nbco.json`，按[快速启动](#本机快速启动)填写模型和凭据引用。将 `listen` 改为 `127.0.0.1:8900`，`postgres_dsn` 改为实际连接串，`file_store_path` 改为进程可写的持久目录（例如 `files`）。

`-check-config` 在本地校验配置、凭据引用、连接串格式和时区。它不会连接数据库或模型服务。若校验通过后仍启动失败，请检查数据库是否已创建、服务账户能否连接、监听端口是否已占用。

```bash
go build -o nbco ./cmd/nbco
./nbco -config nbco.json -check-config
./nbco -config nbco.json
```

### 使用 Docker Compose

以下命令面向启用语义索引的新实例。已有实例请按[升级步骤](docs/upgrade.md)保留原项目名、数据卷和凭据。只需要数据库和中枢时使用[本机快速启动](#本机快速启动)。

从 `nbco.json.example` 准备 `nbco.json`。将 `postgres_dsn` 的主机改为 `postgres`，将 `listen` 改为 `0.0.0.0:8900`。服务仅发布宿主机回环端口。`file_store_path` 使用 `files` 或 `/files`，对应命名卷。填写实际模型和嵌入服务，配置 `qdrant.url` 为 `https://qdrant:6334`、`qdrant.tls_ca_file` 为 `/etc/nbco/qdrant.pem`。

首次部署用 OpenSSL 1.1.1 或以上版本生成仅匹配 Compose 服务名 `qdrant` 的证书。目录已存在时请复用或按[换证步骤](deploy/qdrant/README.md)更新。中枢只挂载公开证书，私钥留在索引服务。

```bash
mkdir -p "$HOME/.config/nbco"
deploy/qdrant/loopback-cert.sh "$HOME/.config/nbco/qdrant-tls" --compose
```

`docker-compose.credentials.yml` 会将**整个统一凭据文件**只读挂载到中枢容器，仅在信任该容器时启用。Qdrant 使用同一来源的单个字段。示例命令需要 `jq`，如已有字段路径不同，请同时调整选择器与配置引用。避免将解析后的 Compose 配置输出到日志。

```bash
(
  set -e
  QDRANT_API_KEY="$(jq -er '.nbco.qdrant.api_key | strings | select(test("\\S"))' "$HOME/.config/credentials")"
  export QDRANT_API_KEY
  export NBCO_QDRANT_TLS_DIR="$HOME/.config/nbco/qdrant-tls"
  docker compose -f docker-compose.yml -f docker-compose.qdrant-tls.yml \
    -f docker-compose.credentials.yml up --build --wait -d
)
curl -fsS http://127.0.0.1:8900/readyz
```

AI 员工使用单独安装的 `nbco-worker`。升级已有容器前，请先按 [旧实例迁移步骤](docs/upgrade.md) 备份数据库和原始附件。

## 生产反向代理与 TLS

生产环境建议只让反向代理监听公网 `80/443`，nbco 监听回环地址上的纯 HTTP。以 Caddy 为例：

```caddyfile
nbco.example.com {
    encode zstd gzip
    reverse_proxy 127.0.0.1:8900
}
```

对应的 nbco 配置应满足：

- `listen` 使用 `127.0.0.1:<内部端口>`，不要直接暴露到公网。
- `public_base_url` 使用外部完整地址，例如 `https://nbco.example.com`。
- `tls_cert_file` / `tls_key_file` 留空，由 Caddy 终止 TLS、自动申请和续期证书。
- 自建 `telegram-bot-api` 必须使用另一个回环端口，并让 `telegram_api_url` 指向它；不能与 nbco 的 `listen` 重合。
- Caddy 的 `reverse_proxy` 原生支持 Worker WebSocket 和流式 HTTP，不需要单独配置升级头。

DNS 必须先指向服务器，并确保公网 `80/443` 可达，Caddy 才能完成 ACME 验证和自动续期。后端端口只绑定回环地址，因此不需要单独配置证书或开放防火墙。

## Web 入口与 HTTP API

浏览器访问 `http://<listen>/`，使用个人 Access Token 登录。Telegram Mini App 使用 Telegram 签名，普通 API 请求使用 `Authorization: Bearer <token>`。不要在 URL 中放凭据。Web 对话、REST `/api/chat` 和 Telegram 各有独立会话，共享同一编排器。

- `GET /api/bootstrap` 返回 `required`。若为 `true`，可在网页创建首位管理员。若返回 `via_telegram: true`，由指定 Telegram 账号私聊机器人发送 `/start`，再用 `/token new` 和 `/token confirm` 取得网页登录凭据。
- `POST /api/bootstrap` 要求 `name`、`access_token`。`POST /api/join` 还要传真人员工邀请码 `code`。API 客户端先用安全随机源生成 24 字节，转为 48 位十六进制字符串作为个人 Token。每次注册使用独立的 `Idempotency-Key`，网络中断时保留原 key、Token 和请求体重试。重新生成的 Token 不会被旧注册请求覆盖。
- `GET /api/assistant/history?before=…` 按用户分页读取已完成的 Web 对话，每页至多 16 轮。首页可额外返回 `pending` 只读预览，省略执行授权与工具原始参数。“清屏”只清理当前显示。“新话题”会带上 `session_id` 和 `through` 调用 `POST /api/assistant/new-topic`，保留旧对话记录。正在执行或等待审批时需先处理当前操作。
- `GET /api/inbox` 查询本人站内信，`before` 翻页。`GET /api/inbox?count=1` 立即读取未读数。加 `known=<当前未读数>` 后，相同计数可等待最多 25 秒。`POST /api/inbox/read` 只标记 `{"ids":[1,2]}` 指定的本人通知。显式发送给本人的附件通过 `GET /api/inbox/{通知编号}/file` 下载。
- `GET /api/schedules` 可按 `status=active|done|cancelled|all`、`q`、`limit` 和 `offset` 查询。编辑和取消时将 `occurrence_generation` 作为 `expected_generation` 提交。退订只影响本人的可选提醒。

### 任务看板

`GET /api/task-board` 一次返回 `tasks`、`counts`、`as_of`、`limit` 和 `offset`。首页的任务概览展示前六项，“任务”页支持搜索、翻页和验收。原有任务接口仍可使用。

`GET /api/task-board?view=jobs&limit=10&offset=0` 返回当前用户可见的任务进度。下一页将 `cursor` 作为 `offset`。只展示服务端提供的 `actions`，选择后调用 `POST /api/tasks/{id}/dispatch`，请求体包含 `action`（`pause`、`resume` 或 `retry`）和列表返回的 `version`。版本过期返回 409。遇到冲突或网络中断，请重新读取任务并核对，避免自动重发。`open=review` 仅用于导航，验收仍按交付版本独立确认。

| 参数 | 含义 |
| --- | --- |
| `filter` | `all` 全部在办（含待验收）、`overdue` 逾期、`soon` 24 小时内到期、`input` 等待补充、`blocked` 前置未完成、`review` 待我验收、`submitted` 已提交待他人验收、`history` 历史 |
| `role` | `all` 默认可见范围、`mine` 本人负责或协作的任务、`assigned` 本人派给他人的任务、`watching` 关注或参与验收 |
| `project_id` / `assignee_id` | 按项目或责任人编号收窄可见范围 |
| `q` | 搜索标题、责任人、分配人或编号，最长 120 字。`#42` 精确定位，URL 中写成 `q=%2342` |
| `limit` / `offset` | 每页 1–100 条，默认 20 条，从 0 开始偏移 |

计数基于当前权限、责任范围和搜索词，先计数再分页。逾期任务也可能同时受前置阻塞，各项计数不能相加。只有超管的默认范围能看全局。普通成员的默认范围包括本人负责或协作的任务、派给他人的任务和待本人验收的任务。执行人提交后仍能在“已提交”里找到工作。仅关注某项任务的成员可从“关注或验收”或该任务的精确链接打开。看板按服务端时间计算到期状态，只显示未满足前置的数量。

`GET /api/task-options` 返回派发可选项。`GET /api/tasks/{id}/activity` 查看进度及交付文件，使用 `before` 和 `file_before` 分别翻页。修改、交付或验收时使用页面读到的 `revision` 作为 `expected_revision`，遇到版本冲突先刷新并核对内容。分享 `/?view=tasks&task=42` 可定位具体任务，仍按访问者权限显示。

### 今日待办和团队等待

首页「今日待办」、Telegram 私聊 `/today` 和助手工具 `my_day` 从原单读取任务、验收、待处理材料、群聊跟进和跨月待核对费用。已转任务的跟进只列一次。未经确认的旧风险单列为[群聊线索](docs/telegram-followups.md)，不占待办名额。日报里的待验收任务显示提交日期和等候时长，同一版本不再重复列入“需要推进的等待”。点开一项就能回到原任务或原费用。已读通知不会办结事项。「稍后」只推迟本人对这一版本的提醒，截止时间不变。内容更新后重新显示，原单办完后移出。

「今日待办」只列当前账号需要处理的事项。文件中心按组显示待处理材料，同一批上传可以有多个文件。普通成员只看到自己的材料，超级管理员默认查看全公司，可以切到「只看我的」。首页与文件中心使用同一份清单。排队中、处理中也算未结材料，只有等待本人处理且尚未派发的材料才会进入个人提醒。文件已存好或已建索引，仍可能需要业务处理。

首页「新建」可以记录私人待办，也可以让助手代记。按来源筛选、更新内容、标为完成，或指定未来 31 天内的提醒时间。标题和来源会出现在自己的清单与日报中。备注与外部编号仅在本人查看详情时返回。已有脚本或外部服务可使用[自建待办接口](docs/extensions.md#接入个人待办)按来源同步。

超级管理员在首页「团队等待」或私聊用 `task_waits` 查看谁可以补充、解除前置或验收，哪些交付直接受影响。退回再提交分段统计，同一任务多个前置重叠的时间只计一次。统计只覆盖选定时段，有缺失的历史会标出，不能用来推算个人工时。

### 费用和发票

在工作台打开「费用」（`/?view=expenses`），或在网页助手、Telegram 私聊里说「帮我记账，今天开会买了两箱饮用水，实付人民币 40 元」。每次登记一笔支出，最多 24 项明细。可以附一张小票或发票，也可以选本人已上传的文件。仅上传文件不会记账。

- **自动整理**。AI 提取日期、商家、分类、品名、规格、数量、币种、金额和票号。付款明确、金额有数字依据且未发现疑点的文字记录可直接入账。广告、报价、假设和计划不入账。信息不足时先补充，也能在费用页手填。
- **核对**。从原件识别的记录先待核对。扫描件中英文混排时，如本地已装中英文识别包，短票据可用中文再读一次。两次数字不一致会要求核实，第二份读数不会交给 AI。点开记录可对照原件，填写说明后确认实付、更正或作废。更正待核对记录后仍需确认。系统保留历次修改和说明，同一份有效凭据或同一发票标识不能重复登记。
- **补票和退款**。已有 40 元记录时，打开它点「补充凭据」，每笔最多 8 份。如果小票已单独进入待核对，核实后选「补到已有费用」，原金额保持 40 元。两次真实消费请明确确认是另一笔。退款实际到账后从原单登记，支持部分退款，在到账月冲减实付。
- 首次购买时 AI 可以根据规格、用途和场景追问。有可比历史时，逐笔核对只看本人已入账、品名、规格、单位和币种一致的明细。单价与本月及回看期的合并加权均价比较，累计购买量与回看期的最高月购买量比较。缺月不比较数量。月报按整月加权均价对比之前的月份。提醒不能据此认定违规，也无法推断实际消耗。
- 打开待核对的单据点「AI 拟一条追问」。模型只接收这一版的品项、用途、数量、金额、日期、分类及核对依据，不读取附件、商家、发票号或历史说明。生成的问题供本人参考，不自动发送或写入核对记录。
- 确认时会按最新已入账记录和生效制度重算，有新增疑点会停下来问。更正单品时可明确选择今后沿用品名，仅对本人同规格、同单位、同币种的记录生效，可撤销。一次会议备货的解释不会变成长期豁免。
- **核对流水**。按月导入 UTF-8 的 CSV 或制表符文本，最多 1 MB、2,000 条。表头可用 `日期,金额,币种,商家,方向`。例如 `2026-12-26,5.00,CNY,便利店,退款`。金额用正数，方向默认支出，商家可省略。只预览双向唯一匹配、待核对和缺失项，不改账。
- **导出月报**。切换月份后点「导出 Excel」，或让助手把月报保存到本人文件库。月报按币种分别统计，只计已入账金额。待核对单列，作废不计。导出包含整月汇总、费用流水和品项明细，不受页面搜索条件影响。

成员默认只看本人。超级管理员可向指定人员授予 `review_expenses`（目标 `_all`）。这项权限覆盖**全公司**的费用、凭据、历史、汇总和导出。复核人可退回补充，经办人提交说明后由复核人确认。只有本人能更正明细。公司汇总会提示多人合计的异常，个人页不会泄露同事账目。制度草案由复核人或超级管理员提出，须经超级管理员在网页审核发布。

在「全公司 → 费用制度 → 调整核对策略」可以按月试算，也可按需点「AI 建议并试算」。默认单价和购买量涨幅均为 50%，回看前 2 个完整自然月，补票前后 7 天，允许跨月。两项涨幅各可设 1% 到 1000%，回看 1 到 12 个月，补票 0 到 90 天，0 表示同日。指定分类后独立比较，通用策略只覆盖其余分类。必须逐笔说明的制度仍然生效。

试算分经办人按消费日期重放，显示新增和减少的提醒、可比笔数与可找到候选原单的凭据数。当前保存的状态可能与当时不同。AI 只根据汇总计数、涨幅分布和重复说明次数建议，不把说明当豁免。试算和模型建议都不改账。超级管理员审核时会看到将替换的同范围策略，停用后回落到通用策略或系统默认值。已有账目和历史核对记录保留。

群聊和工作机没有费用工具。此功能用于内部费用登记，不提供发票真伪查验、税务申报、转账或报销付款。

PDF 优先读取文字层，图片和扫描件使用本机 OCR。Docker 中枢镜像已包含 Poppler 和 Tesseract，直接部署时请安装 `pdftotext`、`pdftoppm`、`tesseract` 和 `chi_sim`、`eng` 语言包。单张凭据提取文本上限 12,000 字符，扫描 PDF 最多 4 页。识别会把提取文本交给配置的 AI 模型。费用页专用上传和助手生成的月报不进入材料待办或正文索引，普通文件库和 Telegram 上传沿用原文件处理流程。

### 用合成案例复测助手

超级管理员在「学习与评测」可审核、复制或手工编写案例。内置的费用补票、群聊约定两个多轮示例默认停用。先审核示例和每轮预期，再启用并运行。点「对照」可试用另一个模型或一段经验，检查最终金额、凭据归属、导出和派单次数等结果，同时对比含追问的轮次、耗时和用量。候选结果单列。模拟工具不改业务数据、不向真人派单。运行会调用所选模型并保存评测记录，输入只使用合成内容。

个人脚本的送审、试跑、指定成员发布与停用，以及外部账号确认和断开，见[扩展指南](docs/extensions.md)。

### 模型与运行日志

超管可在 Web 的“模型管理”里搜索和切换模型，也可以在 Telegram 使用 `/model` 查看候选，发送 `/model 模型名` 切换，发送 `/model reset` 恢复配置默认值。新设置对后续轮次生效，保留已开始的工作。供应商目录可能包含向量、音频等专用模型，切换前请确认对话和工具调用能力。

- 模型管理分开显示私聊策略和最近一次调用。`private_chat_policy` 的 `codex_first` 表示已绑定的成员私聊优先用 Codex，`api_model_override` 表示当前模型与绑定的默认模型不同，`api` 表示使用 API。策略不会显示绑定人的编号。
- `model_observation` 只反映当前模型最近一次有记录的调用或连接测试，切换模型后没有对应记录时显示“AI 未验证”。对话的 `route`、`reason` 和 `repair_route` 分别说明主通道、回退原因和答复整理通道。正常结束的短答会保留，明确截断或缺失正文时才考虑无工具整理。
- `POST /api/admin/ai-settings/test` 传入 `{"model":"当前已保存的模型 ID"}`。点击测试会向 API 发送一条短消息，可能产生费用。测试不携带业务对话和工具，也不检查 Codex 登录、剩余额度或工具执行。
- 超管可通过 `ai_usage_stats` 查看按通道、用途和原因汇总的调用记录。今天从业务时区的零点起算，近 7 天和 30 天从当地同一时刻往前推。历史记录保留原合计，未报告 token 的调用单独标明。费用请以服务商账单为准。
- 运营总览从 `GET /api/admin/ops` 读取当前模型 `current_model`，无需访问模型服务。展开“运行日志”后才请求动作记录，展示已记录的模型调用次数、迭代次数和上下文压缩次数。
- `GET /api/admin/ai-settings` 返回 `provider`、`available_models` 和 `model_list_source`。`runtime` 表示网关已加载，`catalog` 表示供应商目录。旧字段 `loaded_models` 只包含已加载模型。目录读取失败时查看 `loaded_models_error`，已选模型仍保留。
- `POST /api/admin/ai-settings` 只更新传入字段。`{"model":"模型名"}` 会重新校验可选列表，`{"model":""}` 恢复默认模型，`{"stream_reasoning":false}` 单独关闭推理内容展示。选择新模型失败时，本次同时提交的开关也保持原值。

## 凭证区别

| 凭证 | 给谁用 | 怎么生成 | 生命周期 | 用途 |
| --- | --- | --- | --- | --- |
| 真人员工一次性邀请 | 真人员工 | `invite_employee` | 默认 24 小时有效，只能用一次 | 员工首次在网页输入邀请码或在 Telegram 使用邀请链接、邀请码 |
| 用户 Access Token | 真人员工或超管 | Web 首次创建或加入、Telegram 私聊 `/token new` → `/token confirm`，或 AI 工具 `generate_api_token` | 常驻，重新生成会替换旧 token | HTTP API / Web / MCP / 控制中心认证 |
| Worker 绑定码（`wbc_` 前缀） | `nbco-worker` 客户端 | `create_worker` / `issue_worker_bind_code` | 24 小时有效，只能用一次 | 工作机 `bind/bootstrap` 时兑换 Worker Access Token |
| Worker Access Token | `nbco-worker` 客户端 | 客户端在兑换绑定码前生成并落盘，服务端只保存哈希 | 常驻，新绑定码被兑换或吊销 worker 时失效 | worker 轮询任务、回传进度、上传产物 |

这几种不要混用：邀请和绑定码是一次性的进门票，Access Token 是持续认证凭证。Worker Access Token 只在工作机兑换绑定码那一刻出现，不进入对话与会话历史。多个 worker 必须各自 `create_worker`；同一个 worker 的凭据放到多台机器上，服务端仍把它们视为同一个 AI worker（且后兑换的绑定码会替换旧 token）。

邀请可以带姓名和角色，例如“生成一个给 CEO 的邀请链接”会生成一次性 Telegram deep link，并在对方绑定后把 `role=CEO` 写入用户信息。

### 常用接口

- `POST /api/chat` `{"message":"..."}` → `{"reply":"..."}` — 与 TG 同一编排器，独立会话；必须携带 `Idempotency-Key`
- `GET /api/me` — 当前用户
- `GET /api/search?q=...` — 按当前用户的数据权限搜索任务、文件、项目和成员
- `GET /api/me/tasks` / `GET /api/me/review` / `GET /api/me/assigned` — 待办 / 待我验收 / 我分配的
- `GET /api/overview` — 全局统计+项目+过期任务（超管）
- `GET /api/admin/workers` / `/api/admin/learning` / `/api/admin/decisions` / `/api/admin/ops` / `/api/admin/capabilities` — 运营控制中心数据源
- `GET /api/today` 获取个人待办，`GET /api/admin/task-waits?days=7` 查看团队等待（超级管理员，1 至 90 天）
- `GET /api/admin/evals` / `POST /api/admin/evals/{id}/review` / `POST /api/admin/evals/run` 查看、审核、运行或对照评测（超级管理员）
- `POST /api/tools/{name}` / `POST /api/admin/workflows/start` — 调用当前用户有权使用的工具或工作流
- `GET /api/expenses?scope=mine&month=2026-12` 获取费用月报。`scope=team` 仅限超级管理员或有公司复核权的成员，`format=xlsx` 下载整月表格。登记和核对经 `/api/tools/record_expense`、`/api/tools/review_expense` 写入，网络重试复用 `Idempotency-Key`
- `POST /api/tools/preview_expense_policy` 供财务复核人按 `month`、`category` 试算。`settings` 为四项完整整数参数 `price_rise_pct`、`quantity_rise_pct`、`history_months` 和 `match_days`。也可以省略 `settings` 并发送 `suggest=true` 获取 AI 建议。`propose_expense_policy` 只提交草稿。`suggest_expense_question` 按 `id`、`revision` 和 `scope` 生成一条可选追问。
- `POST /api/expenses/reconcile` 预览当月对账，`GET /api/expenses/{id}/history` 查看核对记录，`GET /api/expenses/{id}/proofs/{file}` 下载该记录的指定凭据
- `POST /api/files`（multipart `file`，最大 200MB）/ `GET /api/files/{id}` 上传或下载有权访问的文件。普通上传进入待处理材料，`purpose=task_delivery` 的交付文件和 `purpose=receipt` 的凭据不额外排队
- `GET /api/files?scope=library` 查询本人上传的文件，包含较早的文件，可按文件名或 `#编号` 搜索，使用 `before` 翻页
- `POST /api/tasks/{id}/attachments` `{"file_id":123,"caption":"..."}` — 把文件挂到任务
- `GET /version` — 当前服务版本与 Go 版本（部署脚本会把 git SHA 写进版本号）
- `/mcp` — 对外 MCP 端点（Streamable HTTP），暴露该用户权限内的全部工具；写入/执行调用可携带 `Idempotency-Key`，网络重试复用原值
- `GET /healthz` — 进程与数据库存活检查
- `GET /readyz` — 数据库及已配置外部网关就绪检查（部署切流应使用此接口）

`POST /api/bootstrap`、`POST /api/join`、`POST /api/assistant/new-topic`、`POST /api/admin/ai-settings/test`、`POST /api/chat`、`POST /api/tools/{name}`、`POST /api/admin/workflows/start`、`POST /api/admin/evals/run` 和 `POST /api/files` 必须携带每次用户动作唯一的 `Idempotency-Key`；网络重试复用原值。对外 MCP 的写入/执行工具也会透传同名 HTTP header。重试时保持用户、接口、key 和请求体一致。业务工具还需检查响应中的 `status` 及 `error_type`，HTTP 成功只表示已收到响应。

## 任务流转（验收状态机）

```
pending → in_progress → done（提交待验收）→ accepted（验收通过，终态）
                          ↑        │
                          └────────┘ reject_task 打回（理由入进度记录）
```

- 每个任务持久化 `completion_policy`：普通任务默认 `self_accept_on_success`；确定性执行可声明 `auto_accept_on_success`；必须验收的任务可声明 `review_required`
- 显式 `reviewer` 始终优先于完成策略；失败结果始终进入 `done` 等待处理，不会自动标成成功
- 拆分的任务：子任务**全部验收通过**时，父任务按自己的 `completion_policy` 转入待验收或直接归档，并逐级向上
- 分配者、明确指定的验收人和超管可使用 `accept_task` / `reject_task`。Web 自动提交所见版本。调用 API 时把 `revision` 作为 `expected_revision` 传回，遇到版本变化要重新读取交付内容。打回必须填写理由，返工后重新提交会重新进入决策队列。
- **依赖编排（流水线）**：`assign_task` 可带 `depends_on`（只能指向已存在任务，天然无环）；前置全部 `accepted` 之前 worker 领不到该任务，验收通过时自动唤醒就绪的下游 worker 并发事件给派活人的 AI——「开发→测试→审查」接力不再人肉盯
- **一个交付物一个任务 ID**：`assignee_id` 是唯一责任人；同一产出涉及多人时用 `collaborator_ids`（可执行/提交）、`reviewer_ids`（可验收/打回）、`watcher_ids`（只读/接收通知）。等价未终态任务在事务内自动合并，只有确实需要彼此独立产出时才用 `allow_parallel=true`
- **合并保留审计**：重复任务用 `cancel_assigned_task` 指向保留任务，不物理抹除；旧责任人、参与者、附件和下游依赖原子迁移，旧任务进入历史并记录取消原因与替代任务
- **智能派工**综合员工声明的能力、同类验收记录、在线情况、当前在办量和本批已排任务。模型仅估算匹配程度及任务类型，最终选择由系统完成。模型超时或不可用时仍能按历史与负载分配。
- **批量预览**用 `preview_milestone` 核对分工，再用 `decompose_milestone` 整批派发。`depends_on_steps` 可直接引用本批前序步骤，无需先创建任务再手工查询编号。见 [完整示例](docs/upgrade.md#预览与派发)。
- **操作确认**。网页上停用成员、删除项目等操作会先暂停，等待你核对确认卡。确认后从该轮继续，拒绝后跳过对应操作。使用两段式确认的对话入口会先登记操作，后续轮次收到明确同意、参数仍一致且在 10 分钟内，才可执行。

## AI 员工 / Worker

`nbco-worker` 装在工作机上，把一台机器变成可派活的 AI 员工。worker 本质是一个特殊用户，复用任务、进度、验收、催办、画像与审计机制。
worker 是独立工作代理，不依赖 Telegram；Telegram、Web、HTTP API、MCP 都只是给中枢创建任务和查看结果的入口。文件与产物闭环规划见 [docs/worker-roadmap.md](docs/worker-roadmap.md)。
每个 worker 必须各自 `create_worker` 拿一次性绑定码（`wbc_` 前缀），工作机 `bind/bootstrap` 时用它兑换自己的 Worker Access Token；服务端用 access token 反查 worker 用户 ID 来区分身份。不要把同一个 worker 的凭据复制给多台机器，那会被视为同一个 AI worker，多进程只是在抢同一身份的任务。绑定码过期或换机重绑用 `issue_worker_bind_code` 补发。

使用 Docker 可以直接[启动一台独立的工作机](deploy/worker-sandbox/README.md)。默认从当前源码构建，使用内置智能体，经中枢调用模型。无需安装 CLI 或启用客户端下载。

### 分发和绑定客户端

标准镜像只运行中枢。如果希望从网页分发 Worker，可在原有 Compose 参数后加 `-f docker-compose.workers.yml`，重新构建中枢。以下示例沿用本机快速启动配置。现有部署请保留自己的 Compose 项目名、配置和卷。

```bash
docker compose -f docker-compose.local.yml -f docker-compose.credentials.yml \
  -f docker-compose.workers.yml up -d --build --wait
```

该镜像将客户端和校验文件放入 `/downloads/worker`，适用于默认 `worker_download_path`。本机直接运行 Go 服务时，在仓库根目录执行 `WORKER_RELEASE_DIR="$PWD/downloads/worker" ./scripts/build-worker-releases.sh`，或把客户端和 `.sha256` 一起部署到自定义发行目录的 `worker/` 子目录。发行文件通过已有公开下载地址提供，目录里只放可公开的发行物。

1. 打开「AI 员工 → 下载客户端和绑定工作机」。支持 macOS、Linux 和 Windows 的 x64 和 ARM64。选择工作机的平台，下载程序和校验文件。页面只列出成对部署的文件，老版本中枢上已有的直接下载路径仍可用。
2. 在工作机的隔离环境中核对下载来源和文件。以 Apple 芯片的 macOS 为例，在下载目录执行以下命令。Linux 可用 `sha256sum -c`，Windows 可用 `Get-FileHash` 对照校验文件，再把可执行文件改名为 `nbco-worker.exe`。
3. 在对话中申请创建 AI 员工，核对名称后确认。回到「AI 员工」，点开对应员工，选择「查看绑定码」。只有发起人本人且仍有管理权限时可以查看。将示例地址改为工作机能访问的中枢地址。本机 Compose 默认只监听回环地址，远程工作机应使用已对其开放的 HTTPS 地址。

```bash
shasum -a 256 -c nbco-worker-darwin-arm64.sha256
mv nbco-worker-darwin-arm64 nbco-worker
chmod +x nbco-worker
./nbco-worker bootstrap -install-service=false https://nbco.example.com -
```

网页签发的码只在领取弹窗里显示，24 小时内可重复查看，只能兑换一次。弹窗 60 秒后自动关闭。兑换、补发、停用或过期都会使旧码失效。请勿把绑定码发回对话。

最后的 `-` 表示从标准输入读取。按提示单独输入绑定码，终端会隐藏输入内容。旧脚本仍可使用原来的位置参数。绑定成功后运行 `./nbco-worker doctor`，按[引擎配置](#选择工作机引擎)核对结果，再运行 `./nbco-worker run`。确认试用成功后，停止前台进程，用 `./nbco-worker install-service` 安装服务。

如果省略 `-install-service=false`，`bootstrap` 会完成 `bind`、写配置、安装并启动系统服务。可选的系统服务如下。

- macOS：LaunchAgent
- Linux 普通账户使用 `systemd --user`，root 使用系统级服务。建议在独立的低权限账户下运行。
- Windows：任务计划（登录时启动）

服务管理：

```bash
./nbco-worker service-status
./nbco-worker status
./nbco-worker doctor
./nbco-worker workspace
./nbco-worker once
./nbco-worker logs
./nbco-worker install-service [-engine claude|codex|dsh|builtin] [-bin /path/to/cli]
./nbco-worker uninstall-service
```

用安装服务时的账户运行 `service-status`。使用自定义配置或服务名时带上原来的 `-config` 或 `-name`。Linux 上 `service-status` 和 `logs` 保留 systemd 的状态码，`3` 表示服务未在运行，`4` 表示未找到服务。前台运行时请查看进程和中枢心跳。`once` 会尝试领取真实任务，诊断时请用 `doctor`。

手动模式仍可用：

```bash
./nbco-worker bind https://nbco.example.com -
./nbco-worker run [-engine claude|codex|dsh|builtin] [-bin /path/to/cli]
```

`bind/bootstrap` 用绑定码兑换 Worker Access Token（也兼容直接传已有 token），校验其必须属于 worker，并把换来的 token 与 worker ID/名字写入 `~/.nbco-worker.json`；`run` 启动时也会打印当前上线身份。
有管理权限的人可在「AI 员工」页面或对话中查询接入状态。绑定通知只确认绑定成功。`doctor` 会检查身份和模型配置，既不更新心跳，也不领取任务。

| 状态 | 如何处理 |
| --- | --- |
| 待绑定 | 中枢没有收到首次心跳，也没有有效绑定。请在指定工作机上完成绑定。签发人可查看仍有效的网页绑定码，过期后再申请补发。 |
| 待连接 | 已有绑定，尚未收到首次心跳。检查客户端进程、服务和网络。 |
| 离线 | 过去联系过，当前没有实时连接，最近 90 秒也没有心跳。已有绑定时先检查原工作机。补发新码后，原绑定会一直保留到新码兑换或原绑定撤销。 |
| 已停用 | 账号已停用。重启原客户端无法恢复其接单权限。 |

工作机上报实际引擎、系统、处理器架构、客户端版本和能在 `PATH` 中找到的常用工具。可通过原配置的 `"report_tools": ["ffmpeg", "pandoc"]` 补充最多 32 个命令名，以字母或数字开头，其余字符可以是字母、数字、点、下划线或加减号。重启后生效。客户端在任务之间每分钟检查一次程序变化，有变化时重新上报。探测只查找程序，不运行额外工具。

自动派单会结合任务目标、说明、验收标准和工作机能力，优先选择能接单的员工，再参考同类验收结果和负载。资料分析与普通技能只在发起人名下选择。多名候选需要比较时，匹配模型可以看到任务要求和已授权附件的媒体类型，不接收附件正文、文件名或工作目录。明确指定人选时跳过匹配。

私聊中的 Agent 可用 `list_worker_candidates` 查看授权范围内的工作机和同类验收结果。实时连接或过去 90 秒内有心跳的工作机优先。离线时可以排队。

工作机还支持 [`skill_paths` 本地技能目录](docs/extensions.md)。安装时逐个指定可信目录，重启工作机后用 `doctor` 核对 `skill:<名称>`。可先试用 [CSV 比对示例](examples/skills/compare-csv/SKILL.md)。

### 选择工作机引擎

用服务账号运行 `./nbco-worker engines`，无需绑定即可查找 PATH、用户安装目录和受支持的 macOS 应用包。它列出按默认名称找到的程序。服务指定了 `bin` 时，用相同参数运行 `./nbco-worker doctor`，以输出中的 `bin` 核对实际路径。中枢分别显示已检测的程序和当前执行引擎。安装新程序不会切换正在使用的引擎或模型来源。

选择标准引擎时，在原配置中设置 `engine`，或给 `run`、`doctor`、`install-service` 传入 `-engine`。用命令行切换引擎会清除上一种引擎的可执行路径、参数与忙碌提示匹配规则。自定义路径请同时传 `-bin`。

| 实际引擎 | 使用的模型 | 开始前的检查 |
| --- | --- | --- |
| `builtin` | 始终通过中枢 | OpenAI 兼容服务须支持工具调用。设置 `ai.openai_api` 为 `responses` 时使用原生 Responses。默认使用 Chat Completions，已知必须使用 Responses 的型号自动切换协议。Claude 服务使用 Messages |
| 标准 `codex` | 默认 `model_source=central` | 上游需支持 Responses。每次领取执行时读取中枢当前模型，模型切换后自动更换不兼容的原生会话 |
| `claude`、自定义 CLI 参数或 `codex` 设置 `"model_source":"local"` | 工作机自己的 CLI 配置 | 用服务账号完成本地初始化与登录 |
| `dsh` | DeepSeek Harness 的本机 ACP 配置 | 确认 `dsh acp` 可用，`model_source` 留空或填 `local`，不设置自定义 `args` |

**使用 DSH**。先运行 `./nbco-worker doctor -engine dsh` 验证握手，确认后用 `./nbco-worker run -engine dsh` 接单。Worker 通过标准输入输出与本机进程双向通信，无需 Web 端口。DSH 的 `acp` 和 `web` 配置各自独立，详见[提供商设置](https://deepseek-harness.github.io/deepseek-harness/en/guide/providers)。默认沿用 ACP 当前模型，也可在工作机配置中指定 `"dsh_model":"提供商ID/模型ID"`。每次新建或恢复会话时，Worker 都会核对 DSH 返回的模型选项。找不到指定项或选择未获确认时，不发送任务。额外权限请求会被取消，并将任务暂停至分配者补充信息。

**所有智能任务都需要中枢模型做独立验收**，包括使用本地 CLI 执行的任务。请显式设置 `ai.base_url` 并重启中枢。留空时主对话可以使用服务商默认地址，工作机模型通道保持关闭。上游 API Key 留在中枢。普通命令不依赖模型。

用运行服务的账号执行 `./nbco-worker --version` 和 `./nbco-worker doctor`，使用自定义配置时给 `doctor` 传入与 `run` 相同的 `-config`、`-engine` 和 `-bin` 参数。检查会核对绑定身份、实际引擎、执行及验收通道，不领取任务、不调用上游，也不验证本地 CLI 登录。建议试交一份无敏感内容的文件。

管理员在「AI 员工」可以查看版本、连接、待处理执行和当前模型。上次中枢调用取自近 30 天的工作机用量，可能来自独立验收，不包含本地 CLI 调用。页面可见时每 30 秒刷新，切回页面立即刷新。出现「需更新客户端」时按[工作机升级步骤](docs/upgrade.md)更新原工作机，不必重新绑定。

### 沙箱化部署（推荐）

工作机可执行 shell。请为每个 AI 员工使用独立的低权限账号、工作目录和身份，避免挂载宿主机的私钥及凭据。见[工作机容器](deploy/worker-sandbox/README.md)。请同时备份 [PostgreSQL 数据](deploy/backup/README.md) 和 `file_store_path` 的文件原件。

### 内置智能体（没有 claude/codex 也能干活）

标准 Claude/Codex 按默认命令名启动且没有固定程序路径、自定义参数或显式本地模型时，程序缺失可回退到内置智能体。DSH 和显式本地配置会直接报告错误。也可用 `-engine builtin` 主动选择内置智能体。它通过中枢调用模型，在主题工作目录用 `run_command` 执行工作，用 `task_done` 提交结果。Responses 使用 `/api/worker/llm/responses`，Chat 兼容通道使用 `/api/worker/llm`。两者都支持进度回传、产物上传和独立验收。

普通技能按需查阅。领单时，中枢按标题、目标、验收条件和说明检索，筛除高风险、管理员专用、停用和范围不符的技能。新版工作机收到本次任务的完整参考快照。模型起初只看名称、适用条件和摘要，可跳过全部技能。内置智能体用 `load_skill` 查看选中方法，交互式引擎可读取 `.nbco-task/current/references/` 下的临时文件。查阅技能不算执行、采纳或验收证据。公司规则、明确指定执行的技能与已审核的项目经验保留各自的约束。

同一台机器跑多个 worker 时，每个 worker 用独立配置文件：

```bash
./nbco-worker bootstrap -config ~/.config/nbco/workers/frontend.json -engine claude -install-service=false https://nbco.example.com -
./nbco-worker bootstrap -config ~/.config/nbco/workers/reviewer.json -engine codex -install-service=false https://nbco.example.com -

./nbco-worker run -config ~/.config/nbco/workers/frontend.json -engine claude
./nbco-worker run -config ~/.config/nbco/workers/reviewer.json -engine codex
```

也可以用环境变量 `NBCO_WORKER_CONFIG` 指向配置文件。macOS 新安装的服务使用 `app.nbco.worker.` 前缀。安装、查询和卸载都兼容同名旧服务。若检测到两份启动配置，请先核对正在使用的服务和对应配置文件。

> **隔离建议**。标准 Claude 和 Codex 以无需逐次批准的方式运行，本机模型工具可以访问服务账号可读的文件。请为每个工作机配置独立容器或低权限账号，隔离私钥及其他员工凭据。产物上传检查拒绝软链接、硬链接和非常规文件。

需要观察结果并连续判断的工作用 `delegate_worker_agent` 派发目标和范围。一次性命令用 `run_worker_command`，默认通过管道读取输出，依赖终端时才设置 `pty=true`。以下是 Codex 和 Claude 的交互方式，参考了 [aibridge](https://github.com/zdypro888/aibridge)。

- [CVT](https://github.com/charmbracelet/cvt) 还原终端屏幕和中文宽字符，响应终端设备查询。进度取自渲染后的可见屏幕。
- 多行任务用 bracketed paste 粘贴，稍后单独发送回车。
- 标准 Codex 和 Claude 优先从本机原生会话事件判断本轮是否结束。工作机核对会话、目录和本次输入，只在本机读取事件，不把原始会话文件上传到中枢。未识别到本轮事件时，沿用终端忙碌提示和屏幕变化判断。
- 已跟踪的轮次中断、记录被替换或截断、进程退出或任务取消时，工作机停止本轮执行。原生事件只说明执行状态，交付仍要通过格式检查和独立验收。
- 标准引擎仅在启动期识别已知的工作目录和运行模式确认。未完成的初始化或登录需要在工作机处理。
- 每次交付使用随机标记，跳过提示回显，返工换新标记。独立模型依据验收要求和实际证据决定是否通过。
- 工作尚未完成时，Agent 可在任务时限内持续推进，无固定交互轮数。连续无进展会触发停滞处理。
- DSH 通过 ACP 事件汇总工具调用次数，只解析本次会话的助手文本。思考内容和工具原始参数不会进入进度或评审。

自定义交互程序可以在工作机配置中指定 `bin`、`args` 和 `busy_pattern`。自定义程序使用 PTY，自行完成启动设置，仍走统一的任务和验收流程。

⚠️ **`busy_pattern` 最好只匹配「工作中才出现、空闲即消失」的瞬态状态行**（内置 `esc to interrupt` 就是这种），用来在屏幕短暂静止时不误判完成。完成检测已对常驻误配做了兜底：`BusyStable`（默认 2min）在**去噪后**（滴答计时/心跳/token 计数/spinner 归一）屏幕连续无实质变化时判完成，所以即便 `busy_pattern` 误命中常驻横幅、屏上有动画元素，也不会卡到 taskTimeout。例：`{"engine":"ruflo","bin":"ruflo","args":["chat"],"busy_pattern":"(?i)esc to interrupt|thinking…"}`（按目标 harness 真正的忙碌行填）。

### 实时通道（WebSocket）

**数据库是唯一任务队列**：派活=建任务、领活=原子认领（`FOR UPDATE SKIP LOCKED`），worker 离线不丢活、进程重启无状态可恢复。`GET /api/worker/ws`（Bearer 认证）之上只跑三类消息，是纯增强件：

- **唤醒 `wake`**：派活/委派审核/打回返工时推给在线 worker，秒级领活（离线则轮询兜底，10 秒）
- **取消 `cancel`**：分配者删除任务时，正在执行的 worker 立即终止 CLI 会话
- **心跳 `ping/pong`**：30 秒一跳；`list_workers` 显示「🔗 在线（实时连接）」为真实时状态

**打回即返工**：验收打回 worker 的任务会自动回到待领取并推唤醒，worker 重新领到时任务自带过程记录（含打回理由），按理由整改后重新提交——审核-返工闭环全自动。

### 文件与产物

worker 领取任务时，服务端会把任务附件下载到主题 workspace 下的 `.nbco-task/current/attachments/`；返工历史产物进入 `.nbco-task/current/previous_artifacts/`。prompt 会明确告诉 CLI 每个文件的相对路径。worker 若需要交付文件，把文件放进 `.nbco-task/current/artifacts/`，提交前会自动上传为任务产物，验收人可在任务详情里看到文件 ID 与名称。

返工时会保持工作连续性：上一轮已经上传的产物会作为只读输入重新下发到 `.nbco-task/current/previous_artifacts/`，同时最近过程记录会包含验收打回理由。worker 需要对照打回理由和上一轮产物继续修改，而不是从零重做。

每次领取任务会启动独立的交互进程。中枢按 `worker + engine + scope` 复用工作目录和主题摘要。项目可以使用 `project:<id>` 等稳定范围。用 `session_workspaces` 将指定范围固定到真实目录，例如下面的配置。

```json
{
  "session_workspaces": {
    "repo:nbco": "/root/src/nbco"
  }
}
```

只有引擎、工作目录和运行环境指纹一致时，Worker 才会恢复原生会话。Claude 新会话分配独立 UUID。Codex 需要在同目录的用户输入记录里找到本次任务的唯一随机标记，多个会话匹配时放弃恢复。DSH 使用 ACP 返回的会话 ID，只有协议支持恢复且 ID 符合要求时才跨进程续接。

指纹包含 CLI 版本、参数、模型运行时、相关环境变量与配置。界面计数变化不会影响恢复。若外部程序还依赖其他配置，用 `session_runtime_files` 和 `session_runtime_env` 指定文件及环境变量名。中枢仅收到 SHA-256 摘要。目录或运行环境改变后保留主题摘要和中枢历史，旧原生会话引用失效。

中枢领单时提供适用规则、画像、主题摘要和相关知识。普通技能按需查阅，常驻规则优先。审核通过的项目经验单独下发，每个任务最多一条。

生产升级应在同一次受控执行中完成更新、测试、部署、健康检查和回滚判断。可使用单条命令运行完整升级入口。需要 Agent 参与时，保持在同一任务和同一交互会话内。

### 分层铁律：中枢调度，worker 深干

中枢通过 Eino 调度、跟进和汇总。AI 员工在选定的工作机执行代码、评审或调研任务，回传结果和产物。

**审核委派**：任务提交待验收后，分配者让中枢调 `delegate_review`——服务端把任务要素、执行过程、完成汇报打包成审核简报，作为高优先级任务派给审核角色（推荐 AI 员工，实地读代码、跑测试、逐条对照验收标准），结论（「建议通过」/「建议打回：理由」）随完成汇报回流，分配者只做最终拍板。

## 群聊（Telegram）

机器人可以加入 Telegram 群。私聊和群聊各有自己的命令菜单。

- **默认只应答点名**：@bot 或回复 bot 的消息才触发 AI，以**发言人的权限**跑**群共享会话**（历史带【发言人】署名），未绑定成员会被引导私聊绑定——群里绝不做绑定流程
- **/listen 群监听**（需群管理权限）　开启后 bot 旁听群讨论记入群会话上下文（不插话），再被 @ 时能接住前文；再次 /listen 关闭。旁听普通消息需在 @BotFather `/setprivacy` 选 Disable
- **群消息事实查询**：`list_telegram_group_messages` 按公司时区读取系统真实保存的群消息，跨 `/new` 会话重置并支持稳定游标分页；回答“今天群里说了什么”时不再拿群配置代替消息内容
- **事件监控**：`set_telegram_group_monitor` 只分析开启后的新消息。消息按时间窗口批处理，由 AI 判断是否值得提醒；分析批次有持久租约、失败退避和重启恢复，不依赖关键词表
- **[群聊跟进](docs/telegram-followups.md)**　事件监控发起人可在私聊发送 `/followups`，或打开“任务 → 群聊跟进”，核对约定和风险。可以按需找出相似进展，核对后批量忽略、记为已跟进或关联同一任务。需要正式分工时逐条确认派发。无需为群预先绑定项目。
- **每日摘要**：`set_telegram_group_digest` 是独立的持久自动化，必须明确发送时刻；到点读取当天群消息再生成摘要。它与 `/listen`、事件监控互不修改开关，也不冒充业务任务
- **/new**（超管）：重置本群会话
- 系统提示注入群纪律：回复全员可见，涉及隐私（画像/Token/私人任务）引导私聊，不主动插话

## 会话与上下文压缩

`chat_messages` 是唯一的跨轮对话原文；`action_turns` 是与回复同事务提交的执行证据；`work_evidence` 是可检索的运营事实投影。每条私聊和群消息都先投影为 communication，用户明确陈述的进展、决策、风险或产物可由 `record_fact` 或 Memory Miner 幂等升级成结构化事实，即使暂时没有任务/项目关联也不会丢失。每个交互轮次先在 `conversation_turns` 原子登记用户输入，再创建独立的 Eino managed session：Eino 原生 DeepAgent 在该轮内部持久记录模型消息、工具调用、结果和 checkpoint，完成后一次性提交助手消息、动作证据、用量和 Memory Miner 队列。下一轮从滚动摘要、近期聊天和限量执行事实重新建立 Eino session，不依赖上一轮可能回滚或缺失的引擎事件。

`conversation_turns` 同时记录 Agent 执行状态与渠道交付状态。Telegram 消息 ID 和 HTTP `Idempotency-Key` 经过用户与操作域隔离后只保存哈希，用于抑制重放；结果提交与外部发送分开确认，因此“Agent 已完成但 Telegram 发送失败”可被准确审计。进程启动会关闭超过轮次截止时间的失联 claim，但不会自动重放可能已经产生外部副作用的操作。私聊、群聊和 ihtml 共用这套生命周期；群 `/listen` 的旁听消息仍直接进入共享聊天事实，随后由同一产品层摘要和历史重放处理。

## 主动运营（AI 主动，人被动）

调度器每 30 秒检查到期工作。本进程新建或改期时还会查询最近的触发时间，必要时提前唤醒日程处理。日程触发、逐人投递和用户已读分别记录。重复提醒按公司时区计算下一次触发时间。

启用 Telegram 且有对应身份的用户优先走 Telegram，其他有网页登录凭据的活跃真人用户走站内通知。外部发送失败时不会自动换渠道再发一次。可见网页等待本人未读数变化，重新显示或连接恢复后再检查。已读通知默认保留 90 天，未读通知保留。

**资源模型**：每次 tick 只做几条**命中部分索引**的原子认领查询（`WHERE fire_at <= now()` / `deadline` / kv 日期），成本随「到期数」而非「任务总数」增长——库里堆多少未来任务都不扫。重活（AI 轮次、逐人推送）**在认领后派发到限并发协程池异步执行**，既不阻塞 30 秒节拍（截止提醒照常及时），又用 `sched_ai_concurrency`（默认 4）护住模型网关：全员 AI 问候不会几百轮齐发，而是限并发滚动完成。模板推送另走 16 并发池。

- **定时提醒**：用户让 AI 设置的单次/循环提醒（`schedule_once` / `schedule_repeating`）
- **动态运营推送（`schedule_once_push` / `schedule_recurring_push`）**：单次日期与明确周期使用不同工具，避免把“周一做一次”误建成“每周一”。规则由目标（某人/全体）× 时间 × 模式组成；`ai` 在每次触发时结合实时数据生成内容，`message` 原文投递。业务政策仍完全存于数据，不硬编码作息；给他人/全体设置需要 `send_msg` 权限
- **临近截止与过期通知** 在截止前 24 小时提醒真人执行人，过期时通知真人执行人和分配者。遇到前置阻塞时只提示尚未通过的数量，建议协调前置交付或调整期限。改截止时间后开始新一轮提醒。
- **AI 催办** 仅针对已过期且可以继续处理的真人任务。仍有前置未通过时暂停催办。前置通过、进度更新、过期通知或上次催办后，至少等待 48 小时再核实进度。
- **催办升级**：同一任务累计催办 2 次仍无进度，通知分配者介入（调整/改期/改派）
- **每日待办** 按 `daily_summary_hour` 汇总本人负责、协作、需补充和待验收的任务。优先展示需本人补充、待本人验收和可执行的逾期工作。最多列出 20 条，保留全部计数，前置阻塞和逾期可能重叠。手动关闭的验收决策在同一提交版本内不再列入个人提醒。
- **老板日报**：同一时刻给超管推全局概览（进行中/过期/待验收/近24小时验收 + 过期任务点名）。原始沟通只进入可检索证据，不会单独触发日报或作为明细主动外发；日报只展开已提炼的摘要、进展、风险、决策和交付物
- **AI 周报**：每周一同一时刻，AI 复用 `company_overview` 的封闭事实给每位超管写叙事周报；封闭自动化不做额外语义检索，但会加载有界的当前用户持久规则
- **权限感知通用读取**：`search_context` 是当前会话的统一召回入口，私聊/API 跨业务主数据、工作事实和本人历史，群聊严格限定当前群；`query_data` 提供可发现、可过滤的完整只读数据面。两者的语义命中都只返回稳定 ID，再由 PostgreSQL 按调用者复核行级/字段级权限；超管另有只读 SQL 兜底
- **核对清单和总量**可以用 `query_data`，指定单一数据源和精确筛选条件，省略 `search`。比如 `{"source":"material_cases","filters":{"active":true}}` 返回可见范围内的未结材料组数 `total`、其中本人名下组数 `mine_total` 和关联文件数 `file_links`。同一内容重复上传会计入多个文件记录。`count` 只表示本页显示的行数。查看下一页用返回的 `next_offset`，直到 `has_more=false` 或提示缩小筛选范围。带搜索词的召回结果只用来找候选。
- **月度人员盘点** 每月 1 日按管理员分别筛选工作指标有变化的成员。首次有履历、负载变化、跨过截止时间、提交或验收等都可能触发核对。只要工作指标与上次核实的一致，就跳过 AI 评估。画像本身的改写不触发下一轮。
- **月度知识治理** 每月 2 日按公司冻结待审的长期知识、规则和技能候选。只有本批候选可以被审核。更换管理员不会重开当月审核。
- **盘点通知** 当期名单首次运行时确定，新增对象等下期。内部批次不发消息。所有批次结束后，每个范围最多收到一条汇总，列出实际变化或需要核对的编号。没有新增变化或异常时静默结束。

### 系统事件总线（事件 → AI 决策）

领域事件不硬编码「通知谁、说什么」：员工通过邀请加入、AI 员工完成绑定、worker 提交任务待验收等事件统一进 `events` 总线，以事件相关人（邀请人 / 监护人 / 派活人）的身份跑一轮 AI——AI 结合该用户的会话上下文、行为规则与工具，自行决定通知措辞、要不要顺手行动（建任务/设提醒/记档案），不值得打扰就按约定词静默跳过。通知落在用户自己的会话里，接着对话就能直接处理（如「验收通过」）。AI 轮次失败时降级为事件原文推送；事件持久化并有限重试，最终失败保留在运行账本中。新事件源只需一行 `bus.Emit(类型, 相关人, 详情)`。

## 角色 / Skill

内置十一个开箱即用的工作模式（迁移种子，可改可删）：**CEO参谋、产品经理、开发工程师、测试工程师、前端工程师、运营经理、市场营销、销售顾问、财务顾问、HR招聘、UI设计师**。
角色定义遵循"身份 + 工作流程 SOP + 交付标准 + 质量红线"的结构（借鉴 Agency-Agents 方法论），并绑定系统工具（验收、负载查询、知识沉淀、提醒）——角色即工作流，不是人设扮演。
系统提示注入角色清单，AI 匹配场景时主动建议切换；`activate_role` 切换、`list_roles` 查看；超管可 `create_role` 增补。

## 知识与画像（越用越值钱）

本人编辑、管理员编辑、批量更新和资料收集共用字段名解析，优先匹配已有字段。动态字段清空需要显式传 JSON `null` 或 `""`。例如 `{"fields":{"地区代码":"NA","备用电话":null}}` 会保存地区代码并清除备用电话。`"null"`、`"无"`、`"-"` 等字符串保留为字段内容。多个别名给同一字段赋不同值时，该成员的整次更新会被拒绝。批量操作逐人提交。

- **知识库**：`save_knowledge` / `search_knowledge` 等工具全员可用；系统提示要求 AI 主动沉淀有复用价值的结论、回答公司事实前先检索
- **行为规则（Policy Memory）**：超管对 AI 提出持久要求时，Memory Miner 先抽取，再把相关正式记忆和候选交给独立治理模型判断发布、待审、重复或冲突；数据库只做精确幂等，不再靠“不要/必须”等词表猜语义。少数 `pinned` 底线规则每轮常驻，其余规则按当前输入语义召回并校验作用域。知识、规则和 Skill 都支持 `set_knowledge_active` 可逆归档；归档后立即退出提示注入、搜索和 Qdrant 对账，原文、版本与审计仍保留。
- **情景记忆（Episodic Memory）**：每条有效非空聊天消息都建立 embedding，`search_history` 作为常驻只读能力交给 DeepAgent，是否检索、检索什么由 Agent 根据当前目标决定。授权聊天原文、单轮 Eino 执行日志和 Worker 主题会话在 PostgreSQL 中保持原值，保证 Agent/PTY 恢复时不丢参数和凭据；embedding、Memory Miner、学习候选和审计摘要使用独立的脱敏投影。旧 AI 答复不会被自动当成当前事实回灌；短确认仍会索引并携带相邻上下文供显式检索；历史控制文案或截断碎片只标记为不可回放，原始行仍保留审计。
- **知识代谢**：每月 2 号 AI 对当期冻结的学习候选快照做一次治理——合并重复、归档过期、点名冲突条目待裁决（冲突不擅自定夺）。批次可跨 tick 重试，但快照成员和最终汇报在本期保持稳定；月中新候选进入下期
- **成本计量**：每轮对话、压缩轮、worker 内置智能体的 token 用量全部落 `ai_usage` 表；超管用 `ai_usage_stats` 看今日/7天/30天总量与按人排行——每个 AI 员工花多少钱，账算得清
- **统一语义检索**（可选）：同时配置 `ai.embed_model` 与 `qdrant.url` 后，生效知识/规则/Skill、会话中可用于上下文的全部非空聊天、用户画像、项目、任务、文件元数据与正文分块、日程、决策和资料实体统一进入 Qdrant。`query_data(source="*")` 在这些来源间做语义与词法混合召回。Qdrant 只存向量、内容哈希、类型和稳定实体 ID，不复制正文；命中后必须回 PostgreSQL 按当前身份复核行与字段权限。所有 embedding 输入与路由 payload 都在统一边界脱敏。启动和周期对账按内容哈希只补缺失/变更记录，并清理已删除或归档实体；模型名、维度或固定探针的实际输出指纹变化时自动使用新的物理 collection，避免供应方同名换模后混用不兼容向量
- **文件正文索引**：上传请求只负责可靠落盘，后台持久队列再提取文本并按重叠窗口分块；PostgreSQL 正文提取与 Qdrant 向量写入分别记录状态和重试。TXT/CSV/JSON/源码和 DOCX/XLSX/PPTX/ODF 使用确定性提取；PDF 优先读取文本层，无文本层时受控 OCR，图片使用 `tesseract`（命令不可用时文件名和元数据仍可搜索，安装新提取器后会自动重试）。该流程限制 Office 解压规模与 OCR 页数，只建立搜索索引，不执行文件内容，也不会自动发布成知识、规则或 Skill
- **数据生命周期维护**：过期凭证、终态传输账本、旧 Eino 私有运行载荷、孤儿 Blob 和 Qdrant 孤儿点由统一 Runner 自动处理。任务使用 PostgreSQL 跨进程租约并持久化每次检查/执行结果；控制中心支持 dry-run 和手动执行。自动任务只允许注册为 `ephemeral` 或 `derived`，业务事实 `authoritative` 与审计事实 `audit` 在框架层禁止自动删除；所有对账都基于稳定 ID、状态和配置保留期，不按名称或聊天关键词判断“垃圾”。
- **履历统计**：`get_user_stats` 输出某人的当前负载、验收通过数、按时率——派任务前的参考，也是画像的数据原料

## 联网、编程与可复用工具

可以直接说“查两份公开资料，核对差异并附上原文”或“把我上传的表格按部门汇总，核对总额，生成 Excel”。模型根据本轮权限和可用环境选择步骤。`list_capabilities` 可按关键词、领域、效果分页查询，`tool_search` 加载需要的工具定义。持久项目、专用软件或长时间构建可交给有权限的工作机。

- `search_web` 可按需查 Mwmbl、必应、Google 新闻、维基百科或 Crossref。每次只向所选来源发送公开关键词。重要结论用 `fetch_url` 或 `browse_web` 核对原文，说明来源、时间和无法验证的部分。注意公开索引可能限流、收录旧版本或缺少结果。
- 配好[隔离环境](deploy/toolbox/README.md)后，`browse_web` 可读取动态网页和表单控件。`browser_action` 可填写公开表单、点击、截图和下载。提交须核对目标和准确正文。两者均使用新会话，无登录态。
- `run_code` 在一次性断网容器运行 Python 3、JavaScript 或 Shell，按需安装镜像内的 Python 包。可处理已授权的文件并将结果保存到调用者文件库。临时运行代码需要 `use_toolbox` 或原有的 `manage_worker`。网页操作仍需 `manage_worker` 和跨轮确认。群聊不提供这两类操作。
- 内置 Worker 执行智能任务时可按领取凭证使用中枢提供的只读检索和网页工具。任务结束、释放或转交后，旧凭证不能再发起查询。Codex、Claude 和 DSH 沿用工作机自身的环境和权限。

### 把验证过的程序保留下来

有 `use_toolbox` 的员工可以在私聊中保存个人脚本。指定 `scope=personal`，默认用 Python，启用后仅本人可用。团队脚本由超级管理员管理，兼容原有创建入口默认的 `scope=team`。作用范围不能在原脚本上更换。

共享方法先去除个案数据与凭据，用 `propose_learning_candidate` 提交 `script` 候选。只有全局、长期、待审核的脚本候选可关联草稿。超级管理员也可直接在私聊中创建工具。

1. 用 `get_script_tool` 核对候选或现有定义。`create_script_tool` 创建停用草稿，`update_script_tool` 通过 ID 和当前版本修改，修改会停用旧版并清除测试结果。
2. 用 `test_script_tool` 指定样例参数，可附 `expected_output`。测试文件不入库。Starlark 的嵌套工具和 AI 调用只做模拟校验。隔离脚本实际执行，测试结果绑定镜像 ID。
3. 在私聊中核对权限、结果、脚本编号及测试返回的版本，确认 `enable_script_tool` 后下轮生效。关联候选同步标记为已发布。变更定义或切换隔离镜像后需重新测试并确认。

## 查看交付与返工

在 **成员** 页切换近 7、30 或 90 天，展开成员行查看首次验收、按时提交和当前负载。点 **负责任务** 直接核对有权查看的任务。员工可在私聊问“最近两周我交付了什么，还有哪些要补充信息”，超级管理员可查看团队。统计口径见[扩展指南](docs/extensions.md#工作成果)。

## 从验收中改进项目经验

例如，工作机提交的月报把跨月退款算错了。验收人打回，要求按到账月份统计。工作机修正，验收通过。超级管理员可以把这次修正变成下个月也能用的方法。

1. 在 **学习与评测 → 项目经验 → 待审核** 打开草稿，核对来源任务、工作机、验收人和此前退回原因。普通项目 Agent 任务有新方法或正式退回意见，且最终交付通过人工验收，才会生成草稿。普通进度、自动完成、命令执行和资料导入不会进入这条流程。
2. 将触发短语改成“渠道月报、退款核对”，把步骤写成“按订单号核对交易和退款，单列原订单与到账日期，按到账月份汇总后核对总账”。去掉具体客户、凭据、金额和一次性要求。常见凭据会被遮盖，含 `[redacted]` 的内容需改写。
3. 可选用 **让 AI 整理步骤**。点击后，当前配置的模型会收到表单里的摘要、触发短语、操作步骤和使用限制。若旧步骤或退回意见已写进表单，也会一并发送。先检查四项内容，再决定是否调用。预览、填入、撤销都不会发布。整理用量单独记在 `practice_suggestion`。
4. 点击 **试匹配历史任务**，展开命中和未命中列表。比如“月报”也命中了人事月报，就换成“渠道月报”，再看是否漏掉退款核对。改版时还能看到与现行短语相比，哪些任务新增命中或不再命中。
5. 选择匹配方式，再选 **匹配时下发** 或 **随机对照**，核对后发布。两种匹配方式都要求项目、任务种类、工作主题一致。每条可写 1 至 8 个参考短语，每个至少含两个文字或数字。
   - **短语匹配** 是默认方式。标题、目标、说明或验收标准中出现任一短语即可入选，直接在本地匹配。
   - **AI 语义匹配** 由管理员按版本启用。没有短语版命中时，当前模型可以根据含义、用途和限制选一条或放弃。例如“找出银行流水和总账的差额”也可能适用“月末对账”，“只调整对账单字体”可以跳过。任务更换说法无需另写代码。
   - 语义匹配只发送经常见凭据过滤和限长处理的本次任务标题、目标、说明、验收要求，以及最多 12 条已发布候选的摘要、短语和限制。优先考虑短语相关性、采纳后的首审表现和更新时间。匹配阶段不发送操作步骤、附件、历史交付或审核意见。模型繁忙、超时或没有合适候选时继续正常领单，匹配用量单列为 `practice_match`。
6. 在 **查看与调整** 查看近期验收和历史版本。可以暂停下发，也可以把旧版内容恢复成新版本。首次交付自报采纳后被退回、同主题返工通过时，可在新草稿中选择 **基于当前版本改进**。合入前核对新旧步骤。另一位管理员已修改版本时，请重新打开后再决定。

试匹配取同范围内最近创建的最多 20 项已有执行结果的任务，每项只查首次完成执行时的输入。原始经验、已合入草稿及本次合入草稿的来源任务均排除。它只检查触发短语，不调用模型、不执行任务、不增加验收样本，不能预测语义匹配的决策。恢复旧版时会恢复当时的匹配方式。是否减少返工要看发布后的实际交付和人工验收。

### 如何看效果

| 指标 | 计算方式 |
| --- | --- |
| 交付 | 成功交付数除以匹配任务数。每项任务看最后一次匹配的领取记录。执行失败、等待重试、等待处理、领取中、释放、过期和取消分别列出。重新领取是其中的子集，不另加样本。 |
| 首次通过率 | 首次人工验收通过数除以首次通过数与退回数之和。一次任务只占一个样本，返工成功保留原先的退回。 |
| 自报采纳 | 成功交付中，明确采用数除以报告了采用或未采用的交付数。未报告的记录保持未知。执行失败时附带的报告保留在原始记录中，统计时排除。 |
| 采纳后首次通过 | 只看自报采纳且已正式验收的记录。短语长度相同时，用该版本的 `(通过数 + 1) / (验收数 + 2)` 排序，减少少量样本的影响。更长的匹配短语优先。 |
| 平均用量 | 汇总有中枢记录的内置工作机执行和评估输入、输出 token，按已验收的有效样本数取平均。外部 CLI 可能只留下评估调用，排除在此均值之外。 |

例如，8 项匹配任务有 6 项成功交付，其中 4 项有人工验收记录，2 项首次通过。此时交付为 6/8，首次通过率为 2/4。另 2 项交付可能尚未验收或已自动完成，不能据此判为退回。

随机对照把后续匹配任务随机分为下发组和未下发组，概率各半。不会为了对照而重复执行任务，重试保持分组。比较时先看两组交付和人工验收覆盖情况，再看首审结果。未下发组仍能使用公司规则、一般技能和已有会话上下文。样本少、任务难度差异大或工作机曾见过相同方法时，请结合具体交付判断。

这套实现借鉴 [AgentPilot OpenSpace](https://github.com/HKUDS/AgentPilot/blob/main/openspace/README.md) 的真实任务证据与版本管理、[RSI Arena](https://github.com/HKUDS/AgentPilot/blob/main/arena/README.md) 的对照评估思路。经验保存在本项目的 PostgreSQL 中，无需部署外部训练服务。更新的是可审核的操作步骤，模型权重保持原样。

## 自主学习候选（Learning Pipeline）

nbco 不把每次模型归纳都直接混进不可见的系统提示，而是把可长期复用的结论沉淀成可治理资产：

- **学习候选**：`learning_candidates` 记录自动归纳出的 knowledge / rule / skill / script / profile / summary，带来源、证据、置信度、状态、审核人和权威类别。`memory_class` 将资产分为可长期复用的 `durable`、应回写业务表的 `canonical`、仅供历史检索的 `transient` 与待人工判断的 `unclassified`
- **对话学习**：Memory Miner 只消费用户真实输入和已验证工具结果，不消费 Gateway 为执行而补充的文件路径、控制指令或模型答复。它从证据中抽取规则、skill、知识和运营事实，再由独立治理子调用复核长期资产的权威类别/相关记忆关系，以及运营事实是否确为已经发生或正在发生；只有双方一致判定为 `durable` 且语义为新内容的长期候选才能自动发布，只有通过独立事实复核的进展/决策/风险等可变事实才能进入 `work_evidence`。员工档案、任务、项目、日程等 `canonical` 主数据必须由对应领域工具维护
- **worker 学习**：需要结构化沉淀的任务会在领取时下发 JSON Schema；交互式 Worker 把严格 JSON 写入 `.nbco/result.json`，服务端校验 schema、文件归属和任务身份后再把其中的知识、规则、Skill、实体或待确认问题进入治理流程。自然语言汇报只用于用户阅读，不再解析控制前缀
- `score_learning_candidates` 会给候选计算 `value_score`，精确相同内容可幂等归档。文本相似只用于召回，语义重复或冲突由 Eino Agent 结合 `search_context` 审核。月度治理会触发预评分，打开网页只读数据。
- 超级管理员在 **学习与评测 → 知识审核** 查看候选内容、来源证据和适用范围。待确认归属的知识、规则或技能，需先核实为长期有效，再单独批准。发布时资产写入与候选状态一起提交。项目经验走独立审核流程。
- **审核发布**：超管用 `list_learning_candidates` 查看，用 `approve_learning_candidate` 发布 `durable` 知识/规则/Skill，用 `classify_learning_candidate` 把误入长期资产的主数据或短期事件可逆归档。状态机禁止已拒绝候选被重新发布，也禁止未分类候选绕过权威判断
- **版本回滚**：知识/规则/Skill 更新前会写入 `knowledge_versions`；误改后用 `list_knowledge_versions` / `rollback_knowledge` 恢复
- **资料实体库**：worker 资料分析可同时输出客户、项目、合同、制度、联系人等结构化实体，入 `material_entities`，再由 `list_material_entities` 检索
- **对话回归用例**：`create_eval_case` / `list_eval_cases` 保存格式、隐私、工具纪律等红线用例，作为后续自动评测入口

这层是“智能学习”的治理面：长期规则、执行方法、公司事实可以越来越多；业务检索层只召回有权限的少量 skill 元数据，再由 Eino skill middleware 让主 Agent 判断是否加载完整内容，不靠无限拉长系统提示，也不额外运行一轮 Skill Router。

## 公司资料分析与 worker 归属

普通 worker 默认仍是最小权限白名单，只能干活、汇报、沉淀知识。超管可以把可信工作机上的 worker 设置为 **admin worker**：

- `set_worker_admin(worker_id, true)`：将指定 worker 提升为系统级 worker，工具能力等同超管；用于 nbco 自升级、资料入库、维护任务
- `set_worker_admin(worker_id, false)`：撤销系统级能力，回到普通 worker 最小权限
- worker 仍然绑定 `owner_id` 监护人：普通用户只能管理自己名下 worker；超管可管理全部。admin worker 的设置权只给超管
- `analyze_company_materials`：把 `/api/files` 上传得到的系统文件 ID 派给**发起人名下的 worker**，创建 “Company Intelligence Inbox” 任务；worker 读取 PDF/XLSX/TXT/图片后输出结构化学习候选，nbco 解析入 `learning_candidates`
- 自动选择严格按发起人归属：谁安排资料分析，就调用谁名下 worker；超管默认也用自己名下 worker，只有显式指定 `worker_id` 时才会调别的 worker

### 文件输入缓冲

Telegram 私聊收到 PDF/XLSX/TXT/图片/视频等文件时，nbco 会先下载到统一文件库，生成系统 `file_id`：

- 纯文件消息没有文字说明时，只暂存文件并等待用户下一步指令，不主动分析
- 文件消息带说明文字时，本轮上下文会包含刚上传的系统 `file_id`
- 用户说“这几个文件/刚才那两个附件”时，助手可用最近 24 小时的摘要解析指代。`list_recent_files` 查本人或当前群的近期接收记录，`since_hours` 支持 1 到 8,760 小时，超出范围会提示修正。查业务进度用 `material_cases`，不受上传时间窗限制
- 明确要求记账时，AI 可调用 `record_expense` 直接识别本人凭据。登记后仅移出对应的个人待处理文件，保留同批其他材料
- 需要做公司材料分析或跨文件归纳时，AI 可调用 `analyze_company_materials`，由发起人名下 worker 下载任务附件并处理
- 简单文字事实不派 worker，直接走 `save_knowledge` / 信息字段 / 任务工具
- `send_file` 可把 nbco 文件库里的文件发送回 Telegram 用户；发给自己只需能访问该文件，发给别人需要 `send_msg` 权限。worker 产物、整理后的 XLSX/PDF/TXT 可通过这个工具交付给用户

## 脚本 SDK

Starlark 脚本工具默认仍是受限纯逻辑运行时，但可以通过两个受控 builtin 使用 nbco 能力：

- `nbco_tool(name, args={...})`：调用当前用户有权使用的 nbco tool，所有权限裁剪、目标校验、审计记录照常生效；脚本不能递归调用自己
- `nbco_ai(prompt)`：发起一个无工具、短时限的 AI 子调用，适合模糊分类、轻量总结、字段判断；复杂执行仍应调用 worker 或正式工具

Starlark 定义 `run(args)`，按调用者身份使用上述接口。它无法直接访问数据库、文件系统、网络或 Shell，也不能嵌套执行需要审批的工具。

Python、JavaScript 和 Shell 工具仅在隔离环境可用。个人脚本绑定 `use_toolbox`。团队隔离脚本默认要求 `manage_worker`，管理员也可指定 `required_action=use_toolbox`。这些程序从 `args.json` 和 `files.json` 读取参数及文件清单，从标准输出和 `output/` 返回结果，不能直接调用上述 Starlark 接口。

## 权限体系

**主动权限**（存在操作者身上：我能做什么、作用于谁）：`write_profile` / `view_self_intro` / `manage_perm` / `send_msg` / `create_project` / `edit_info` / `manage_mandatory_schedule` 使用稳定用户 ID 或 `_all`；`manage_telegram_group` 使用稳定 `group_ref` 或 `_all`；`generate_key`（兼容别名 `invite_employee`）/ `manage_worker` / `use_toolbox` 属于系统或自有资源能力，目标使用 `_all`，具体 Worker 归属在执行时重新校验。`list_permission_actions` 可读取当前完整能力词表和作用域，不需要从角色名称猜权限。

**被动权限**（存在被操作者身上：谁能对我做什么）：`view_profile:<作者ID>` / `view_profile:_all`。

规则：角色/Skill 只决定 AI 的工作方式，不携带权限；权限是以 `granted_by → user_id + action + target` 表示的能力委托边。超管建立授权根；非超管必须同时拥有对“被管理人”的 `manage_perm` 和准备转授的能力，且目标范围不能放大、不能管理超级管理员。同一能力可以来自多个独立上级；读取和执行只认可从当前有效超管根可追溯的委托链。超管可撤全部来源，普通管理者只能撤自己或其管理链下级签发的来源，不能覆盖同级或更高层授权；撤销上游后会永久清理失去全部来源的下游授权，仍有另一条有效来源则保留。停用身份只暂停整条链，重新启用后恢复；明确撤权、Admin Worker 降级或吊销才永久清理失效链。授权、撤权和身份状态切换使用同一数据库图锁，工具层先验检查不能被并发变更绕过。

例如：超管可授 CEO `manage_perm:_all` 与 `generate_key:_all`，CEO 再把邀请能力授给下属；两个组长 A/B 如果没有彼此的 `manage_perm`，即使都能邀请员工，也不能互相改权限。任务分配不会再隐式产生永久员工资料权限；任务、附件、参与者和 Worker claim 使用任务级访问关系，长期能力必须显式授权。已创建的业务对象保留审计身份，但每次后续变更仍按当前权限检查：例如失去 `manage_mandatory_schedule` 后不能继续修改仍为 mandatory 的日程，但可以把它降为 optional 或取消。

### 权限 → 工具矩阵（装配期裁剪）

工具集在组装时就按权限裁剪（`tools.toolPerm` 是工具到能力的事实来源，`perm.ActiveActionDefinitions` 是能力词表的事实来源）：没有对应权限的用户**看不到**该工具，而不是调用时才被拒；handler 和存储层仍保留目标级、所有权和委托链校验（有能力 ≠ 对任意目标都行）。`list_capabilities` 还会返回当前能力的 `granted_targets`，供 Agent 规划时理解真实边界。

| 所需权限 | 解锁的工具 |
|----------|-----------|
| （人人可用） | 自我视角全部：我的任务/项目/验收、清单、进度、画像自助、知识库、角色、提醒、Access Token、list_workers、转授自有权限 |
| 人员账号的私有会话 | `record_expense` / `review_expense` / `expense_report` / `export_expenses`，团队范围仅超级管理员可用 |
| `create_project` | `create_project` / `list_worker_candidates`（私聊比较候选员工） / `assign_task` / `delegate_review` |
| `generate_key` | `invite_employee` |
| `send_msg` | `send_message` |
| `edit_info` | `update_user_info` |
| `write_profile` | `save_infos_on_user` |
| `manage_perm` | `grant_passive_perm` / `revoke_passive_perm` / `view_user_perms` |
| `use_toolbox` | `run_code`、维护和运行自己的隔离脚本、使用管理员授权给该权限的团队工具 |
| `manage_worker` | `create_worker` / `issue_worker_bind_code` / `delegate_worker_agent` / `run_worker_command` / `revoke_worker`（非超管仅限自己名下的 worker，创建者即监护人） |
| `manage_mandatory_schedule` | 允许在 `schedule_once_push` / `schedule_recurring_push` / `update_schedule` 中，对授权范围内的接收者设置 `recipient_policy=mandatory`；仍需相应 `send_msg` 权限 |
| 超管 | `company_overview`、信息字段管理、用户启停、角色管理、行为规则 `save_rule` / `list_rules` / `set_rule_pinned`、成本统计 `ai_usage_stats`、底层兜底 `low_level_db_query` / `low_level_db_exec`、Telegram 群控制 |

**普通 worker 机器账号**只拿白名单最小集（干活与沉淀知识：我的任务、进度、清单、知识库），即使其令牌访问 `/api/chat`、`/mcp` 也无法越权。显式设为 admin 的 Worker 是受审计的系统执行身份，仍只有其 owner 或超管能向它派发；每次执行保留 `requested_by`、任务/文件范围和 Worker 身份，不能靠改名或角色提示词获得权限。

## 测试

开发检查使用 Go 1.27.5、Node.js 26 和 Python 3。Web 资源由 Go 嵌入，运行中枢无需安装 Node.js。

**集成测试会清空测试表。** 运行前请确认 `NBCO_TEST_PG_DSN` 和 `NBCO_TEST_QDRANT_URL` 为空，或只指向专用临时数据库和测试用的 Qdrant。多个包共用测试库，需按包串行执行。

```bash
go mod tidy -diff
go mod verify
go vet ./...
go test -p 1 -count=1 ./...
for file in gateway/httpapi/web/*.js; do node --check "$file"; done
node --test gateway/httpapi/web/*.test.js
python3 -m unittest discover -s deploy -p 'test_*.py'
python3 -m unittest discover -s deploy/backup -p 'test_*.py'
```

有 Docker 时运行 `python3 scripts/smoke-local.py`，用随机项目名和本机端口构建镜像，验证首次登录、邀请、交付、两容器重建后的文件与验收、定时提醒和实时未读数。加 `--workers` 可下载并校验六个客户端，再用本地模拟模型验证工作机绑定、重建后接单、交付、通知降级和验收。搭配 `--workers --qdrant-tls` 还会用本地模拟嵌入服务测试完整版 Compose，验证 TLS、容器重建后的向量内容及服务启动日志。脚本使用模拟凭据，结束时清理本次测试的容器和卷。需要支持 [!override](https://docs.docker.com/reference/compose-file/merge/) 和 [configs.content](https://docs.docker.com/reference/compose-file/configs/) 的 Docker Compose。

下例假设已经启动独立的测试服务。真实模型测试需要单独启用，默认跳过。

```bash
export NBCO_TEST_PG_DSN='postgres://nbco:nbco@127.0.0.1:5432/nbco_test?sslmode=disable'
export NBCO_TEST_QDRANT_URL='http://127.0.0.1:6334'
go test -p 1 -count=1 ./...
go test -race -p 1 -count=1 ./...
```
