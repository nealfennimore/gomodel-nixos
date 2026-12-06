import json
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer


class Handler(BaseHTTPRequestHandler):
    def send_json(self, data, status=200):
        body = json.dumps(data).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def read_body(self):
        # Go sends a body of unknown length chunked, without Content-Length.
        if "chunked" in self.headers.get("Transfer-Encoding", "").lower():
            body = b""
            while True:
                size = int(self.rfile.readline().split(b";")[0].strip(), 16)
                if size == 0:
                    while self.rfile.readline() not in (b"\r\n", b"\n", b""):
                        pass
                    return body
                body += self.rfile.read(size)
                self.rfile.readline()
        length = int(self.headers.get("Content-Length", 0))
        return self.rfile.read(length)

    def read_json(self):
        return json.loads(self.read_body() or b"{}")

    def do_GET(self):
        if self.path == "/test/state":
            return self.send_json({"kev_calls": self.server.kev_calls})
        if self.path == "/v1/models":
            models = ["mock-model", "mock-alt", "mock-kev"]
            return self.send_json({
                "object": "list",
                "data": [
                    {"id": model, "object": "model", "created": 0, "owned_by": "mock"}
                    for model in models
                ],
            })
        self.send_json({"error": "unknown path"}, 404)

    def do_PUT(self):
        if self.path != "/test/state":
            return self.send_json({"error": "unknown path"}, 404)
        data = self.read_json()
        if "kev_probability" in data:
            self.server.kev_probability = data["kev_probability"]
        if "rate_limited_model" in data:
            self.server.rate_limited_model = data["rate_limited_model"]
        self.send_json({})

    def do_POST(self):
        req = self.read_json()
        if self.path == "/v1/systemone":
            self.server.kev_calls.append(req.get("model"))
            if req.get("model") != "mock-kev" or not req.get("questions"):
                sys.stderr.write("invalid decision request: %s\n" % json.dumps(req))
                return self.send_json({"error": "invalid decision request"}, 400)
            if self.server.kev_probability is None:
                return self.send_json({"model": "mock-kev", "answers": {}})
            return self.send_json({
                "model": "mock-kev",
                "answers": {
                    name: {"type": "noul", "noul": self.server.kev_probability}
                    for name in req["questions"]
                },
                "usage": {"input_tokens": 5, "output_tokens": 1},
            })

        if self.path != "/v1/chat/completions":
            return self.send_json({"error": "unknown path"}, 404)
        sys.stderr.write("auth=%s\n" % self.headers.get("Authorization"))
        if req.get("model") == self.server.rate_limited_model:
            return self.send_json({
                "error": {"message": "test rate limit", "type": "rate_limit_error"}
            }, 429)
        self.send_json({
            "id": "chatcmpl-mock",
            "object": "chat.completion",
            "created": 0,
            "model": req.get("model"),
            "choices": [{
                "index": 0,
                "message": {"role": "assistant", "content": "hello from mock"},
                "finish_reason": "stop",
            }],
            "usage": {"prompt_tokens": 1, "completion_tokens": 3, "total_tokens": 4},
        })


server = HTTPServer(("127.0.0.1", int(sys.argv[1])), Handler)
server.kev_calls = []
server.kev_probability = 0.05
server.rate_limited_model = None
server.serve_forever()
