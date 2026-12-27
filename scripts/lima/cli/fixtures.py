#!/usr/bin/env python3
"""Servers the command-line scenarios talk to, so they never depend on a real provider.

  fixtures.py host --port 18080 --node-host 192.168.5.2
      On the Mac or Linux host: subscriptions over HTTP on PORT, a working SOCKS5 proxy on
      PORT+1 and a slow one on PORT+2. Everything listens on loopback only: Lima forwards
      the guest's host.lima.internal there, and an open proxy must not reach the network.
      With --interface en0 the proxies leave through it: on macOS they run beside masir, and
      its tunnel would otherwise carry their own traffic back to them.

  fixtures.py releases --port 18090 --dir DIR
      In the guest: a stand-in for GitHub's release API. A masir built with this loopback
      address and a throwaway key updates from it exactly as it would from GitHub.

Only the standard library is used, so neither side installs anything.
"""
import argparse
import base64
import http.server
import json
import os
import select
import socket
import socketserver
import struct
import threading
import time
from urllib.parse import parse_qs, quote, urlparse

USER, PASSWORD = "e2e", "secret"


# --- subscriptions -----------------------------------------------------------------------

def socks_link(host, port, name, who=""):
    # masir keeps one of the servers that differ only in name, so `who` tells them apart.
    auth = base64.b64encode(f"{USER}{who}:{PASSWORD}".encode()).decode().rstrip("=")
    return f"socks://{auth}@{host}:{port}#{quote(name)}"


def dead_link(host, port, name, n=0):
    return (f"vless://b831381d-6324-4d53-ad4f-{n:012x}@{host}:{port}"
            f"?encryption=none&security=none&type=tcp#{quote(name)}")


GB = 1 << 30


def subscriptions(host, port):
    """path -> (body, headers)"""
    good = socks_link(host, port + 1, "Working one")
    slow = socks_link(host, port + 2, "Slow two")
    refused = dead_link(host, 1, "Refused three")
    day = 86400
    now = int(time.time())
    title = lambda t: {"Profile-Title": t}
    usage = lambda up, down, total, exp: {
        "Subscription-Userinfo": f"upload={up}; download={down}; total={total}; expire={exp}"}
    return {
        "/good": ("\n".join([good, slow, refused]),
                  {**title("Good provider"), **usage(GB, 4 * GB, 50 * GB, now + 30 * day)}),
        "/one": (good, title("One server")),
        "/dead": ("\n".join(dead_link(host, 1, f"Dead {i}", i) for i in range(1, 5)), title("All dead")),
        "/expired": (good, {**title("Expired provider"), **usage(GB, GB, 50 * GB, now - 3 * day)}),
        "/quota": (good, {**title("Used up"), **usage(20 * GB, 31 * GB, 50 * GB, now + 3 * day)}),
        "/names": ("\n".join([
            socks_link(host, port + 1, who=1, name="🇩🇪 آلمان - سرور یک"),
            socks_link(host, port + 1, who=2, name="سرور پرسرعت"),
            socks_link(host, port + 1, who=3, name="👨‍👩‍👧 family ✈️ plane"),
            socks_link(host, port + 1, who=4, name="日本 東京 サーバー"),
            socks_link(host, port + 1, who=5, name="A very long server name that a provider fills with adverts, a channel "
                                       "address, the remaining traffic and the days left until it expires"),
            socks_link(host, port + 1, who=6, name="esc \x1b[31mred\x1b[0m \x1b]0;owned\x07title"),
            socks_link(host, port + 1, who=7, name="two\nlines"),
        ]), title("نام‌های فارسی")),
        "/big": ("\n".join(dead_link(host, 1, f"Node {i:03d} city-{i % 17}", i) for i in range(1, 301)),
                 title("Three hundred")),
        "/mixed": ("\n".join([good, "naive+https://u:p@example.com:443#Naive one",
                              "hysteria://example.com:443?auth=x#Old hysteria",
                              "ssr://bm90IHJlYWxseQ#SSR"]), title("Mixed support")),
        "/unsupported": ("naive+https://u:p@example.com:443#Naive one", title("Unsupported")),
        "/empty": ("", {}),
        "/html": ("<!doctype html><html><body><h1>Sign in</h1></body></html>", {"Content-Type": "text/html"}),
        "/garbage": ("\x00\x01 not a subscription at all", {}),
    }


