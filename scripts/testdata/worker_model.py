"""Fixed tool responses for the private smoke-test network. No request data is executed."""

import json
import os
from http.server import BaseHTTPRequestHandler, HTTPServer


class Model(BaseHTTPRequestHandler):
    def do_POST(self):
        if self.path == "/v1/embeddings":
            inputs = json.loads(self.rfile.read(int(self.headers["Content-Length"])))["input"]
            count = 1 if isinstance(inputs, str) else len(inputs)
            self.send_json({"data": [{"index": i, "embedding": [0.6, 0.8]} for i in range(count)]})
            return
        native = os.getenv("WORKER_API") == "responses"
        if self.path != ("/v1/responses" if native else "/v1/chat/completions"):
            self.send_error(404)
            return
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        tools = {(entry if native else entry["function"])["name"] for entry in request.get("tools", [])}
        if tools == {"report_worker_assessment"}:
            name = "report_worker_assessment"
            args = {"status": "pass", "signature": "acceptance_satisfied", "reason": "已生成样稿"}
        elif {"run_command", "task_done"} <= tools:
            if native:
                finished = any(row.get("type") == "function_call_output" and row["call_id"] == "test-run_command"
                               for row in request["input"])
            else:
                finished = any(row.get("role") == "tool" for row in request["messages"])
            if finished:
                name = "task_done"
                args = {"summary": "已交付样稿", "structured_result": {
                    "knowledge": [], "entities": [], "rules": [], "skills": [], "questions": [],
                }}
            else:
                name = "run_command"
                args = {"command": "cat .nbco-task/current/attachments/* > .nbco-task/current/artifacts/report.txt"}
        else:
            # Leave notification phrasing unavailable to exercise the persisted fallback.
            self.send_json({"error": {"message": "Notification fallback test", "type": "fixture_error"}}, 400)
            return
        fn = {"name": name, "arguments": json.dumps(args)}
        if native:
            call = {"call_id": "test-" + name, "type": "function_call", **fn}
            reply = {"status": "completed", "output": [call]}
        else:
            call = {"id": "test-" + name, "type": "function", "function": fn}
            message = {"role": "assistant", "tool_calls": [call]}
            reply = {"choices": [{"message": message, "finish_reason": "tool_calls"}]}
        reply["usage"] = {"input_tokens": 8, "output_tokens": 4} if native else {"prompt_tokens": 8, "completion_tokens": 4}
        self.send_json(reply)

    def send_json(self, reply, status=200):
        body = json.dumps(reply).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


if __name__ == "__main__":
    HTTPServer(("0.0.0.0", 8000), Model).serve_forever()
