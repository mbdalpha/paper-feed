"""Answers like the arXiv API and an OpenAI-compatible chat endpoint, for the NixOS VM test.

The chat endpoint accepts only the key in KEY_FILE. Its first reply is a 401 that echoes the
Authorization header so that the key starts before byte 200 of the reply and ends after it, so the
test can check that paperfeed logs no part of a key a server sends back, wherever it cuts a reply.
"""

import datetime
import json
import re
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse

KEY_FILE = sys.argv[1]
PAPERS = 25
first_chat = True
first_chat_lock = threading.Lock()


def atom():
    today = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%d")
    entries = "".join(
        f"<entry><id>http://arxiv.org/abs/2611.{i:05d}v1</id><published>{today}T08:00:00Z</published>"
        f"<title>Mock paper {i}</title><summary>A study of model behavior number {i}.</summary>"
        f"<author><name>Ada Lovelace</name></author><category term=\"cs.LG\"/></entry>"
        for i in range(1, PAPERS + 1)
    )
    return (
        '<feed xmlns="http://www.w3.org/2005/Atom" xmlns:opensearch="http://a9.com/-/spec/opensearch/1.1/">'
        f"<opensearch:totalResults>{PAPERS}</opensearch:totalResults>{entries}</feed>"
    )


class Handler(BaseHTTPRequestHandler):
    def reply(self, status, body, content_type="application/json"):
        data = body.encode()
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        url = urlparse(self.path)
        query = parse_qs(url.query).get("search_query", [""])[0]
        if url.path != "/api/query" or "submittedDate:[" not in query:
            return self.reply(400, "bad query", "text/plain")
        start = int(parse_qs(url.query).get("start", ["0"])[0])
        self.reply(200, atom() if start == 0 else atom().split("<entry>")[0] + "</feed>", "application/atom+xml")

    def do_POST(self):
        global first_chat
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        auth = self.headers.get("Authorization", "")
        with open(KEY_FILE) as f:
            key = f.read().strip()
        if self.path != "/v1/chat/completions" or auth != f"Bearer {key}":
            return self.reply(403, "wrong key", "text/plain")
        with first_chat_lock:
            refuse, first_chat = first_chat, False
        if refuse:
            return self.reply(401, "x" * 170 + f" invalid key: {auth}", "text/plain")
        prompt = body["messages"][0]["content"]
        labels = re.findall(r"^\[(\d+)\] ", prompt, re.M)
        papers = [
            {"id": int(n), "importance": int(n) % 10 + 1, "tags": ["mock tag", "model behavior"], "why": f"Mock reason {n}."}
            for n in labels
        ]
        content = json.dumps({"papers": papers})
        self.reply(200, json.dumps({"choices": [{"message": {"role": "assistant", "content": content}}]}))


ThreadingHTTPServer(("127.0.0.1", 9000), Handler).serve_forever()
