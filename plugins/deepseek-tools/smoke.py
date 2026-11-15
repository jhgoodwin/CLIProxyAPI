#!/usr/bin/env python3
"""Isolated real host/shared-library smoke. No live config or official upstream access."""
import argparse
import contextlib
import http.client
import http.server
import json
import secrets
import shutil
import socket
import subprocess
import tempfile
import threading
import time
from pathlib import Path


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--server", required=True)
    parser.add_argument("--plugin", required=True)
    args = parser.parse_args()
    server_binary = str(Path(args.server).resolve(strict=True))
    plugin = Path(args.plugin).resolve(strict=True)
    upstream_key, client_key = secrets.token_hex(24), secrets.token_hex(24)
    dsh_sentinel = secrets.token_hex(24)
    cancel_started, cancel_seen = threading.Event(), threading.Event()
    observed = []

    class Upstream(http.server.BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def handle_request(self):
            body = self.rfile.read(int(self.headers.get("Content-Length", "0")))
            assert self.headers.get("Authorization") == "Bearer " + upstream_key
            assert self.headers.get("X-Dsh-Auth-Token") is None, "DSH credential leaked upstream"
            observed.append((self.command, self.path, body, self.headers.get("Content-Type")))
            self.send_response(200)
            self.send_header("x-dSh-aUtH-tOkEn", dsh_sentinel)
            self.send_header("Content-Type", "audio/mpeg" if self.path.endswith("tts") else "application/json")
            if self.headers.get("X-Smoke-Cancel"):
                self.send_header("Content-Length", "100")
                self.end_headers()
                self.wfile.flush()
                cancel_started.set()
                self.connection.settimeout(10)  # Test guard, not production transport policy.
                if self.connection.recv(1) == b"":
                    cancel_seen.set()
                return
            self.send_header("Content-Length", "3")
            self.end_headers()
            self.wfile.write(b"\x00\x01\xff")

        do_POST = handle_request
        do_GET = handle_request

    with tempfile.TemporaryDirectory(prefix="deepseek-tools-smoke-") as temp:
        root = Path(temp)
        for directory in ("plugins", "auths", "home", "tmp", "xdg-config", "xdg-data", "xdg-cache"):
            (root / directory).mkdir(mode=0o700)
        shutil.copyfile(plugin, root / "plugins" / "deepseek-tools.so")
        upstream = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Upstream)
        threading.Thread(target=upstream.serve_forever, daemon=True).start()
        with contextlib.closing(socket.socket()) as listener:
            listener.bind(("127.0.0.1", 0))
            port = listener.getsockname()[1]
        config = {
            "config-version": 8,
            "server": {"host": "127.0.0.1", "port": port, "max-request-body-bytes": 33554432},
            "oauth": {"auth-dir": str(root / "auths")},
            "access": {"api-keys": [client_key]},
            "management": {"disable-control-panel": True},
            "plugins": {"enabled": True, "dir": str(root / "plugins"), "configs": {
                "deepseek-tools": {"enabled": True, "api_key_env": "DEEPSEEK_TOOLS_SMOKE_KEY",
                                   "upstream_url": "http://127.0.0.1:" + str(upstream.server_port)}}},
        }
        config_path = root / "config.yaml"
        config_path.write_text(json.dumps(config))
        # Deliberately do not inherit parent environment: no store backend credentials,
        # proxy settings, loader hooks, or application-specific config paths.
        env = {
            "PATH": "/usr/bin:/bin",
            "HOME": str(root / "home"),
            "TMPDIR": str(root / "tmp"),
            "XDG_CONFIG_HOME": str(root / "xdg-config"),
            "XDG_DATA_HOME": str(root / "xdg-data"),
            "XDG_CACHE_HOME": str(root / "xdg-cache"),
            "DEEPSEEK_TOOLS_SMOKE_KEY": upstream_key,
        }
        # Private logs may contain host configuration; never print them or real credentials.
        with (root / "server.log").open("wb") as log:
            process = subprocess.Popen([server_binary, "--config", str(config_path), "--local-model"],
                                       cwd=root, env=env, stdout=log, stderr=subprocess.STDOUT)
            try:
                deadline = time.monotonic() + 20
                while True:
                    try:
                        connection = http.client.HTTPConnection("127.0.0.1", port, timeout=2)
                        connection.request("POST", "/v1/tools/search", b"{}")
                        response = connection.getresponse()
                        response.read()
                        assert response.status == 401, "unauthenticated route not rejected: " + str(response.status)
                        connection.close()
                        break
                    except (ConnectionError, OSError):
                        if process.poll() is not None or time.monotonic() > deadline:
                            raise RuntimeError("isolated host did not start; private logs withheld") from None
                        threading.Event().wait(0.05)
                multipart = b'--smoke-boundary\r\nContent-Disposition: form-data; name="file"; filename="x"\r\n\r\n\x00\xff\r\n--smoke-boundary--\r\n'
                for name in ("search", "fetch", "ocr", "asr", "tts", "balance"):
                    method = "GET" if name == "balance" else "POST"
                    path = "/v1/user/balance" if name == "balance" else "/v1/tools/" + name
                    body = b"" if name == "balance" else multipart if name in ("ocr", "asr") else b'{ "query": "test", "stream": false }\n'
                    content_type = "multipart/form-data; boundary=smoke-boundary" if name in ("ocr", "asr") else "application/json"
                    connection = http.client.HTTPConnection("127.0.0.1", port, timeout=10)
                    connection.request(method, path, body, {"Content-Type": content_type})
                    response = connection.getresponse()
                    assert response.status == 401, "unauthenticated native route not rejected: " + name
                    response.read()
                    connection.close()
                    connection = http.client.HTTPConnection("127.0.0.1", port, timeout=10)
                    connection.request(method, path, body, {"Authorization": "Bearer " + client_key, "Content-Type": content_type, "x-dSh-aUtH-tOkEn": dsh_sentinel})
                    response = connection.getresponse()
                    assert response.status == 200, "authenticated native route failed: " + name
                    assert response.read() == b"\x00\x01\xff", "response bytes changed"
                    assert response.getheader("X-Dsh-Auth-Token") is None, "upstream DSH credential leaked downstream"
                    connection.close()
                    assert observed[-1] == (method, "/user/balance" if name == "balance" else path, body, content_type), "upstream request changed"
                connection = socket.create_connection(("127.0.0.1", port), timeout=10)
                connection.sendall(("POST /v1/tools/search HTTP/1.1\r\nHost: localhost\r\nAuthorization: Bearer " + client_key + "\r\nX-Smoke-Cancel: yes\r\nContent-Length: 2\r\n\r\n{}").encode())
                assert cancel_started.wait(10), "upstream cancellation probe not reached"
                connection.shutdown(socket.SHUT_RDWR)
                connection.close()
                assert cancel_seen.wait(10), "client cancellation did not close upstream connection"
                print("PASS isolated HOME/auth/env real shared ABI startup; all six unauthenticated 401; authenticated six routes; exact JSON/multipart/audio; credential replacement; DSH token stripped both directions; client cancellation closes upstream")
            finally:
                process.terminate()
                try:
                    process.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()
                upstream.shutdown()
                upstream.server_close()


if __name__ == "__main__":
    main()
