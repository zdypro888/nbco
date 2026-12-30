# Worker Roadmap

`nbco-worker` 是安装在工作机上的 AI 员工客户端。它是独立能力，不依赖 Telegram：Telegram、Web、HTTP API、MCP 都只是给中枢创建任务和查看结果的入口；worker 只依赖 nbco 的 HTTP/WS worker API。

## 定位

- 中枢 `nbco`：任务、权限、审计、文件、通知、调度、知识与画像的唯一事实源。
- `nbco-worker` 使用内置模型工具或本地交互式引擎，在授权的工作目录中执行领取的任务。
- 真实员工：可以不安装 worker，照常通过 Telegram/Web/API 接任务、汇报、验收。
- AI 员工：worker 用户是一种特殊员工账号，复用同一套任务流转、进度、验收、返工、催办和审计机制。

## 已有能力

- `bind` 写入本机配置，Worker Access Token 与服务端 worker 用户绑定；它不同于真人员工一次性邀请。
- `run` 后通过 `/api/worker/next` 原子认领任务，数据库是唯一任务队列。
- WebSocket 增强：`wake` 秒级领活、`cancel` 终止当前任务、`ping/pong` 在线状态。
- Codex 和 Claude 仅通过交互式 PTY 驱动，不使用 `claude -p` 或 `codex exec`。DSH 使用本机 ACP 标准输入输出，额外授权请求会暂停任务。
- CVT 处理中文宽字符、光标重绘与终端查询。PTY 分步粘贴提交，根据忙碌状态和屏幕变化判断回合结束。DSH 按协议消息区分助手文本、工具状态和回合结束。
- `delegate_worker_agent` 派发目标与范围，由 Agent 自主推进。需要比较候选时可先用 `list_worker_candidates`。原子命令用 `run_worker_command`，默认管道、可选 PTY。
- Claude 通过 `--session-id` 和 `--resume` 指定原生会话。Codex 核对工作目录、启动时间、唯一用户输入标记，排除子代理。DSH 在 ACP 支持恢复时使用原始 ID。运行环境或工作目录变化后轮换原生会话，保留主题摘要。
- Codex 中枢模型运行时：标准 Codex Worker 默认通过自身 Worker Token 访问 nbco 的 Responses 流式代理，运行模型与上游凭据由中枢统一管理；API Key 不落工作机，模型切换自动进入兼容性指纹。需要工作机自有登录时可显式选择 `model_source=local`。
- 任务级 Agent 循环：CLI 单轮结束但尚未完成/请求输入时继续自主执行；有新进展就不设固定交互轮数，只对连续无进展和任务总时限做资源边界。
- 验收打回后自动重新领取，带上历史过程和打回理由返工。
- HTTP/API 文件上传下载、任务附件挂载、worker 附件下载到 `attachments/`、worker 产物从 `artifacts/` 上传。
- Telegram 网关可选；未配置 `telegram_token` 时，HTTP/API/MCP/worker 仍可运行。
- `engines` 在绑定前查看本机程序，`status` 校验身份与能力，`doctor` 核对通道配置，`workspace` 展示主题目录映射，`once` 单次领取任务，`logs` 读取平台服务日志。
- 启动时报告平台、当前引擎、可找到的程序和工具。任务之间约每分钟复查，按变化上报。自动派发结合目标、验收标准、授权附件类型、实际工具和同类验收结果。

## 后续增强

1. worker 还可增加更细的本机可观测性：当前任务进度、最近 N 条任务日志、平台日志 tail 的服务端视图。
2. 安装分发已有多平台二进制、校验文件和系统服务，仍可补平台包管理器体验。
3. workspace 已有主题映射、CLI session resume 和控制中心执行视图，后续可增加更完整的时间线比较。
4. `material_intake` 与 `nbco_upgrade` 已固化；只在流程稳定、可复用、可验收时新增 workflow，避免为单句需求写高层补丁。

## 文件链路

目标链路：

```
用户/系统上传文件
  -> nbco 文件存储
  -> 绑定到会话/任务/进度/结果
  -> worker 领取任务时下载到工作目录
  -> 选定引擎在工作目录中处理本地文件
  -> worker 上传产物
  -> nbco 通知验收人，可通过 Telegram/Web 下载
```

服务端统一文件模型：

