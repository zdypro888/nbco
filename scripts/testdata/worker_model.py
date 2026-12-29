"""Fixed tool responses for the private smoke-test network. No request data is executed."""

import json
from http.server import BaseHTTPRequestHandler, HTTPServer


class Model(BaseHTTPRequestHandler):
    def do_POST(self):
        if self.path != "/v1/chat/completions":
            self.send_error(404)
            return
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        tools = {entry["function"]["name"] for entry in request.get("tools", [])}
        if tools == {"report_worker_assessment"}:
            name = "report_worker_assessment"
            args = {"status": "pass", "signature": "acceptance_satisfied", "reason": "已生成样稿"}
        elif {"run_command", "task_done"} <= tools:
            if any(row.get("role") == "tool" for row in request["messages"]):
                name = "task_done"
                args = {"summary": "已交付样稿", "structured_result": {
                    "knowledge": [], "entities": [], "rules": [], "skills": [], "questions": [],
                }}
            else:
                name = "run_command"
                args = {"command": "cat .nbco-task/current/attachments/* > .nbco-task/current/artifacts/report.txt"}
        else:
            # Leave notification phrasing unavailable to exercise the persisted fallback.
            self.send_error(400)
            return
        call = {"id": "test-" + name, "type": "function", "function": {
            "name": name, "arguments": json.dumps(args),
        }}
        message = {"role": "assistant", "tool_calls": [call]}
        body = json.dumps({"choices": [{"message": message, "finish_reason": "tool_calls"}]}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


if __name__ == "__main__":
    HTTPServer(("0.0.0.0", 8000), Model).serve_forever()
