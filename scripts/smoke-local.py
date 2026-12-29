#!/usr/bin/env python3
"""Build and exercise an isolated install, then remove only that project."""

import argparse
import hashlib
import http.client
import json
import os
import secrets
import subprocess
import tempfile
import time
from datetime import datetime, timedelta, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]


def require(condition, problem):
    if not condition:
        raise RuntimeError(problem)


class Client:
    def __init__(self, endpoint):
        self.endpoint = endpoint
        self.token = ""

    def request(self, path, data=None, content_type="application/json"):
        headers = {}
        if self.token:
            headers["Authorization"] = "Bearer " + self.token
        if data is not None:
            headers["Idempotency-Key"] = secrets.token_hex(16)
            headers["Content-Type"] = content_type
            if not isinstance(data, bytes):
                data = json.dumps(data).encode()
        connection = http.client.HTTPConnection(self.endpoint, timeout=12)
        try:
            connection.request("GET" if data is None else "POST", path, data, headers)
            response = connection.getresponse()
            require(response.status == 200, f"{path} returned HTTP {response.status}")
            if path.partition("?")[0] == "/api/task-board" or path.endswith("/dispatch"):
                require(response.getheader("Cache-Control") == "no-store", "Task state must be re-read after dispatch")
            body = response.read()
            if response.getheader("Content-Type", "").startswith("application/json"):
                return json.loads(body)
            return body
        finally:
            connection.close()

    def register(self, name, invite=""):
        candidate = secrets.token_hex(24)
        data = {"name": name, "access_token": candidate}
        if invite:
            data["code"] = invite
        result = self.request("/api/join" if invite else "/api/bootstrap", data)
        self.token = candidate
        return result["user"]["id"]

    def tool(self, name, /, **args):
        result = self.request("/api/tools/" + name, args)
        require(result["status"] == "succeeded", f"{name} failed ({result.get('error_type')})")
        return result.get("data", {})

    def upload(self, content):
        boundary = secrets.token_hex(12)
        body = (
            f'--{boundary}\r\nContent-Disposition: form-data; name="purpose"\r\n\r\ntask_delivery\r\n'
            f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="draft.txt"\r\n'
            'Content-Type: text/plain\r\n\r\n'
        ).encode() + content + f"\r\n--{boundary}--\r\n".encode()
        result = self.request("/api/files", body, "multipart/form-data; boundary=" + boundary)
        return result["file"]["id"]


