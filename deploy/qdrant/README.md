# Qdrant 语义索引

PostgreSQL 保存业务记录。Qdrant 保存可重建的向量索引，systemd 实例只监听回环地址，Compose 只在容器网络中开放索引服务。索引丢失后重新生成会消耗嵌入模型用量。

## 本地 systemd 部署

1. 将 Qdrant 安装到 `/usr/local/bin/qdrant`。仓库 Compose 默认使用 1.18.3，Go 客户端固定 1.19.4。已有集群先核对 [升级顺序和版本兼容性](https://qdrant.tech/documentation/operations/upgrades/)。
2. 按 [部署说明](../README.md#给-systemd-服务提供凭据) 安装 Python 3 启动器，核对统一凭据文件中的 `/nbco/qdrant/api_key`。旧模板升级时应先安排好新启动器，避免重启失败。
3. 首次安装时，从仓库根目录执行以下命令。主机需要 OpenSSL 1.1.1 或更新版本。自签证书仅限本机服务，包含 `127.0.0.1` 和 `localhost`，有效期 730 天。脚本拒绝覆盖已有目录。已有证书可直接使用相符的密钥和证书路径。

```bash
base=/root/nbco/qdrant
install -d -m 0700 "$base/config"
install -m 0600 deploy/qdrant/qdrant.yaml.example "$base/config/config.yaml"
install -m 0600 deploy/qdrant/production.yaml.example "$base/config/production.yaml"
deploy/qdrant/loopback-cert.sh "$base/tls"
install -m 0644 deploy/qdrant/nbco-qdrant.service /etc/systemd/system/
systemctl daemon-reload
systemctl enable --now nbco-qdrant
```

4. 中枢采用以下配置。`tls_ca_file` 指向公开证书或签发 CA 的 PEM 文件，不能填私钥。仅 Qdrant 客户端信任这里指定的证书，仍校验主机名。留空时 HTTPS 使用系统证书库。配置了证书却使用 HTTP，或证书无法读取时，`-check-config` 会失败。配置 `ai.embed_model` 和对应的嵌入服务后重启中枢。

```json
{
  "qdrant": {
    "url": "https://127.0.0.1:6334",
    "api_key": "credential:/nbco/qdrant/api_key",
    "tls_ca_file": "/root/nbco/qdrant/tls/server.pem"
  }
}
```

## Docker Compose

[完整版启动步骤](../../README.md#使用-docker-compose)使用 `docker-compose.qdrant-tls.yml` 和 `loopback-cert.sh 目录 --compose`。该证书只匹配容器网络的 `qdrant` 主机名。设置 `NBCO_QDRANT_TLS_DIR` 为专用目录的绝对路径，目录只存本服务的 `server.pem` 和 `server.key`。中枢挂载 `server.pem`，不需要私钥。若 macOS 自带的 `openssl` 不支持主机名验证，请先将 OpenSSL 3 的 `bin` 目录放到 `PATH` 前面。

重建或换证时先停止中枢和其他索引写入方，等已提交的写入至少经历一个完整的落盘周期。仓库测试镜像的 `flush_interval_sec` 默认为 5 秒。继续用原项目名和 `qdrantdata` 卷。换证请在新目录生成密钥对，更新 `NBCO_QDRANT_TLS_DIR`，重建索引服务和中枢使只读挂载生效。验证之前保留旧目录用于回退。

## 升级旧实例

先部署支持 `tls_ca_file` 的中枢。确认所有共享实例都支持 TLS，备份配置和索引，再安排短暂停机。保留原来的数据、快照路径和集合前缀。将原 `qdrant.yaml` 中的实际配置合入 `config/config.yaml`，核对 `config/production.yaml` 已启用 TLS。启动单元设置 `RUN_MODE=production`，按 [Qdrant 的配置加载顺序](https://github.com/qdrant/qdrant/blob/v1.18.2/src/settings.rs) 读取上述两个文件。仅提供 API 的本机服务关闭静态文件托管。

按顺序停止中枢、替换单元、`systemctl daemon-reload`、`systemctl restart nbco-qdrant`。确认 HTTPS 就绪，再用新配置启动中枢。核对集合、点数与同步状态后，再清理旧环境文件。失败时一起恢复服务端及中枢的原配置。不要将 `6333` 或 `6334` 发布到公网。详见 [Qdrant TLS](https://qdrant.tech/documentation/security/)。

## 验证与换证

```bash
systemctl is-active nbco-qdrant
curl -fsS --cacert /root/nbco/qdrant/tls/server.pem https://127.0.0.1:6333/readyz
curl -fsS http://127.0.0.1:8900/readyz
openssl x509 -in /root/nbco/qdrant/tls/server.pem -noout -enddate -checkend 2592000
```

按实际监听地址检查中枢。健康探针不能验证索引读写，再到运维页检查 Qdrant 可用性、嵌入维度和最近一次同步时间，并检索一条已有记录。`deploy/qdrant/smoke-tls.sh` 在隔离的 Docker 容器里测试 TLS、重启读取、gRPC 读写和服务日志。

最后一条命令在剩余有效期不足 30 天时返回非零。到期前在新目录生成下一对证书。把新旧公开证书合并成一个 PEM 文件，更新所有中枢的 `tls_ca_file` 并重启。把 `production.yaml` 的证书和私钥路径切到新目录，重启 Qdrant，使用新证书复查上述项目。确认所有客户端正常后，将中枢信任文件替换为新证书、重启并复查，最后清理旧密钥。
