# 私聊优先使用 Codex

同一台主机上，给本机 ChatGPT 登录持有人自己的 NBCO 网页助手和 Telegram 私聊使用。其他人员、群聊、外部 API、定时任务、带硬性输出上限的请求和工作机继续使用原有通道。工作机的独立验收、语音转写和向量检索不变。

## 配置

在原来的 `ai` 对象中增加以下字段。示例中的 17 请换成登录持有人的 **NBCO 用户 ID**，不要填 Telegram ID。原来的 OpenAI 兼容 API 地址、协议、模型及凭据引用保留。服务商凭据仍由 `~/.config/credentials` 管理，ChatGPT 登录由已安装的 CLI 管理。

```json
"codex_first": {
  "user_id": 17,
  "binary": "/usr/local/libexec/nbco-codex/discover"
}
```

- `binary` 指向可信的绝对路径。默认配置已经使用 OpenAI 且支持隔离线程的 Codex CLI 可以直接填写可执行文件路径。若同一账号平时使用自定义网关，建议使用下方的独立服务。
- `ai.model` 应是两条通道均支持的模型。运行中临时选择其他模型时保持 API 路径。变更账号、模型或关闭此选项前，先让用户处理完待确认操作。已挂起审批绑定原身份、模型和通道。
- 中枢通过 iHTML 读取 [App Server 的账户额度](https://learn.chatgpt.com/docs/app-server#6-rate-limits-chatgpt)。任一有效 Codex 窗口用量达到 100% 就走 API。优先按服务端重置时间复查，缓存最长 5 分钟。未提供重置时间时 30 秒后复查。复查由下一条符合条件的消息触发，恢复后自动回到 Codex。
- 如果额度在首个推理期间用完，仅在没有任何输出、工具执行、审批或其他进度且复查确认额度用完时，才允许将原请求交给 API。已有工具结果时，原有的无工具答复整理逻辑可用 API 总结证据，不能重放执行。连接故障、登录失效、隔离验证失败或取消不会被当成额度用完。
- 回退使用原 API 的费用和数据处理规则。不会自动购买积分、兑换额度或切换账号。停用时移除整个 `codex_first` 字段并重启中枢。

## Linux 上使用独立的 App Server

本目录的 systemd 示例对应以 root 运行 NBCO 且该账号已有 CLI 登录的部署。先确认 `codex -c 'model_provider="openai"' login status`。其他服务用户应按其实际主目录、UID 和文件权限调整模板，避免跨用户暴露套接字。

1. 将已验证的原生 Codex CLI 和配套的 `bwrap` 安装或链接到 `/usr/local/libexec/nbco-codex/{codex,bwrap}`。该目录和文件只允许服务管理员修改。已验证 CLI 0.180.0。
2. 从仓库根目录安装模板。

```sh
install -m 0755 deploy/codex/discover.sh /usr/local/libexec/nbco-codex/discover
install -m 0644 deploy/codex/nbco-codex.toml /etc/nbco-codex.toml
install -m 0644 deploy/codex/nbco-codex.service /etc/systemd/system/nbco-codex.service
systemd-analyze verify /etc/systemd/system/nbco-codex.service
systemctl daemon-reload
systemctl enable --now nbco-codex.service
/usr/local/libexec/nbco-codex/discover app-server daemon start
```

3. 服务通过独立挂载命名空间读取原登录，仅在进程内替换 CLI 的配置视图。宿主的 `~/.codex/config.toml` 不变。服务使用私有 Unix 套接字，发现脚本只返回已运行的地址。CLI 若将套接字放入私有临时目录，脚本通过专用目录解析经过校验的文件名。
4. 校验 NBCO 配置后重启中枢。`-check-config` 仅检查配置，不能验证登录、模型和额度。建议在本人私聊中用无业务数据的短问题验证。日志中的 `route=eino:deep/codex` 表示主轮使用 Codex，`api_quota` 和 `api_quota_retry` 分别表示预检和首轮失败后确认额度用完。账号、登录材料及剩余额度不会传给其他用户。
5. 用 `go test ./ai/einoengine -run TestCodex` 在本地模拟额度耗尽、切换与恢复。设置隔离测试库 `NBCO_TEST_PG_DSN` 后还可验证审批跨重启恢复。无需真实模型请求。
