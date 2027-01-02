# nbco System Map

本文档是 nbco 的能力地图。它不替代 README，而是把当前系统按稳定业务域组织起来，避免功能继续散落成一堆工具。

## 北极星

nbco 是 AI 公司运营中枢：入口可换，运行状态和组织记忆沉淀在中枢。目标是让老板只下目标和做决策，员工只对话和交付，AI 主动完成拆解、派发、催办、总结、学习和治理。

## 业务与工具领域

### 1. People：人员、身份、画像、权限

职责：

- 管理真人员工、AI worker、超级管理员。
- 管理 Telegram 身份绑定、HTTP/MCP Access Token、真人一次性邀请、worker 绑定码。
- Web 首位管理员通过 `/api/bootstrap` 创建，已指定 Telegram 管理员时由指定账号开通。员工通过 `/api/join` 或 Telegram 兑换同一类一次性邀请。Web 创建身份、消费邀请码和绑定个人 Token 原子提交。
- 管理基本信息字段、自我介绍、他人评价、画像可见性。
- 管理资料收集活动，分别跟踪字段齐全度、通知覆盖和完成进度。单个成员的字段定义、姓名、动态字段和活动进度在同一事务内更新。清空字段不新增定义。
- 管理主动权限和被动权限；主动权限是可追溯、可收窄、可多来源的能力委托图，支持用户 ID、Telegram `group_ref` 和 `_all` 作用域；上游撤权会使无其他来源的下游授权永久失效。
- 管理组织组/项目组/部门成员关系。

关键工具：

- `list_users`
- `get_user_info`
- `update_user_info`
- `bulk_update_user_info`
- `create_data_collection_campaign`
- `list_data_collection_campaigns`
- `get_data_collection_campaign`
- `send_data_collection_reminder`
- `invite_employee`
- `grant_active_perm`
- `revoke_active_perm`
- `list_permission_actions`
- `grant_passive_perm`
- `revoke_passive_perm`
- `view_user_perms`
- `create_org_group`
- `add_org_group_member`

边界：

- 不做 HR 薪酬/考勤系统。
- 稳定员工 ID 是业务编号，可以在成员目录、任务和管理操作中展示并优先作为工具参数；姓名只是可变展示名。
- Telegram 外部 ID、token、token hash 和密钥仍按权限与场景限制；不能把“外部渠道标识”与“内部业务 ID”混为一谈。
- 真人邀请、用户 Access Token、worker 绑定码、Worker Access Token 必须严格区分。
- 资料收集活动是专项追踪基线；没有活动不能证明员工没有自行更新，实际发生记录以 `audit_log` 为准。
- `pending` 只表示字段仍缺失，`notified` 只表示消息已投递。资料更新会刷新完成率，但重复提醒和主动汇报必须由显式提醒或定时规则驱动。

动作闭环：

