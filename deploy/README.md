# 部署辅助

- [升级与验证](../docs/upgrade.md) 包含 0101 至 0123 的数据库迁移、Docker 附件卷、回退和验收步骤。
- [隔离浏览器与代码运行环境](toolbox/README.md) 供中枢按需启用，支持本地 Docker 和 Podman。
- [私聊优先使用 Codex](codex/README.md) 使用服务机已有登录，在额度耗尽时切换到已配置的模型 API。
- 使用 `scripts/upgrade-nbco.sh` 时，默认更新已安装的本机工作机程序，仅重启正在运行的服务。已停止的服务保持停止。`NBCO_UPGRADE_WORKER=0` 只升级中枢，`NBCO_UPGRADE_WORKER=1` 会在升级后启动工作机，即使之前处于停止状态。可下载的客户端由 `scripts/build-worker-releases.sh` 单独构建。
- [backup](backup/README.md) 提供 PostgreSQL 备份、systemd 和 launchd 模板。文件原件需要另外备份 `file_store_path`。
- [qdrant](qdrant/README.md) 提供本机语义索引服务。索引可以从 PostgreSQL 记录重建。
- [telegram-bot-api](telegram-bot-api/README.md) 提供可选的本地 Bot API 服务模板。
- [logging](logging/README.md) 配置 journald 持久化、容量和保留期。
- [工作机容器](worker-sandbox/README.md) 提供本机中枢接入、远程绑定和可选 CLI 镜像。

## 给 systemd 服务提供凭据

中枢用 `$HOME/.config/credentials` 解析凭据引用。某些系统服务没有 `HOME`。请在中枢的 `[Service]` 中通过 `Environment=HOME=/部署账户的主目录` 指定实际路径，例如 root 账户用 `Environment=HOME=/root`。修改后运行 `systemctl daemon-reload`。手动发布或临时单元也应使用相同的账户和主目录。可在停服前用下列命令检查 root 部署的实际配置，其他账户请替换用户名、主目录、工作目录和程序路径。

```bash
systemd-run --quiet --wait --pipe --collect --uid=root --setenv=HOME=/root \
  --property=WorkingDirectory=/root/nbco \
  /root/nbco/bin/nbco -config /root/nbco/nbco.json -check-config
```

Qdrant 和本地 Telegram Bot API 模板共享一个 Python 3 启动器。从仓库根目录安装。

```bash
install -D -o root -g root -m 0755 deploy/service_credentials.py /usr/local/libexec/nbco/service_credentials.py
```

模板按部署账户为 root 的 Linux 主机编写。systemd 的 [StandardInput=file](https://man7.org/linux/man-pages/man5/systemd.exec.5.html) 把该账户现有的 `~/.config/credentials` 作为只读输入。若统一文件属于其他部署账户，在单元里改用其家目录的绝对路径，并确认该路径对服务管理器可用。不要把统一文件复制到各服务的工作目录。启动器在运行目标程序前将标准输入替换为 `/dev/null`，只为目标服务提取所需的环境变量。

| 服务 | 统一 JSON 中的路径 | 目标程序使用的变量 |
| --- | --- | --- |
| Qdrant | `/nbco/qdrant/api_key` | `QDRANT__SERVICE__API_KEY` |
| 本地 Telegram Bot API | `/nbco/telegram/api_id`、`/nbco/telegram/api_hash` | `TELEGRAM_API_ID`、`TELEGRAM_API_HASH` |

上表是辅助服务模板的默认结构。现有文件字段不同可调整 `service_env` 的路径并同步中枢引用，保留其他配置。中枢中的 `telegram_token` 是机器人令牌，与上表的应用身份不同。模板升级顺序为先核对凭据字段，再安装启动器、替换服务单元、执行 `systemctl daemon-reload`，最后重启对应服务并验证。模板不再读取单独的服务环境文件。
