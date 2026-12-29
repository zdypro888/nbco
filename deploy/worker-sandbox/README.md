# 用 Docker 接入 AI 员工

默认镜像从本仓库构建当前平台的 `nbco-worker`，通过中枢使用内置智能体。工作机不需要下载发行包、安装模型 CLI 或保存模型 API 密钥。先在中枢指定可用的 `ai.base_url`、模型和凭据引用，确认服务商支持所选模型的工具调用。详见[工作机引擎选择](../../README.md#选择工作机引擎)。

## 在本机 Compose 中试用

适用于从[本机快速启动](../../README.md)新建的实例。在仓库根目录执行，先检查本机的模型配置。已有实例请先读[升级步骤](../../docs/upgrade.md)，尤其注意旧容器中的附件。

```bash
nbco_sandbox() {
  docker compose -f docker-compose.local.yml -f docker-compose.credentials.yml \
    -f docker-compose.sandbox.yml "$@"
}
nbco_sandbox up -d --wait nbco
nbco_sandbox build worker-xiaoma
```

1. 登录 Web，在「AI 员工」里选择「去对话创建」。确认名称并批准创建。回到「AI 员工」，点开新员工并选择「查看绑定码」。不要用真人邀请码。
2. 运行下面的 `bind`。按提示输入绑定码，输入时内容隐藏。绑定码在 24 小时内有效。同一绑定因网络问题中断时，在原卷上用同一码重试即可。
3. 用 `doctor` 核对中枢、员工和引擎。显示 `doctor: ok` 说明通道配置已通过检查，尚未调用模型。
4. 启动服务，回到 Web 查看在线状态，再派一项小任务验证实际交付。

```bash
nbco_sandbox run --rm worker-xiaoma bind
nbco_sandbox run --rm worker-xiaoma doctor
nbco_sandbox up -d worker-xiaoma
nbco_sandbox logs --tail=50 worker-xiaoma
```

中枢通过 `http://nbco:8900` 提供服务。工作机连接专用网络，只有中枢同时加入数据库所在的默认网络。工作机配置在 [Compose 的 sandbox profile](https://docs.docker.com/compose/how-tos/profiles/) 内，直接指定服务名即可单独启动。后续更新中枢时应继续带上 `docker-compose.sandbox.yml`，保证中枢保留该网络。

暂时下线用 `nbco_sandbox stop worker-xiaoma`。重新启动用 `nbco_sandbox up -d worker-xiaoma`。重建容器沿用同一 Compose 项目和命名卷，无需再领码。不要为重启执行 `down -v`，这会删除卷里的数据。

## 连接另一台中枢

在工作机的本仓库 `deploy/worker-sandbox` 目录中执行。请将示例换成工作机可访问、可信的中枢 HTTPS 地址。容器里的 `127.0.0.1` 指向容器自身。

```bash
export NBCO_SERVER=https://nbco.example.com
docker compose run --rm --build worker-xiaoma bind
docker compose run --rm worker-xiaoma doctor
docker compose up -d worker-xiaoma
```

## 需要 Codex 或 Claude CLI 时

独立工作机可以叠加 `docker-compose.cli.yml`。适用于使用旧 CLI 容器的实例，继续使用原项目名和卷。请先在中枢[发布客户端和校验文件](../../README.md#分发和绑定客户端)，确保构建环境能访问 `NBCO_SERVER`。构建会按目标架构下载对应的 Linux 客户端，并检查随附的 SHA-256 文件。只从可信中枢下载。CLI 镜像在构建时检查两种命令的版本，npm 仅为这次安装放行 [Claude Code 的安装脚本](https://code.claude.com/docs/en/troubleshoot-install)。

在 `deploy/worker-sandbox` 下，以下示例用 Codex 走中枢模型通道，需支持 Responses。切换为 `claude` 使用工作机自己的 CLI 登录态。不要把宿主机的个人配置目录挂进容器。

```bash
export NBCO_SERVER=https://nbco.example.com
export NBCO_ENGINE=codex
nbco_cli_worker() {
  docker compose -f docker-compose.yml -f docker-compose.cli.yml "$@"
}
nbco_cli_worker build worker-xiaoma
# 仅首次绑定或主动换机时执行，已绑定的实例沿用旧配置。
nbco_cli_worker run --rm worker-xiaoma bind
nbco_cli_worker run --rm worker-xiaoma doctor
nbco_cli_worker up -d worker-xiaoma
```

`NBCO_SERVER` 和 `NBCO_ENGINE` 用于首次绑定。以后以卷里保存的配置为准。需要更换绑定时先停机，确认原配置和工作区已备份，再补发新码。旧模板使用的 `NBCO_BIND_CODE` 仍可用于首次自动绑定，应避免将码写入 Compose 文件或镜像。

## 数据和权限

- 每个 AI 员工使用独立的账号、配置卷和工作卷。配置卷包含换取的工作机身份，保护好它。不要让两台机器同时使用一份身份。
- 所有引擎均可执行 shell，能访问该工作机账号可读的数据，包括自身身份。模板使用 UID 10001，去掉 Linux capabilities，限制内存和 CPU。按业务需要进一步限制网络出口和工作目录。
- 不要挂载宿主机 SSH 目录、Docker 套接字、统一 API 凭据文件或其他员工的卷。模型凭据由中枢通过现有的统一凭据文件读取。