- 权限裁剪后的完整业务能力目录注册到 Eino 原生 `tool_search`；`search_context`、`query_data`、`list_capabilities`、`search_knowledge`、`search_history` 等通用读取能力常驻。模型自己检索能力和上下文，不在 Agent 前增加第二个模型替它分类或预选 schema。
- 主 Agent 的规划、工具组合、skill 加载、停止条件和正常最终答复全部由 Eino DeepAgent 原生循环负责；编排器不根据自然语言措辞裁决或改写业务回复。Eino patchtoolcalls 负责修复中断会话的悬空调用，输出截断只做无工具的终端恢复，二者都不参与业务决策。
- 本轮工具隔离、参数校验、副作用幂等、审批、权限和审计属于执行基础设施：它们约束一次调用能否安全落地，但不替 Agent 决定用户意图、执行步骤或完成条件。
- 工具参数先按其 JSON Schema 做归一化和验证，再进入审批、审计和业务 handler。异步工具只有在任务已经持久化时才返回 `accepted/asynchronous` 生命周期；待确认、缺参数或无权限不能记成已受理。
- `conversation_turns` 是交互 Agent 的统一生命周期：来源幂等、用户消息、单轮 Eino session、助手消息、动作证据、用量、学习队列和渠道交付都挂在同一稳定轮次 ID 上。用户输入登记和最终结果发布各自使用事务；外部渠道发送单独确认，失败不会伪装成 Agent 未执行，也不会盲目重放未知副作用。
- `ai_usage` 按会话轮次、执行尝试与调用阶段去重。审批暂停时写入已知用量，新检查点不携带已入账的 token。无工具整理独立判断结果、单独记录通道，失败后也保留已知用量。历史合计保持 `unknown/legacy`。
- `chat_messages` 是唯一跨轮对话原文，`action_turns` 是工具执行事实，`work_evidence` 是私聊、群聊、任务和 Worker 结果的统一运营事实投影；它们与成功轮次使用稳定消息/轮次身份连接。每个业务轮次使用独立 Eino managed session，Eino 继续独占本轮规划、工具循环、checkpoint 和恢复，下一轮只从规范聊天与限量动作证据建立上下文，不从另一个可分叉的长期引擎会话读取。
- `action_turns` 不再用关键词猜用户是否想执行动作，也不把 handler 正常返回等同于业务成功。它按实际工具轨迹记录摘要、handler 返回数、证据 JSON 和 outcome，为连续对话和审计提供事实，但不控制 DeepAgent 的本轮回复。
- `audit_log` 是所有工具调用的底层事实流水，超级管理员可通过 `list_system_activity` 按人员、会话、工具、时间和文字查询，不依赖是否创建了专项任务或活动。
- 消息来源信封保存 provider、外部 chat/message/actor 引用、内部 actor user ID、回复/thread 和源时间。Webhook 重放按来源幂等，改名只更新显示快照。

### 2. Work：目标、项目、任务、验收、决策

职责：

- 把战略目标拆成里程碑，再拆成项目任务。
- 支持任务树、依赖、拆分、改派、进度、清单、验收和打回。
- 汇总老板/负责人决策队列：待验收、过期、阻塞、孤儿任务。
- 通过事件总线让任务变化触发 AI 分析和通知。

关键工具：

- `create_goal`
- `add_milestone`
- `preview_milestone`
- `decompose_milestone`
- `create_project`
- `assign_task`
- `split_my_task`
- `reassign_task`
- `accept_task`
- `reject_task`
- `delegate_review`
- `refresh_decision_queue`
- `list_decision_queue`
- `company_overview`
- `search_workspace`
- `search_context`
- `record_fact`
- `query_data`

边界：

- `search_context` 是权限与渠道感知的统一召回入口：私聊/API 跨主数据、运营事实和本人历史；群聊只读当前群共享记录。`query_data` 是可枚举、可过滤的完整只读数据面。Store 对二者都执行行级和字段级权限；凭据、物理文件路径、模型密钥和迁移状态不进入目录。
- `query_data` 的精确查询和 `GET /api/data/{source}` 共用 `ReadDataPage`。`visibility` 描述权限上限，`filters` 进一步缩小实际范围。目录给出已知的封闭取值 `filter_values`。无效字段和非法状态在工具调用、数据 API 和生成视图发布时均被拒绝。
- `total` 与当前页按同一份数据快照计算。`has_more` 表示仍有记录，`page_full` 只表示本页已满。输出受限时按实际返回的完整记录数推进 `next_offset`，超大单条标注 `row_truncated`，`refine_required=true` 时需缩小查询范围。跨数据源或带 `search` 的召回仅供定位，某个来源不可用时不能据此推断无记录。
- `material_cases.active=true` 是未结材料，`owner_action=true` 是待所有者处理的未派发材料，`mine=true` 限本人。`tasks.status=done` 是待验收，`awaiting_my_review=true` 包括委托本人验收的任务，`my_open_work=true` 匹配本人负责或协作的在办任务。`decisions.status=open` 是仍有效的待决策事项，`pending_approvals` 是未过期的操作确认，`worker_runs.active=true` 是工作机执行队列。它们有不同的权限和生命周期。
- `search_workspace` 的错别字改写和跨类型查询由受控 AI 子调用规划；数据库只做字面候选召回、稳定 ID 和权限裁剪，主 Agent 决定最终对象。
- 超管保留 `low_level_db_query` 只读兜底；禁止直接读取凭据表，但已授权业务行保持原值，工具审计另存脱敏投影。所有写入仍优先走领域工具、审批和审计。
- PostgreSQL 中的授权聊天、业务轮次、单轮 Eino 执行日志与 Worker 状态是可恢复的事实源，不做破坏性脱敏；Qdrant、Memory Miner、学习候选、审计摘要和日志属于更宽的派生面，在各自入口脱敏。输出是否展示个人字段或渠道 ID 由工具权限和会话场景决定，不在最终文本阶段正则改写。