def exercise_sandbox(compose, admin, owner, worker_api):
    service = "worker-xiaoma"
    services = json.loads(compose("--profile", "sandbox", "config", "--format", "json", capture=True))["services"]
    networks = set(services[service]["networks"])
    require(networks & set(services["nbco"]["networks"]) and networks.isdisjoint(services["postgres"]["networks"]),
            "The sandbox must share a network with the hub only")
    # Only seed the invitation in this run's empty test database. Creating a
    # Worker via the public assistant requires an explicit human approval.
    code = "wbc_" + secrets.token_hex(12)
    digest = hashlib.sha256(code.encode()).hexdigest()
    compose("exec", "-T", "postgres", "psql", "-U", "nbco", "-v", "ON_ERROR_STOP=1", "-c", f"""
        WITH new_worker AS (
            INSERT INTO users (name, is_worker, owner_id)
            VALUES ('样稿助手', true, {int(owner)}) RETURNING id
        )
        INSERT INTO worker_bind_codes (code_hash, worker_id, created_by, expires_at)
        SELECT '{digest}', id, {int(owner)}, now() + interval '5 minutes' FROM new_worker
    """)
    compose("run", "--rm", "--no-deps", "-T", "-e", "NBCO_SERVER=http://nbco:8900",
            service, "bind", stdin=code + "\n")
    result = compose("run", "--rm", "--no-deps", "-T", service, "doctor", capture=True)
    require(all(f"{role}_runtime: central (smoke via {worker_api})" in result for role in ("model", "review"))
            and "doctor: ok" in result,
            "Worker cannot use the test model via the hub")

    def wait_online(expected):
        deadline = time.monotonic() + 20
        while time.monotonic() < deadline:
            rows = admin.request("/api/admin/workers")["workers"]
            if len(rows) == 1 and rows[0]["online"] is expected:
                return rows[0]["id"]
            time.sleep(0.25)
        raise RuntimeError(f"Timed out waiting for Worker online={expected}")

    compose("up", "-d", "--no-build", service)
    worker = wait_online(True)
    compose("exec", "-T", service, "sh", "-ec", """
        test "$(id -u)" = 10001
        test -w "$HOME/.config/nbco"
        test -w "$HOME/nbco-work"
        test ! -e "$HOME/.config/credentials"
        test -z "${NBCO_BIND_CODE:-}"
        touch "$HOME/nbco-work/smoke-marker"
    """)
    compose("stop", service)
    require(wait_online(False) == worker, "Lost worker identity after shutdown")
    content = b"Smoke test input " + secrets.token_hex(8).encode() + b"\n"
    file_id = admin.upload(content)
    queued = admin.request("/api/admin/workflows/start", {
        "name": "material_intake",
        "args": {"instruction": "整理成报告", "file_ids": [file_id], "worker_id": worker},
    })
    require(queued["status"] == "accepted", "Worker task not queued")
    task = queued["data"]["task_id"]

    def job():
        page = admin.request(f"/api/task-board?view=jobs&q=%23{task}")
        return next(row for row in page["items"] if row["id"] == str(task))

    def control(action):
        current = job()
        require(action in current.get("actions", []), f"Missing dispatch control {action}")
        admin.request(f"/api/tasks/{task}/dispatch", {"version": current["version"], "action": action})

    control("pause")
    compose("up", "-d", "--no-build", "--force-recreate", service)
    require(wait_online(True) == worker, "Worker changed identity after recreation")
    compose("exec", "-T", service, "test", "-f", "/home/worker/nbco-work/smoke-marker")
    print("工作机绑定、通道检查、下线、容器重建和原身份重连通过", flush=True)

    require(job()["actions"] == ["resume"], "Paused task was claimed on reconnect")
    control("resume")
    print("聊天任务面板暂停派发、工作机重连与原队列恢复通过", flush=True)
    deadline = time.monotonic() + 40

    def review_messages():
        return [row for row in admin.request("/api/inbox")["messages"]
                if row.get("task_id") == task and "任务提交待验收" in row["text"]]

    while time.monotonic() < deadline:
        pending = admin.request("/api/task-board?filter=review")["tasks"]
        reviews = review_messages()
        if reviews and any(row["id"] == task and row["status"] == "done" for row in pending):
            require(len(reviews) == 1 and not reviews[0].get("superseded"), "Expected one current review")
            review = job()
            require(review["open"] == "review" and not review.get("actions"), "Review must not replay the execution")
            activity = admin.request(f"/api/tasks/{task}/activity")
            outputs = [row for row in activity["files"] if row["output"]]
            require(len(outputs) == 1 and admin.request(f"/api/files/{outputs[0]['id']}") == content,
                    "Worker delivered a different file")
            snapshot = admin.request("/api/admin/workers?activity=1")
            row = snapshot["workers"][0]
            require(snapshot["model_routes"]["builtin"]["wire_api"] == worker_api
                    and row["id"] == worker and row["recently_active"] and not row.get("requires_upgrade")
                    and row["capability"]["Metadata"]["worker_version"]
                    and row["activity"].get("last_model") == "smoke"
                    and not row["activity"]["queued"] and not row["activity"]["claimed"],
                    "Worker activity does not reflect the completed delivery")
            print(f"工作机 {worker_api} 执行、独立验收、客户端版本与中枢用量核对通过", flush=True)
            admin.tool("accept_task", task_id=task, expected_revision=activity["revision"], comment="核对通过")
            require(any(row["id"] == reviews[0]["id"] and row.get("superseded") for row in review_messages()),
                    "Completed review is still actionable")
            print("重连后交付、文件逐字节比对、模型异常时通知降级和验收状态更新通过", flush=True)
            return
        time.sleep(0.5)
    raise RuntimeError("Timed out waiting for Worker delivery or the review notification")


def check_index(compose, admin):
    index = admin.request("/api/admin/ops")["semantic_index"]
    require(index.get("configured") and index.get("available"), "Qdrant TLS health check failed")
    logs = compose("logs", "--no-color", "nbco", "qdrant", capture=True)
    require("API key is being used without TLS" not in logs, "Qdrant key sent without TLS")
    require("TLS enabled for gRPC" in logs, "Expected gRPC TLS in Qdrant logs")
    issues = (" WARN ", " ERROR ", "level=WARN", "level=ERROR", "panic:")
    require(not any(tag in logs for tag in issues), "Unexpected NBCO or Qdrant warning at startup")


def stored_points(compose, cert):
    # Test-only loopback mapping. Verify the same DNS name the hub uses.
    address = compose("port", "qdrant", "6333", capture=True)
    require(address.startswith("127.0.0.1:"), "Unexpected Qdrant test port")

    def api(path, *args):
        raw = subprocess.check_output([
            "curl", "--noproxy", "*", "-fsS", "--max-time", "8", "--cacert", str(cert),
            "--connect-to", "qdrant:6333:" + address, "-H", "api-key: offline-vector-fixture",
            "-H", "Content-Type: application/json", *args, "https://qdrant:6333/collections" + path,
        ])
        return json.loads(raw)["result"]

    points = {}
    for item in api("")["collections"]:
        name = item["name"]
        result = api(f"/{name}/points/scroll", "-d", '{"limit":512,"with_payload":true,"with_vector":true}')
        require(not result.get("next_page_offset"), "Unexpectedly large test collection")
        for row in result["points"]:
            points[(name, row["id"])] = row
    require(points, "Expected points indexed by NBCO")
    return points


