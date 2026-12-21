"""A fake shop API for the agent demo (stdlib only).

GET  /orders?page=N  orders of the day, 4 per page, 2 pages, Link header to
                     the next page; needs "Authorization: Bearer $SHOP_TOKEN"
POST /reports        stores a daily report (the workflow's side effect)
GET  /stats          request counts, for the demo script (no auth)
"""
import json
import os
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse

TOKEN = os.environ.get("SHOP_TOKEN", "")
ORDERS = [
    {"id": 1001 + i, "customer": c, "total": t}
    for i, (c, t) in enumerate([
        ("ada", 42.50), ("grace", 18.00), ("linus", 99.90), ("margaret", 7.25),
        ("ken", 120.00), ("barbara", 64.10), ("dennis", 15.75), ("frances", 33.30),
    ])
]
PAGE = 4
stats = {"orders_requests": 0, "reports": 0, "unauthorized": 0}
reports = []
lock = threading.Lock()


class Shop(BaseHTTPRequestHandler):
    def _send(self, code, body, headers=None):
        raw = json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        for k, v in (headers or {}).items():
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(raw)

    def _authorized(self):
        if TOKEN and self.headers.get("Authorization") == "Bearer " + TOKEN:
            return True
        with lock:
            stats["unauthorized"] += 1
        self._send(401, {"error": "missing or wrong API key"})
        return False

    def do_GET(self):
        url = urlparse(self.path)
        if url.path == "/stats":
            with lock:
                return self._send(200, dict(stats, last_report=reports[-1] if reports else None))
        if url.path != "/orders":
            return self._send(404, {"error": "not found"})
        if not self._authorized():
            return
        page = int(parse_qs(url.query).get("page", ["1"])[0])
        with lock:
            stats["orders_requests"] += 1
        items = ORDERS[(page - 1) * PAGE:page * PAGE]
        headers = {}
        if page * PAGE < len(ORDERS):
            headers["Link"] = '<http://%s/orders?page=%d>; rel="next"' % (self.headers.get("Host"), page + 1)
        self._send(200, items, headers)

    def do_POST(self):
        if urlparse(self.path).path != "/reports":
            return self._send(404, {"error": "not found"})
        if not self._authorized():
            return
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length", "0"))) or b"{}")
        with lock:
            stats["reports"] += 1
            reports.append(body)
        self._send(201, {"stored": True})

    def log_message(self, *args):
        pass


if __name__ == "__main__":
    ThreadingHTTPServer(("0.0.0.0", 8080), Shop).serve_forever()