- 单一明确执行项直接派任务。
- 复杂任务可先预览分工，确认后显式指定人选与类型。`depends_on` 指向同项目已有任务，`depends_on_steps` 只引用本批前面的步骤。模型调用在事务外，写入时再核对目标、项目、员工和派单权限。
- 单项任务、批量分工、资料分析和普通技能共用能力评估。候选先按权限和归属筛选，模型只评估任务与已上报平台及工具的适配性。资料和技能先核验附件权限，仅提供去掉参数的媒体类型。最终分配仍检查可达性和协议，结合验收记录、负荷和本批预留排序。管理员技能继续走单独的确认和资格检查。
- 派发候选由 `GET /api/task-options` 提供，详情从 `GET /api/tasks/{id}/activity` 读取进度、验收反馈和交付物。负责、协作、验收与关注分别检查权限。交付时的附件关联与状态更新同一事务提交。
- 看板 `GET /api/task-board` 按权限和筛选条件生成计数与当前页。验收人用所见的 `revision` 提交 `expected_revision`。验收结果、历史反馈和决策关闭一起提交，返工再提交时重新开放本次验收。见 [升级与验证](upgrade.md)。
- 已提交任务需要深度核查时委派审核，不在普通对话里“脑补验收”。
- `work_evidence` 统一投影私聊/群聊 communication、群摘要、Worker 结果、用户明确陈述的进展/决策/风险/交付物；`record_fact` 和 Memory Miner 共享消息级幂等键。它让检索、日报和周报看到真实发生的工作，但没有任务关联时绝不冒充正式承诺或验收结果。

### 3. Workers：AI 员工和工作机执行

职责：

- 把可信工作机变成 AI worker。
- worker 通过 HTTP/WS 领取任务、回传进度、上传产物。提交验收通知根据完成记录、任务标识与提交版本复核。自动验收、直接执行或已被新版本取代的提交不会再次产生待审通知。
- 标准 Codex 和 Claude 工作机先核对当前输入界面，再投递任务。原生会话事件只用于本地轮次判断，缺少可识别事件时保留终端适配。跨轮恢复、工作机接单和最终验收仍各自校验。
- 内置 Worker 可按 `research=v1` 获取中枢的只读查询目录。`POST /api/worker/research` 逐次核对机器身份、智能任务与当前领取凭证。旧客户端继续使用原协议，工作机通用聊天和 MCP 权限保持不变。
- `nbco-worker engines` 只发现程序，`status` 展示当前引擎。只有工作机配置决定执行引擎。Codex、Claude 和自定义交互程序使用 PTY。DSH 使用本机 ACP，拒绝额外授权并请求补充信息。显式命令默认用管道，依赖终端时才用 PTY。
- 权限裁剪后的 Worker 稳定 ID、名称和状态进入本轮执行目标目录；用户明确指定执行者时，该目标是执行约束，Agent 不得改用中枢直读代做。`list_workers` 与自适应 Agent 委派属于常驻认知内核，具体执行方式仍由 Eino 根据工具契约决定。
- 私聊里，Agent 可用 `list_worker_candidates` 只读比较授权范围内的员工。每次查询按 ID 分页，包含上报时间、环境、连接状态、在办数和分类验收次数。无历史代表未知。查询不会派单、预留名额或触发模型评分。Agent 可指定 `assign_task.assignee_id`，也可留空让系统按目标、验收要求和实时负荷匹配。
- 支持 worker 能力上报、主题 workspace、任务附件、返工产物回注。
- 按工作机、引擎和主题隔离原生会话。Claude 使用明确的 UUID，Codex 核对任务原文的随机回显标记，DSH 通过 ACP 协商会话。工作目录或运行环境指纹变化会使旧引用失效，主题摘要仍保留。
- 支持 admin worker 执行系统级维护和资料入库任务。