def exercise(compose, worker_api, cert):
    def endpoint():
        address = compose("port", "nbco", "8900", capture=True)
        require(address.startswith("127.0.0.1:"), "Expected a private Docker port")
        return address

    admin = Client(endpoint())
    member = Client(admin.endpoint)
    require(admin.request("/api/bootstrap")["required"], "Expected an empty database")
    require(b"app.js" in admin.request("/"), "Missing Web entry point")
    for module in ("chat", "workspace"):
        for suffix in ("js", "css"):
            asset = admin.request(f"/ui/ihtml-{module}.{suffix}")
            require(len(asset) > 1024 and b"<!doctype html" not in asset[:256].lower(), "Missing ihtml asset")
    owner = admin.register("负责人")
    if cert:
        check_index(compose, admin)
    downloads = admin.request("/api/admin/workers?downloads=1")["downloads"]
    expected = {
        f"nbco-worker-{system}-{arch}" + (".exe" if system == "windows" else "")
        for system in ("darwin", "linux", "windows") for arch in ("amd64", "arm64")
    } if worker_api else set()
    require(set(downloads) == expected, "Unexpected Worker downloads")
    for filename in downloads:
        url = "/downloads/worker/" + filename
        digest = hashlib.sha256(admin.request(url)).hexdigest()
        require(admin.request(url + ".sha256").decode().split() == [digest, filename],
                f"Checksum mismatch for {filename}")
    if worker_api:
        print("六种工作机客户端实际下载和 SHA-256 校验通过", flush=True)
    invitation = admin.tool("invite_employee", name="成员", role="设计师")
    uid = member.register("成员", invitation["invite_code"])
    project = admin.tool("create_project", name="试用项目")
    task = admin.tool("assign_task", project_id=project["project_id"], title="交付样稿",
                      description="提供可供审阅的文字稿", assignee_id=uid, acceptance="附样稿文件")
    task_id = task["task_id"]
    started = member.tool("update_my_task_status", task_id=task_id, status="in_progress",
                          expected_revision=task["revision"])
    content = "第一版样稿\n".encode()
    file_id = member.upload(content)
    delivery = member.tool("update_my_task_status", task_id=task_id, status="done",
                           expected_revision=started["revision"], note="请验收", file_ids=[file_id])
    print("Web 注册、邀请、任务派发和带附件交付通过", flush=True)

    # The published port can change when Docker replaces a container.
    recreate = ("up", "--no-build", "--force-recreate", "--wait", "--wait-timeout", "120", "-d")
    if cert:
        compose("stop", "nbco")
        # Let Qdrant complete a default five-second flush after the last writer stops.
        time.sleep(6)
        before = stored_points(compose, cert)
        compose(*recreate, "postgres", "model", "qdrant")
        require(stored_points(compose, cert) == before, "Vector data changed before the hub reconnected")
        print(f"中枢重启前复查 {len(before)} 条已保存向量及关联数据，全部一致", flush=True)
        compose(*recreate, "--no-deps", "nbco")
    else:
        compose(*recreate)
    admin.endpoint = member.endpoint = endpoint()
    if cert:
        check_index(compose, admin)
        print("Qdrant TLS 与中枢 gRPC 连接在容器重建前后均通过", flush=True)
    require(not admin.request("/api/bootstrap")["required"], "Lost team after recreation")
    require(admin.request(f"/api/files/{file_id}") == content, "File changed after recreation")
    admin.tool("accept_task", task_id=task_id, expected_revision=delivery["revision"], comment="通过")
    history = member.request("/api/task-board?filter=history")["tasks"]
    require(any(row["id"] == task_id and row["status"] == "accepted" for row in history),
            "Missing accepted task")
    print("容器重建后，已有账号、附件、验收和归档通过", flush=True)

    message = "验收后复盘"
    known = member.request("/api/inbox?count=1")["unread"]
    when = datetime.now(timezone.utc) + timedelta(seconds=2)
    member.tool("schedule_once", at=when.isoformat(), message=message)
    deadline = time.monotonic() + 15
    while time.monotonic() < deadline:
        update = member.request(f"/api/inbox?count=1&known={known}")
        require(update.get("watch"), "Expected a live unread counter")
        known = update["unread"]
        if any(message in row["text"] for row in member.request("/api/inbox")["messages"]):
            print("单次提醒送达站内通知，前台未读数同步更新", flush=True)
            if worker_api:
                exercise_sandbox(compose, admin, owner, worker_api)
            return
    raise RuntimeError("Timed out waiting for the scheduled reminder")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--workers", action="store_true", help="verify all Worker releases and a sandbox delivery")
    parser.add_argument("--worker-api", choices=("responses", "chat_completions"), default="responses",
                        help="model protocol to exercise with --workers (default: responses)")
    parser.add_argument("--qdrant-tls", action="store_true", help="test full Compose using the Worker fixture for embeddings")
    options = parser.parse_args()
    if options.qdrant_tls and not options.workers:
        parser.error("--qdrant-tls requires --workers for the local embedding service")
    # No host credential file, existing instance, named user volume or fixed port.
    project = "nbco-smoke-" + secrets.token_hex(8)
    with tempfile.TemporaryDirectory(prefix=project) as work:
        config = json.loads((ROOT / "nbco.local.json.example").read_text(encoding="utf-8"))
        model_url = "http://model:8000/v1" if options.workers else "http://127.0.0.1:1/v1"
        config["ai"].update(model="smoke", base_url=model_url, timeout_ms=3000)
        if options.workers:
            config["ai"]["openai_api"] = options.worker_api
        env = os.environ.copy()
        cert = None
        if options.qdrant_tls:
            tls_dir = str(Path(work) / "tls")
            subprocess.run([ROOT / "deploy/qdrant/loopback-cert.sh", tls_dir, "--compose"], check=True)
            cert = Path(tls_dir) / "server.pem"
            env.update(NBCO_QDRANT_TLS_DIR=tls_dir, QDRANT_API_KEY="offline-vector-fixture")
            config["ai"]["embed_model"] = "smoke-embed"
            config["qdrant"] = {"url": "https://qdrant:6334", "api_key": "credential:/nbco/qdrant/api_key",
                                "tls_ca_file": "/etc/nbco/qdrant.pem"}
        config["daily_summary_hour"] = -1
        path = Path(work) / "local.json"
        path.write_text(json.dumps(config), encoding="utf-8")
        model = ""
        if options.workers:
            model = f"""
  model:
    image: {project}-worker-xiaoma
    pull_policy: never
    init: true
    entrypoint: ["python3", "/worker_model.py"]
    environment:
      WORKER_API: {options.worker_api}
    volumes:
      - ./scripts/testdata/worker_model.py:/worker_model.py:ro
  worker-xiaoma:
    environment:
      NBCO_SERVER: http://nbco:8900"""
        if options.qdrant_tls:
            model += """
  qdrant:
    ports: ["127.0.0.1:0:6333"]"""
        override = """
services:%s
  nbco:
    ports: !override ["127.0.0.1:0:8900"]
    volumes:
      - type: bind
        source: %s
        target: /etc/nbco/nbco.json
        read_only: true
    configs:
      - source: fixture
        target: /root/.config/credentials
configs:
  fixture:
    content: '{"nbco":{"ai":{"api_key":"offline-fixture"},"qdrant":{"api_key":"offline-vector-fixture"}}}'
""" % (model, json.dumps(str(path)))

        # Bind consumes stdin for the one-time code. Keep the same service
        # graph on every invocation, including the local model during bind.
        overlay = Path(work) / "compose.yml"
        overlay.write_text(override, encoding="utf-8")

        def compose(*args, capture=False, stdin=None):
            command = ["docker", "compose", "-p", project]
            if options.qdrant_tls:
                command.extend(["-f", "docker-compose.yml", "-f", "docker-compose.qdrant-tls.yml"])
            else:
                command.extend(["-f", "docker-compose.local.yml"])
            if options.workers:
                command.extend(["-f", "docker-compose.workers.yml", "-f", "docker-compose.sandbox.yml"])
            command.extend(["-f", str(overlay), *args])
            result = subprocess.run(command, cwd=ROOT, env=env, input=stdin, text=True, check=True,
                                    stdout=subprocess.PIPE if capture else None,
                                    stderr=subprocess.STDOUT if args[0] == "logs" else None)
            if capture:
                return result.stdout.strip()

        compose("config", "--quiet")
        try:
            if options.workers:
                compose("build", "worker-xiaoma")
            compose("build", "nbco")
            compose("run", "--no-deps", "--rm", "nbco", "-config", "/etc/nbco/nbco.json", "-check-config")
            compose("up", "--no-build", "--wait", "--wait-timeout", "120", "-d")
            exercise(compose, options.worker_api if options.workers else None, cert)
        finally:
            compose("--profile", "sandbox", "down", "--volumes", "--rmi", "local")


if __name__ == "__main__":
    main()
