# Qdrant 语义索引

PostgreSQL 保存业务记录。Qdrant 保存可重建的向量索引，服务只监听回环地址。索引丢失后重新生成会消耗嵌入模型用量。

## 本地 systemd 部署

1. 将 Qdrant 安装到 `/usr/local/bin/qdrant`。仓库 Compose 默认使用 1.18.3，Go 客户端固定 1.19.4。已有集群先核对 [升级顺序和版本兼容性](https://qdrant.tech/documentation/operations/upgrades/)。
2. 按 [部署说明](../README.md#给-systemd-服务提供凭据) 安装 Python 3 启动器，核对统一凭据文件中的 `/nbco/qdrant/api_key`。旧模板升级时应先安排好新启动器，避免重启失败。
3. 首次安装可从仓库根目录执行下列命令。已有配置请保留实际数据和快照路径，只合并必要设置。

```bash
install -D -m 0644 deploy/qdrant/qdrant.yaml.example /root/nbco/qdrant/qdrant.yaml
install -m 0644 deploy/qdrant/nbco-qdrant.service /etc/systemd/system/
systemctl daemon-reload
systemctl enable --now nbco-qdrant
```

4. 已经在运行的服务需要显式执行 `systemctl restart nbco-qdrant` 才会加载新单元。配置中枢 `qdrant.url` 为 `http://127.0.0.1:6334`，`qdrant.api_key` 为 `credential:/nbco/qdrant/api_key`。同时配置 `ai.embed_model` 和相应的嵌入服务，然后重启中枢。

## 验证

```bash
systemctl is-active nbco-qdrant
curl -fsS http://127.0.0.1:6333/healthz
curl -fsS http://127.0.0.1:8900/readyz
```

健康探针不能验证索引写入。再到中枢运维页检查 Qdrant 可用性、嵌入维度和最近一次同步时间，并检索一条测试记录。不要将 `6333` 或 `6334` 端口发布到公网。