class Subs(http.server.BaseHTTPRequestHandler):
    routes = {}
    protocol_version = "HTTP/1.1"

    def do_GET(self):
        url = urlparse(self.path)
        path = url.path
        if path.startswith("/status/"):
            return self.reply(int(path.rsplit("/", 1)[1]), "no", {})
        if path == "/slow":
            time.sleep(float(parse_qs(url.query).get("s", ["4"])[0]))
            path = "/good"
        if path == "/hang":
            time.sleep(300)
            return
        if path not in self.routes:
            return self.reply(404, "not found", {})
        body, headers = self.routes[path]
        self.reply(200, body, headers)

    def reply(self, code, body, headers):
        data = body.encode()
        self.send_response(code)
        for k, v in headers.items():
            # Header values are bytes on the wire; providers send UTF-8.
            self.send_header(k, v.encode("utf-8").decode("latin-1"))
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        try:
            self.wfile.write(data)
        except (BrokenPipeError, ConnectionResetError):
            pass

    def log_message(self, *a):
        pass


# --- a small SOCKS5 proxy ----------------------------------------------------------------

IP_BOUND_IF = 25  # macOS, <netinet/in.h>


def connect(host, port, interface):
    """A connection to host; through interface, whatever the routes say, when there is one."""
    if not interface:
        return socket.create_connection((host, port), timeout=10)
    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    try:
        s.setsockopt(socket.IPPROTO_IP, IP_BOUND_IF, socket.if_nametoindex(interface))
        s.settimeout(10)
        s.connect((resolve(host, interface), port))
        return s
    except OSError:
        s.close()
        raise


def resolve(host, interface):
    """host's IPv4 address, asked past the system's resolver, which may be masir's."""
    try:
        socket.inet_aton(host)
        return host
    except OSError:
        pass
    query = b"\x4d\x73\x01\x00\x00\x01" + bytes(6)
    query += b"".join(bytes([len(l)]) + l for l in host.encode("idna").split(b".")) + b"\x00\x00\x01\x00\x01"
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:
        s.setsockopt(socket.IPPROTO_IP, IP_BOUND_IF, socket.if_nametoindex(interface))
        s.settimeout(3)
        s.sendto(query, ("1.1.1.1", 53))
        answer = s.recv(4096)
    at = len(query)
    for _ in range(struct.unpack("!H", answer[6:8])[0]):
        while answer[at] and answer[at] < 0xc0:  # a name ends in a zero or a pointer
            at += answer[at] + 1
        at += 2 if answer[at] else 1
        kind, _, _, size = struct.unpack("!HHIH", answer[at:at + 10])
        at += 10
        if kind == 1:
            return socket.inet_ntoa(answer[at:at + 4])
        at += size
    raise OSError(f"no address for {host}")


def socks_server(port, delay, interface=None):
    class Handler(socketserver.BaseRequestHandler):
        def exact(self, n):
            data = b""
            while len(data) < n:
                part = self.request.recv(n - len(data))
                if not part:
                    raise ConnectionError
                data += part
            return data

        def handle(self):
            try:
                self.serve()
            except (ConnectionError, OSError):
                pass

        def serve(self):
            _, n = self.exact(2)
            self.exact(n)
            self.request.sendall(b"\x05\x02")
            _, ulen = self.exact(2)
            user = self.exact(ulen)
            password = self.exact(self.exact(1)[0])
            if not user.decode().startswith(USER) or password.decode() != PASSWORD:
                self.request.sendall(b"\x01\x01")
                return
            self.request.sendall(b"\x01\x00")
            _, cmd, _, kind = self.exact(4)
            if kind == 1:
                host = socket.inet_ntoa(self.exact(4))
            elif kind == 3:
                host = self.exact(self.exact(1)[0]).decode()
            else:
                host = socket.inet_ntop(socket.AF_INET6, self.exact(16))
            dport = struct.unpack("!H", self.exact(2))[0]
            if cmd != 1:
                self.request.sendall(b"\x05\x07\x00\x01" + b"\x00" * 6)
                return
            time.sleep(delay)
            try:
                up = connect(host, dport, interface)
            except OSError:
                self.request.sendall(b"\x05\x05\x00\x01" + b"\x00" * 6)
                return
            self.request.sendall(b"\x05\x00\x00\x01" + b"\x00" * 6)
            with up:
                other = {self.request: up, up: self.request}
                while other:  # one side may finish sending while it still reads
                    ready, _, _ = select.select(list(other), [], [], 120)
                    if not ready:
                        return
                    for s in ready:
                        data = s.recv(65536)
                        to = up if s is self.request else self.request
                        if data:
                            to.sendall(data)
                        else:
                            to.shutdown(socket.SHUT_WR)
                            del other[s]

    class Server(socketserver.ThreadingTCPServer):
        allow_reuse_address = True
        daemon_threads = True

    server = Server(("127.0.0.1", port), Handler)
    threading.Thread(target=server.serve_forever, daemon=True).start()


