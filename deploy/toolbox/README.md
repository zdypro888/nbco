# 隔离浏览器与代码运行环境

中枢默认提供公开检索及静态网页读取。为中枢启用本目录的运行环境后，可增加动态网页阅读、经确认的交互、一次性编程和可复用的隔离脚本。每个调用启动一个无网络、无宿主挂载的 Linux 容器。缺少运行环境时，相关工具不会注册，已有检索和工作机功能仍可用。

## 安装

在中枢服务账号能够使用本机 Podman 或 Docker 的主机上，从仓库根目录构建。镜像构建阶段需要联网，任务运行时不下载软件包。使用 Docker 时把下面的 `podman` 改为 `docker`。

```sh
podman build -t localhost/nbco-toolbox:1 deploy/toolbox
podman image inspect --format '{{.Id}}' localhost/nbco-toolbox:1
NBCO_TEST_TOOLBOX=podman go test -count=1 ./toolbox
```

在 `nbco.json` 添加以下同级字段。生产上可将 `image` 换成检查所得的完整镜像 ID。容器执行权限很高，只授予可信的中枢服务账号。现有 Compose 部署不自动启用，请勿将宿主机容器套接字挂入中枢、工作机或执行容器。

```json
{
  "toolbox": {
    "runtime": "podman",
    "image": "localhost/nbco-toolbox:1"
  }
}
```

1. 在服务账户下执行 `nbco -config nbco.json -check-config` 检查字段格式。实际镜像检查在服务启动时运行。
2. 重启后查找日志“隔离运行环境已就绪”，核对镜像 ID。启动自检失败会记录原因，禁止自动拉取镜像或改用宿主 Shell。更换镜像后需要重启服务。
3. 在已授权的私聊中询问“能否读取动态网页、运行 Python”，再让助手计算并校验一个小例子。用本人文件库验证输出。对需要复用的脚本，先核对并测试，按测试返回的版本确认启用。
4. 关闭时，先停用隔离脚本，再移除 `toolbox` 配置并重启。旧版回退和数据库说明见[升级指南](../../docs/upgrade.md)。

## 检索与浏览器

- `search_web` 单次向指定的一个来源发送公开查询。`web` 使用 [Mwmbl](https://developer.mwmbl.org/)，`bing` 使用必应 RSS，`news` 使用 Google 新闻 RSS，`wiki` 使用 [MediaWiki](https://www.mediawiki.org/wiki/API:Search)，`papers` 使用 [Crossref](https://www.crossref.org/documentation/retrieve-metadata/rest-api/)。来源可能限流、要求验证或只收录旧资料。可改换关键词和来源，核对独立原文的时间与版本。不要把内部数据、个人信息、口令或令牌发给搜索引擎。
- `fetch_url` 读取 2 MiB 以内的公开文本。`browse_web` 提供正文、可见控件、选择器和公开表单信息。可用 `offset` 和 `control_offset` 继续查看。动态内容可指定 `wait_for`。渲染结果和下载文件都只作为数据使用。
- Chromium 断网运行。中枢逐个审核文档、跳转和子资源的公网 HTTP(S) 标准端口请求，限制请求数及总字节，不透传浏览器的认证头与 Cookie。仅允许读取的操作会阻止 POST。内置 Worker 通过工作机身份和当前任务领取凭证调用只读查询。
- `browser_action` 需有 `manage_worker` 并在支持审批的私聊中核对最终参数。最多 12 步。填写、选择和提交仅允许同源 HTTPS 请求。POST 需显式声明 `submit.url`、`content_type` 和准确的 `body`，仅允许一次完全匹配的 JSON 或 URL 编码表单。无回执时先人工核实，避免重复提交。每次调用重新打开页面，不保留上次输入状态。
- 不提供账号登录、持久 Cookie、文件上传、支付或验证码处理。依赖第三方脚本、鉴权、动态令牌或复杂跨站请求的页面可能无法完成操作。需要业务系统授权时应使用接入该系统的受控工具或专用工作机。

## 代码与文件

`run_code` 接受 `use_toolbox` 或原有的 `manage_worker`。个人隔离脚本需要 `use_toolbox`，团队隔离脚本使用发布时指定的权限，默认为 `manage_worker`。群聊不提供上述能力。程序使用 Python 3、Node.js ES 模块或 `/bin/sh`。两项并发，每项限制 1 个 CPU、768 MiB 内存和 128 个进程，程序主体最多运行 25 秒。容器根文件系统只读，工作区为独立的 128 MiB 临时盘。运行身份为 10001，移除 Linux 权能，要求启用 seccomp 和禁止提升权限。容器共享主机内核，运行高风险或跨信任域任务时应使用独立环境。

- `files.json` 是由 `id`、`name`、`path` 组成的数组。仅备入有权读取且内容哈希与记录吻合的文件。保存的工具从 `args.json` 读取调用参数。输入总量不超过 8 MiB，最多 8 个文件。
- `packages` 为本次 Python 运行按需安装 `openpyxl`、`xlsxwriter`、`pypdf`、`python-docx`、`pillow`、`beautifulsoup4`。离线安装只使用镜像内的 wheel。没有通用网络安装接口。
- 文件写入 `output/` 根目录。只接收普通文件，最多 8 个、合计 8 MiB。成功后工具结果在 `artifacts` 返回 `file_id`、名称和字节数。可将 ID 传给后续任务或读取程序，用户从工作中心的文件库下载。测试和失败运行不保存产物。
- 持久项目、额外软件包、源代码仓库和长构建使用具备相应条件的工作机。隔离脚本的测试记录绑定镜像 ID，更新后需重新测试和确认。

## 回归

以下命令需要安装匹配架构的镜像。工具集成测试会清空测试库的多张表，`NBCO_TEST_PG_DSN` 必须指向独立、可销毁的本地测试库。正式数据库禁止用于测试。常规 CI 使用本地模拟模型和网页。

```sh
NBCO_TEST_TOOLBOX=podman go test -p 1 -count=1 ./toolbox ./tools -run '^TestLive'
```

单独核对实际公网出口时使用下列命令。它仅执行公开关键词和公开文档读取，无需数据库或模型密钥。自定义镜像可通过 `NBCO_TEST_TOOLBOX_IMAGE` 指定。

```sh
NBCO_TEST_TOOLBOX=podman NBCO_TEST_PUBLIC_SEARCH=1 go test -count=1 ./tools \
  -run '^Test(PublicSearchLive|LivePublicBrowser|PublicSearchReadChineseSource)$'
```
