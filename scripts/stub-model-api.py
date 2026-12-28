#!/usr/bin/env python3
"""A stand-in for the Anthropic Messages API, for smoke runs with no Claude sign-in.

Usage: scripts/stub-model-api.py ADDRESS PORT LOG

Claude Code reaches it through a container home (or any $HOME) whose
.claude/settings.json holds

    {"apiKeyHelper": "echo sk-ant-stub",
     "env": {"ANTHROPIC_BASE_URL": "http://ADDRESS:PORT",
             "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1"}}

and whose .claude.json has "hasCompletedOnboarding": true. In a container
ADDRESS must be one of this machine's addresses that the engine's bridge
network reaches: not 127.0.0.1, and on a rootless Docker not 172.17.0.1, which
is the daemon's own bridge inside its namespace. docs/notes/container-engines.md
has a worked setup.

POST /v1/messages, streamed or not, gets one text block:

- a turn whose last user text asks to "Repeat your previous reply" gets the
  last assistant text in the request's own messages, or NO-HISTORY when there
  is none, so smoke.sh's SMOKE_RESUME check passes only when the resumed CLI
  sent its earlier turn back;
- any other turn gets "OK", what smoke.sh's basic case asks for.

POST /v1/messages/count_tokens gets a count; any other path a 404. Each
request is appended to LOG as one JSON line (path, model, message and tool
counts, the last user text and the reply). Python 3 standard library only.
"""
import json
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

if len(sys.argv) != 4:
    sys.exit(__doc__.split("\n\n", 2)[1])
ADDRESS, PORT, LOG = sys.argv[1], int(sys.argv[2]), sys.argv[3]
LOCK = threading.Lock()
COUNTER = [0]
NOT_FOUND = {"type": "error", "error": {"type": "not_found_error", "message": "stub model API"}}


def texts(content):
    """The text blocks of a message's content, without Claude Code's system reminders."""
    if isinstance(content, str):
        return [content]
    out = []
    for block in content or []:
        if isinstance(block, dict) and block.get("type") == "text":
            text = block.get("text") or ""
            if not text.lstrip().startswith("<system-reminder>"):
                out.append(text)
    return out


def answer(body):
    """The reply to a Messages request, and the last user text it answers."""
    msgs = body.get("messages") or []
    last_user = ""
    for m in reversed(msgs):
        if m.get("role") == "user" and texts(m.get("content")):
            last_user = "\n".join(texts(m.get("content")))
            break
    if "Repeat your previous reply" in last_user:
        for m in reversed(msgs):
            if m.get("role") == "assistant":
                text = "\n".join(texts(m.get("content"))).strip()
                if text:
                    return text, last_user
        return "NO-HISTORY", last_user
    return "OK", last_user


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def record(self, entry):
        entry.update(at=time.strftime("%H:%M:%S"), method=self.command, path=self.path)
        with LOCK, open(LOG, "a") as f:
            f.write(json.dumps(entry) + "\n")

    def send_json(self, code, obj):
        raw = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("content-type", "application/json")
        self.send_header("content-length", str(len(raw)))
        self.send_header("connection", "close")
        self.end_headers()
        self.wfile.write(raw)
        self.close_connection = True

    def do_GET(self):
        self.record({})
        self.send_json(404, NOT_FOUND)

    def do_POST(self):
        length = int(self.headers.get("content-length") or 0)
        try:
            body = json.loads(self.rfile.read(length) or b"{}")
        except ValueError:
            body = {}
        path = self.path.split("?", 1)[0]
        if path == "/v1/messages/count_tokens":
            self.record({"count_tokens": True})
            self.send_json(200, {"input_tokens": 10})
            return
        if path != "/v1/messages":
            self.record({})
            self.send_json(404, NOT_FOUND)
            return
        text, last_user = answer(body)
        with LOCK:
            COUNTER[0] += 1
            msg_id = "msg_stub%04d" % COUNTER[0]
        model = body.get("model") or "stub"
        self.record({"model": model, "stream": bool(body.get("stream")),
                     "messages": len(body.get("messages") or []), "tools": len(body.get("tools") or []),
                     "last_user": last_user[:200], "reply": text[:200]})
        usage = {"input_tokens": 10, "output_tokens": 1,
                 "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0}
        message = {"id": msg_id, "type": "message", "role": "assistant", "model": model, "content": [],
                   "stop_reason": None, "stop_sequence": None, "usage": usage}
        if not body.get("stream"):
            message.update(content=[{"type": "text", "text": text}], stop_reason="end_turn")
            self.send_json(200, message)
            return
        events = [
            ("message_start", {"type": "message_start", "message": message}),
            ("content_block_start", {"type": "content_block_start", "index": 0,
                                     "content_block": {"type": "text", "text": ""}}),
            ("content_block_delta", {"type": "content_block_delta", "index": 0,
                                     "delta": {"type": "text_delta", "text": text}}),
            ("content_block_stop", {"type": "content_block_stop", "index": 0}),
            ("message_delta", {"type": "message_delta",
                               "delta": {"stop_reason": "end_turn", "stop_sequence": None},
                               "usage": {"output_tokens": 1}}),
            ("message_stop", {"type": "message_stop"}),
        ]
        self.send_response(200)
        self.send_header("content-type", "text/event-stream")
        self.send_header("cache-control", "no-cache")
        self.send_header("connection", "close")
        self.end_headers()
        for name, data in events:
            self.wfile.write(("event: %s\ndata: %s\n\n" % (name, json.dumps(data))).encode())
            self.wfile.flush()
        self.close_connection = True


ThreadingHTTPServer((ADDRESS, PORT), Handler).serve_forever()