# --- releases ----------------------------------------------------------------------------

class Releases(http.server.BaseHTTPRequestHandler):
    """DIR/<owner>/<repo>/release.json names the files beside it. DIR/mode changes how the
    server behaves while it runs: "slow" throttles downloads, "ratelimit" and "down" fail
    the API, "badsum" corrupts the bytes, and anything else serves normally."""
    root = "."
    protocol_version = "HTTP/1.1"

    def mode(self):
        try:
            with open(os.path.join(self.root, "mode")) as f:
                return f.read().strip()
        except OSError:
            return ""

    def do_GET(self):
        path = urlparse(self.path).path
        mode = self.mode()
        if path.startswith("/repos/"):
            if mode == "ratelimit":
                return self.reply(403, b"{}", {"X-RateLimit-Remaining": "0"})
            if mode == "down":
                return self.reply(502, b"bad gateway", {})
            repo = "/".join(path.split("/")[2:4])
            folder = os.path.join(self.root, repo)
            meta = os.path.join(folder, "release.json")
            if not os.path.exists(meta):
                return self.reply(404, b"{}", {})
            with open(meta) as f:
                rel = json.load(f)
            base = f"http://127.0.0.1:{self.server.server_address[1]}/files/{repo}/"
            rel["assets"] = [{"name": n, "browser_download_url": base + n,
                              "size": os.path.getsize(os.path.join(folder, n))}
                             for n in sorted(os.listdir(folder)) if n != "release.json"]
            body = json.dumps(rel if path.endswith("/latest") else [rel]).encode()
            return self.reply(200, body, {"Content-Type": "application/json"})
        if path.startswith("/files/") and ".." not in path:
            return self.file(os.path.join(self.root, path[len("/files/"):]), mode)
        self.reply(404, b"not found", {})

    def file(self, name, mode):
        if not os.path.exists(name):
            return self.reply(404, b"not found", {})
        size = os.path.getsize(name)
        start = 0
        ranged = self.headers.get("Range", "")
        if ranged.startswith("bytes="):
            start = int(ranged[6:].split("-")[0] or 0)
        self.send_response(206 if ranged else 200)
        if ranged:
            self.send_header("Content-Range", f"bytes {start}-{size - 1}/{size}")
        self.send_header("Content-Length", str(size - start))
        self.end_headers()
        big = size > 1 << 20
        with open(name, "rb") as f:
            f.seek(start)
            while chunk := f.read(1 << 18):
                if big and mode == "badsum":
                    chunk = bytes(len(chunk))
                try:
                    self.wfile.write(chunk)
                except (BrokenPipeError, ConnectionResetError):
                    return
                if big and self.mode() == "slow":
                    time.sleep(0.1)

    def reply(self, code, body, headers):
        self.send_response(code)
        for k, v in headers.items():
            self.send_header(k, v)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *a):
        pass


def main():
    p = argparse.ArgumentParser()
    p.add_argument("what", choices=["host", "releases"])
    p.add_argument("--port", type=int, required=True)
    p.add_argument("--node-host", default="192.168.5.2")
    p.add_argument("--interface")
    p.add_argument("--dir", default=".")
    a = p.parse_args()
    if a.what == "host":
        Subs.routes = subscriptions(a.node_host, a.port)
        socks_server(a.port + 1, 0, a.interface)
        socks_server(a.port + 2, 0.5, a.interface)
        handler = Subs
    else:
        Releases.root = a.dir
        handler = Releases
    http.server.ThreadingHTTPServer.daemon_threads = True
    http.server.ThreadingHTTPServer(("127.0.0.1", a.port), handler).serve_forever()


if __name__ == "__main__":
    main()
