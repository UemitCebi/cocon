"""Hold load requests per round and count synthetic POSTs across worker loss."""
from pathlib import Path
from time import sleep
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


class Sink(BaseHTTPRequestHandler):
    def do_GET(self):
        # Occupy a worker slot until the driver finishes the quiet round.
        for _ in range(900):
            # A delayed bind-mount update must never release the next round.
            released = Path("/gate").read_text()
            if released and self.path == "/hold/" + released:
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(b'{"released":true}')
                return
            sleep(0.1)
        self.send_error(504)

    def do_POST(self):
        self.rfile.read(int(self.headers.get("Content-Length", 0)))
        with open("/hits", "ab") as hits:
            hits.write(b"x")
        self.connection.settimeout(90)
        self.connection.recv(1)


ThreadingHTTPServer(("0.0.0.0", 8080), Sink).serve_forever()