- `files`：文件元数据，含来源、原文件名、MIME、大小、sha256、存储路径、创建人。
- `task_attachments`：任务附件关系，引用 `files.id`，保留 caption、来源消息。
- `task_artifacts`：worker 完成交付物，引用 `files.id`，属于某次进度或提交。

接口建议：

- `POST /api/files`：Web/API 上传文件；每次用户动作携带唯一 `Idempotency-Key`，网络重试复用原值。
- `GET /api/files/{id}`：下载文件，按权限校验。
- `POST /api/tasks/{id}/attachments`：把文件挂到任务。
- `GET /api/worker/files/{id}?task_id=...&claim_id=...`：worker 用当前 claim 下载被授权任务文件。
- `POST /api/worker/artifacts`：worker 上传产物并绑定当前 claim。
- `/api/worker/next`：返回附件列表和下载 URL。

Telegram 入口只做适配：

- 收到 document/photo/video 后先建立文件接收流水，再调用 Bot API `GetFile` 下载到 nbco 文件存储；失败记录不会伪装成可分析文件。
- Telegram 云端 Bot API 下载上限为 20MB。大文件可从已签名的 Mini App 文件中心上传，或配置本机 `telegram-bot-api`。
- 若消息上下文能定位任务，自动挂附件；否则把文件作为会话文件，让 AI 决定挂到哪个任务或创建任务。
- 通知验收时支持发送 artifact 链接；需要时再补 `sendDocument`。

worker 侧：

- 领取任务后创建：
  - `attachments/`：服务端下发文件。
  - `artifacts/`：worker 要回传的产物。
  - `task.md`：任务、验收标准、附件清单、历史记录。
- prompt 明确告诉 CLI：所有输入文件在 `attachments/`，交付物放到 `artifacts/`。
- 完成前扫描 `artifacts/`，上传新增文件，summary 中列出产物。

## 独立运行

worker 脱离 Telegram 应满足：

- 管理员可通过 Web/API/MCP 创建 worker、生成绑定 token、分配任务。
- worker 只通过 HTTP/WS 与 nbco 通信，不调用 Telegram。
- 任务、附件、进度、产物、验收都可以通过 Web/API 完成。
- Telegram 只是通知和对话入口之一；关掉 Telegram 后，worker 队列仍继续跑。

## 真实员工与 AI 员工协同

- 同一个任务系统，不分两套流程。
- 真实员工可以把任务分给 AI 员工，也可以把自己的任务拆一部分给 AI 员工。
- AI 员工提交后仍进验收队列，由分配者或委派审核人拍板。
- 真实员工可以上传补充文件、打回理由和验收意见，worker 返工时自动带上。

## 非木马边界

worker 是明示安装、明示绑定、明示运行的工作代理：

- 不做隐蔽安装，不伪装系统进程。
- 不静默自更新，不从 Telegram 下发可执行文件后自动运行。
- 不扫全盘；默认只在配置的 workspace 与当前 task 目录内工作。
- 不绕过 nbco 审计；任务、进度、取消、产物上传都落库。
- 执行入口是队列里经授权的任务，含内置智能体、交互式 PTY、DSH ACP 或管理员创建的一次性命令。所有引擎共用租约、取消和交付流程。
- 不把用户本机密钥、环境变量、任意文件主动上传；只有 worker 产物目录和显式附件参与传输。

## 实施顺序

1. [x] 文件模型与本地存储：`files` 表、存储目录、sha256、权限校验、下载接口。
2. [x] 任务附件下发：`/api/worker/next` 返回附件，worker 下载到 `attachments/`。
3. [x] worker 产物上传：`artifacts/` 扫描、上传接口、验收通知展示。
4. [x] 显式命令任务：`run_worker_command` → `worker_command` → worker pipe/可选 PTY 执行并回传。
5. [x] Web UI 文件入口：网页上传/下载、材料状态池，脱离 Telegram 完整可用。
6. [x] Telegram 文件适配：Bot API 下载上传文件、必要时发 artifact。
7. [x] worker 运维命令：`status`、`doctor`、`logs`、`workspace`、`once`。
8. [x] 分发安装基础：release 二进制、校验和、服务端下载；仍由用户显式执行。
9. [ ] 平台安装脚本/包管理器体验。
10. [x] 标准工作流：资料分析入库、nbco 单 worker 升级 SOP。