关键工具：

- `list_workers`
- `list_worker_candidates`
- `create_worker`
- `issue_worker_bind_code`
- `delegate_worker_agent`
- `run_worker_command`
- `revoke_worker`
- `set_worker_admin`
- `analyze_company_materials`

标准工作流：

- `material_intake`：资料分析入库。
- `nbco_upgrade`：单 worker 执行升级脚本、测试、部署、健康检查和回滚判断。

边界：

- worker 是明示安装、明示绑定、明示运行的工作代理，不做隐蔽远控。
- 每次领单启动独立交互进程，中枢保存主题工作目录和摘要。
- 生产升级必须保持在一个 worker 任务里，不拆成多个并发任务。

### 4. Memory：知识、规则、skill、历史、学习治理

职责：

- 管理事实知识、行为规则、可复用执行方法、历史对话检索。
- 聊天、资料分析和通用知识进入学习候选。普通项目 Agent 的交付经验单独保存在项目内，正式验收通过后形成待审草稿。
- 对候选做审核、精确幂等、相关内容召回、语义关系判断、发布和回滚；文本相似度不直接裁决重复或冲突。
- 在候选层区分 `durable` 长期方法、`canonical` 业务主数据、`transient` 短期事件和 `unclassified` 待判断资产；只有 `durable` 可进入长期知识/规则/Skill，主数据必须回到其领域表。
- Memory Miner 只读取真实用户输入和已验证工具证据；Gateway 注入的文件上下文、执行要求和模型答复不构成用户长期意图。提取出的运营事实还要经过独立语义复核，疑问、命令、愿望和待执行动作不会仅凭一次提取进入事实层。
- 把相关 rule/skill/knowledge 按需注入系统提示，避免提示词无限膨胀。
- 同一轮知识、规则、skill 和历史检索复用查询向量；embedding 短时故障会限流并回退词法检索。
- PostgreSQL 是唯一事实源；Qdrant 是可重建索引。Qdrant 只返回 `source + entity_id + score`，任何正文都必须回 PostgreSQL 经过当前用户的行级和字段级权限复核。
- 文本型结构化数据由统一同步器按内容哈希增量写入 Qdrant；语义召回与 PostgreSQL 词法召回通过 RRF 融合，同一事实换一种说法仍可命中。
- 物理 collection 绑定 embedding 模型名、维度和固定探针的量化输出指纹；供应方忽略模型名或在同名同维度下更换模型时会自动新建索引，不会把新查询向量与旧文档向量混用。
- 人员盘点按管理员、知识治理按公司确定周期范围。`automation_snapshots` 冻结本月对象，`automation_runs` 保存批次结果和周期汇总。只有汇总可发通知，已尝试投递的旧批次不再合并。无变化、无异常的月份只保存结算结果。
- `automation_item_reviews` 记录每个范围内各对象最近一次核实的输入。人员盘点比较任务和验收指标，忽略画像自身的更新。执行成功或确认无需更新时，输入版本与批次结果原子保存。失败、结果不确定和丢失租约均不能推进版本。

关键工具：

- `save_knowledge`
- `search_knowledge`
- `search_history`
- `save_rule`
- `list_rules`
- `set_rule_pinned`
- `save_skill`
- `search_skills`
- `load_skill`
- `propose_learning_candidate`
- `list_learning_candidates`
- `approve_learning_candidate`
- `reject_learning_candidate`
- `score_learning_candidates`
- `rollback_knowledge`
- `set_knowledge_active`

边界：

- fact/rule/skill/profile 不混用。
- 项目经验通过 `source_review_id` 与 `source_attempt_id` 关联验收和实际交付。每次发布保留独立版本和匹配方式，恢复旧版会生成新版本。管理员主动整理时仅把四个可编辑字段交给无会话、无工具的模型。
- 短语版与已有试用优先。管理员另行启用的语义版在同项目、类别、主题内提供有界摘要。模型仅可返回本次候选序号或放弃。调用期间不占用数据库连接或行锁。下发时重新校验活动版本、领取凭据、范围与首审状态，同一执行的重试沿用原版和分组。
- `PreviewWorkerPractice` 和 `AssignWorkerPractice` 共用触发短语与任务输入的匹配规则。试匹配按任务取首次完成的执行输入，排除原始和合入草稿的来源，先取样再计算命中。不建试用记录，不随机分组，也不作为验收证据。
- `worker_practice_trials` 按任务固定版本和分组。匹配要求同项目、任务种类、主题类型和主题键。试用的首审绑定具体执行尝试，重试与返工不会生成重复验收样本。对照比较使用原分组，策略排序只使用自报采纳后的首审记录。详见[项目经验](../README.md#从验收中改进项目经验)。
- 超管明确提出“以后/默认/记住/永远不要”这类行为约束时，走 rule。
- assistant 文本不能独立成为学习证据；抽取结果还要经过独立 AI 治理复核，过度泛化、一次性请求和可变运行状态进入待审或拒绝。冲突规则不会自动并排生效。
- 有效聊天全部可语义检索；`search_history` 与 `search_knowledge` 作为常驻只读工具由主 Agent 按当前目标调用，不再运行独立的记忆路由模型。历史短答碎片和退役控制文案保留审计但不进入重放或 Qdrant。
- 知识、规则和 Skill 使用可逆 active 生命周期。归档项不再参与检索、常驻提示或 Skill 路由，版本和原始数据仍可审计、恢复。
- 每个已提交对话轮次原子记录规则 `injected`、Skill `candidate/loaded` 和轮次结果；治理页面可区分“召回过”与“真正被 Agent 使用过”。

### 5. Comms：Telegram、群、通知、文件

职责：

- Telegram 私聊和群聊入口。未绑定可用 Telegram 通道且有 Web 凭据的活跃真人可在站内收件箱接收任务、文件和日程通知。
- `/api/inbox` 只读取本人通知。站内信与投递回执在同一事务写入，提交后唤醒本进程当前用户的可见网页。切换用户或页面不可见时取消等待。外部渠道失败不自动改投站内。
- 群状态、跨会话消息事实流、群监听、事件监控、每日摘要、成员可见信息、自动邀请、群消息管理。
- 文件上传、下载、任务附件、worker 产物、Telegram 文件收发。
- 定时提醒、循环提醒、AI 推送。

关键工具：

- `list_telegram_groups`
- `get_telegram_group`
- `list_telegram_group_messages`
- `list_telegram_group_members`
- `resolve_telegram_group_members`
- `set_telegram_group_listen`
- `set_telegram_group_auto_invite`
- `set_telegram_group_monitor`
- `set_telegram_group_digest`
- `send_telegram_group_message`
- `edit_telegram_group_message`
- `delete_telegram_group_message`
- `pin_telegram_group_message`
- `list_recent_files`
- `delete_file`
- `send_file`
- `schedule_once_push`
- `schedule_recurring_push`

边界：

- 群聊默认只响应点名；监听只记上下文，不主动插话。
- 普通监听、事件监控、每日摘要是三个独立消费者，共用跨 `/new` 保留的群消息事实流；关闭一个不会破坏另外两个。
- 事件监控按消息批次交 AI 判断管理价值；每日摘要是有稳定来源身份的持久自动化，不属于业务任务。
- [群聊跟进](telegram-followups.md)复用监控提取的约定和风险，发起人通过私聊 `/followups` 或工作中心核对。跟进记录只对本人可见，关联任务不改变任务状态，确认派发才进入现有任务流程。
- 原始群聊属于可按需查询的 communication 证据；公司概览、老板日报和周报只主动展开结构化摘要、进展、风险、决策与交付物，原始消息本身不会单独触发老板日报。
- 群共享会话禁用 token、权限、worker 命令、规则修改等敏感工具。
- Telegram 格式只使用 Telegram HTML 子集；非法 HTML 自动降级纯文本。
- 交互回复先完成 `conversation_turns` 结果事务，再调用 Telegram；实际发送成功后才标记 `delivery_status=delivered`。失败保留可查询的结果与错误，不把“模型完成”和“用户收到”混成一个布尔值。
- 上传材料具有 `received → queued → processing → needs_input/completed` 生命周期。普通 Web 上传会建立索引任务和待处理材料项。交付专用文件使用 `purpose=task_delivery`，保留文件与索引，跳过额外的材料待办。Telegram 同一 media group 归为一个材料项。

### 6. Automation：工作流、脚本、MCP

职责：

- 把稳定流程固化成 workflow。
- 个人脚本使用 `use_toolbox`，仅本人使用断网环境。团队脚本由超管管理。定义修改、测试和启停均按版本处理，发布关联候选与启用脚本在同一事务中完成。
- 个人脚本共享使用独立的版本快照和提交者提供的合成示例。审核试跑后发布的成员列表与 `use_toolbox` 同时生效，每次调用重新核对。外部账号按用户、服务、定义和授权版本校验。
- 外接 MCP 目录按服务独立刷新。可按操作配置白名单和影响类型，写入与执行绑定具体工具定义及参数确认。工作机本地技能由本机配置指定。参见[扩展指南](extensions.md)。
- 日报、周报先筛选接收人，再由 `automation_runs` 认领。每日清单按本人责任与提交版本筛选，超管的全局摘要只在认领后生成。前置受阻期间保留截止提醒，暂停周期催办。
- 封闭后台自动化跳过动态语义检索，但固定加载公司常驻规则与有界的当前用户规则，确保自动运行不绕过已学习的个人要求。

关键工具：

- `list_workflows`
- `start_workflow`
- `list_script_tools`
- `get_script_tool`
- `create_script_tool`
- `update_script_tool`
- `test_script_tool`
- `enable_script_tool`
- 外接 MCP tools

边界：

- `ihtml` 是 Web 界面运行时，不是第二个 AI 中枢。宿主只向当前轮次附加用户作用域的 `ui_*` 工具；模型、DeepAgent、会话、memory、skill、权限与审计仍由 nbco 统一提供。
- 通用 Eino 执行与原生 Responses transport 已归入 `ihtml/agent/eino`，`ai/einoengine` 只转换领域契约并桥接工具幂等上下文键；旧 `eino:chat` 命名空间和数字/turn 会话校验保留。nbco 的权限筛选、PostgreSQL runtime store、规范聊天历史与动作回执不下沉到库。
- 独立对话页使用 `ihtml.mountChat`，动态工作台使用 `ihtml.mount`，两者都接现有 `/ui/` ChatBackend 和同一个 nbco Orchestrator，不实例化第二套 `ihtml/chat` 后端。新项目的通用桥接、扩展 hooks、示例和实践记录维护在 ihtml 的 `docs/ai-integration.md`。
- ihtml 的可复用确认卡与 nbco 的业务审批不是同一授权边界：页面确认不能替代审批记录、实时权限和工具幂等检查。`manual_tool_only` 保留独立执行语义；原生 `checkpoint` 路径通过 Eino 中断暂停原轮次，再由 nbco 持久化待确认工具、进度和签名密钥。网页确认/拒绝验证用户、渠道、卡片完整性和有效期，数据库原子领取原轮次；批准记录只允许精确的后续用户确认消息消费。恢复时刷新权限与工具契约，保留原 invocation scope，拒绝不执行，暂停不记完成，重连从服务端加载确认卡。运行中崩溃的未知副作用不自动重放。
- 动态工作台源码、页面、KV 与修订保存在 PostgreSQL，浏览器只持有短期连接票据；UI Item 以当前用户权限调用 nbco API，不携带长期凭据。
- workflow 编排业务过程，仍然创建标准任务或调用标准工具，不绕过审计。
- Starlark 仅可通过受限的内置接口调用授权能力。隔离脚本使用和 `run_code` 相同的断网容器和文件权限，镜像变化后需重新验证。持久工作区、项目依赖或长流程可派给工作机。

### 7. Ops：部署、健康、模型、成本、回归

职责：

- 管理 AI 模型设置、stream_reasoning、用量统计。模型页分别展示绑定成员的私聊策略和最近一次调用通道，手动测试只检查 API。Web 与 Telegram 共用模型发现和切换校验，区分网关当前已加载的模型和供应商目录。
- 暴露 `/healthz`、`/readyz`、`/version`、管理页运维状态。
- 监控 AI 引擎连续失败并告警超管。
- 管理部署升级脚本和 worker 发行物。
- 管理并真实执行对话 eval case：使用生产工具 schema、权限、检索和 Eino Agent loop，但用模拟 handler 隔离副作用。
- 运营控制中心集中展示对话/工具/动作/投递失败、Worker 重试/待输入、学习冲突、材料积压和评测退化。
- 统一调度数据生命周期任务：跨进程租约、dry-run、运行账本、失败重试和控制中心状态；领域模块只提供基于稳定 ID/终态/保留期的检查与回收函数。

关键工具：

- `list_capabilities`
- `get_ai_settings`
- `set_ai_settings`
- `ai_usage_stats`
- `list_eval_cases`
- `create_eval_case`

管理 API：

- `POST /api/admin/ai-settings/test` 只测试已保存的当前模型，固定短提示不携带业务内容。连接测试、实际模型对话结果与进程就绪状态分开记录。
- `GET /api/admin/evals`：案例、最近运行和最新健康。
- `POST /api/admin/evals/run`：运行单个或全部启用案例并持久化结果。
- `GET /api/admin/maintenance`：查看维护策略、任务租约和最近运行。
- `POST /api/admin/maintenance/run`：超级管理员 dry-run 或幂等触发实际维护。

边界：

- 中枢用 Eino 管理工具、审批和会话。默认模型来源是 API，可为登录持有人[开启 Codex 优先](../deploy/codex/README.md)。Codex 只在隔离临时线程内提出工具调用，工作机的 CLI 执行通道保持独立。
- 部署脚本必须环境中立，部署环境差异放到配置或服务器本地环境变量。
- 健康检查必须能反映 DB 可用性，不能死 200。
- 业务事实与审计事实不得注册为自动清理任务；可自动处理的范围只包括可重建派生数据和用途已终结的临时数据。

### 8. Research 公开信息检索

- `search_web` 选择一个公开索引，`fetch_url` 读取原文，`browse_web` 渲染动态页面。查看来源并交叉核对，网页、摘要和下载内容都按外部数据处理。
- `browser_action` 只在具备相应权限且支持确认的对话中提供。每次操作使用全新的隔离浏览器。逐请求验证公网目标，提交限于确认过的同源 HTTPS 地址、类型和正文。详情见[运行说明](../deploy/toolbox/README.md)。

### 9. 费用与复核

- `ledger` 统一以最小货币单位计算，按币种汇总。`store/expenses.go` 与 `store/expense_settlement.go` 在同一事务核对凭据归属、版本、实付、退款、制度与最新可比历史。
- `record_expense` 登记，`review_expense` 操作指定版本，`expense_report` 和 `export_expenses` 复用月报。对账只读。`review_expenses` 涵盖全公司，不能代替本人改写明细。
- `store/day_items.go` 从各来源推导本人待办，延期仅关联指定版本。`store/task_waits.go` 合并同一任务重叠的前置等待区间。两者都不另建一套任务状态。

## 能力注册中心

代码中的能力注册中心位于 `tools/capabilities.go`。它从真实工具集生成能力目录，并标注：

- `domain` 包括内置业务领域、公开检索和宿主扩展。
- `required_action`：需要的主动权限或 `superadmin`。
- `granted_targets`：当前用户对该能力实际持有的稳定目标范围。
- `risk`：`normal` / `sensitive` / `approval` / `admin`。
- `available`：当前用户/入口是否可用。
- `worker_allowed`：worker 机器账号是否可用。
- `group_allowed`：群共享会话是否可用。
- `maturity`：`stable` / `experimental`。
- `usage_30d` / `failures_30d` / `last_used_at`：能力真实使用与健康度。

`list_capabilities` 绑定本轮最终工具集，包含授权的宿主扩展，保留群聊、只读、审批和自动化限制。管理员的完整注册表另外提供最近使用情况。

## 工作流模板

代码中的工作流模板位于 `tools/workflows.go`。

首批已实现：

- `material_intake`
  - 输入：`file_ids`、`instruction`、可选 `worker_id/title`。
  - 行为：创建 Company Intelligence Inbox 任务，挂载文件，派发起人名下 worker 分析。
  - 输出：学习候选和结构化实体进入后续审核。

- `nbco_upgrade`
  - 输入：可选 `worker_id/ref/repo_dir/title`，必须 `confirm=true`。
  - 行为：选择 admin worker，创建一个显式命令任务，执行 `scripts/upgrade-nbco.sh`。
  - 输出：测试、构建、部署、healthz 和回滚状态写入任务完成汇报。

新增 workflow 的规则：

1. 先判断它是否是可重复、可命名、可验收的流程。
2. workflow 只编排，不能绕过权限、审计、任务状态机。
3. 高风险 workflow 必须有显式确认参数或两段式审批。
4. workflow 文案和参数必须能被 `list_workflows` 清楚展示。

## 控制中心信息架构

- `运营总览` 显示需关注的问题、未处理资料、任务和待决策事项。新团队可直接邀请成员或创建任务。
- `工作中心` 可派发、记录进展、附文件交付、打回和验收。按项目、责任人、参与角色或任务编号筛选，归档后仍可通过原任务链接定位。
- `文件中心` 区分本人上传文件、待处理材料和分析任务。材料列表与首页共用 `material_cases`，分开显示材料组数和关联文件数。超级管理员可切换公司和个人范围，跨页选择仅作用于自己可派发的材料。
- `成员` 按身份、状态和关键词分页查询，邀请后按稳定用户 ID 关联工作。个人和超管可按权限查看验收、返工、按时提交和独立工作机执行统计。
- `提醒` 可创建、改期、取消、退订和查看本人最近的投递状态。改期和取消校验日程代次，逐人投递时复核认领与订阅。
- `通知` 从顶栏打开，可按页标记已读、直达相关任务或下载明确发送给本人的文件。
- `学习与评测` 支持候选治理、规则和技能使用归因、合成多轮回归与候选对照。`evalspec` 校验声明式输入，`chat/eval_sequence.go` 按身份和渠道隔离历史，仅调用模拟工具。
- `模型管理` 展示模型来源和当前设置，支持搜索、切换、恢复默认模型以及单独调整推理展示。
- `运行日志` 在展开后加载动作记录，展示模型调用、迭代与上下文压缩次数。
- `系统运维`：运行时、索引、迁移、产品健康和能力成熟度/使用率。
- `动态工作台` 与 `对话` 按需加载 ihtml SDK，使用同一个 nbco Orchestrator/Eino。Web 对话记录按本人及 `web:ihtml` 渠道分页，切换话题会检查当前话题、最新轮次和待确认操作。
