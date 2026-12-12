#!/usr/bin/env python3
"""Exercise the bundled Linux core with local VMess/VLESS WebSocket clients."""
import gzip
import json
import os
from pathlib import Path
import socket
import socketserver
import selectors
import struct
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import uuid
import urllib.parse
import urllib.request


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def wait_ready(process, port):
    for _ in range(120):
        if process.poll() is not None:
            raise RuntimeError(f"Xray stopped unexpectedly with status {process.returncode}")
        try:
            with socket.create_connection(("127.0.0.1", port), timeout=0.2):
                return
        except OSError:
            time.sleep(0.05)
    raise RuntimeError(f"Xray did not listen on {port}")


def receive(sock, size):
    result = bytearray()
    while len(result) < size:
        chunk = sock.recv(size - len(result))
        if not chunk:
            break
        result.extend(chunk)
    return bytes(result)


def echo(sock, message=b"managed-xui"):
    sock.sendall(message)
    return receive(sock, len(message))


def connect_socks(proxy_port, echo_port):
    client = socket.create_connection(("127.0.0.1", proxy_port), timeout=3)
    client.sendall(b"\x05\x01\x00")
    assert receive(client, 2) == b"\x05\x00"
    client.sendall(b"\x05\x01\x00\x01\x7f\x00\x00\x01" + struct.pack(">H", echo_port))
    response = receive(client, 10)
    assert response[:2] == b"\x05\x00", response
    return client


def wait_handoff(proxy, destination):
    for _ in range(30):
        try:
            with connect_socks(proxy, destination) as client:
                if echo(client) == b"managed-xui":
                    return
        except (OSError, AssertionError):
            pass
        time.sleep(0.1)
    raise AssertionError("an address could not connect after the last holder closed")


class LossRelay(socketserver.BaseRequestHandler):
    def handle(self):
        with socket.create_connection(self.server.upstream, source_address=("127.0.0.2", 0)) as outgoing:
            with selectors.DefaultSelector() as selector:
                selector.register(self.request, selectors.EVENT_READ, outgoing)
                selector.register(outgoing, selectors.EVENT_READ, self.request)
                while True:
                    for readable, _ in selector.select():
                        try:
                            data = readable.fileobj.recv(65536)
                            if not data:
                                return
                            if readable.fileobj == self.request and self.server.loss.is_set():
                                continue
                            readable.data.sendall(data)
                        except OSError:
                            return


def denied(proxy, destination):
    try:
        with connect_socks(proxy, destination) as client:
            client.settimeout(1)
            return echo(client) != b"managed-xui"
    except OSError:
        return True


class Echo(socketserver.BaseRequestHandler):
    def handle(self):
        while data := self.request.recv(4096):
            self.request.sendall(data)


def stop(process):
    if process.poll() is None:
        process.terminate()
        try:
            process.wait(12)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait(5)


def launch(root, binary, name, cfg, port, env, processes):
    config_file = root / (name + ".json")
    config_file.write_text(json.dumps(cfg), encoding="utf-8")
    with (root / (name + ".log")).open("wb") as log:
        process = subprocess.Popen(
            [binary, "run", "-c", str(config_file)], cwd=root, env=env, stdout=log, stderr=log
        )
    processes.append(process)
    wait_ready(process, port)
    return process



def verify_panel(root, archive):
    panel = root / "panel"
    panel.mkdir()
    with tarfile.open(archive, "r:gz") as bundle:
        for member in ("x-ui", "bin/xray-linux-amd64", "bin/geoip.dat", "bin/geosite.dat"):
            with bundle.extractfile("x-ui/" + member) as item:
                target = panel / member
                target.parent.mkdir(exist_ok=True)
                target.write_bytes(item.read())
                if member in ("x-ui", "bin/xray-linux-amd64"):
                    target.chmod(0o700)
    port = free_port()
    database = panel / "database"
    database.mkdir(mode=0o700)
    audit = panel / "audit"
    env = dict(os.environ, XUI_DB_DIR=str(database), XUI_AUDIT_DIR=str(audit))
    executable = str(panel / "x-ui")
    password = uuid.uuid4().hex
    subprocess.run([executable, "setting", "-username", "testadmin", "-password", password,
                    "-port", str(port)], cwd=panel, env=env, check=True, stdout=subprocess.DEVNULL)
    login = urllib.parse.urlencode({"username": "testadmin", "password": password}).encode()
    snapshot = audit / "active-ips.json"
    previous_pid = None
    for attempt in range(2):
        with (panel / "panel.log").open("wb") as log:
            process = subprocess.Popen([executable], cwd=panel, env=env, stdout=log, stderr=log)
        try:
            wait_ready(process, port)
            with urllib.request.urlopen(f"http://127.0.0.1:{port}/login", data=login, timeout=5) as response:
                assert json.load(response)["success"], "the test panel rejected its saved credentials"
            for _ in range(100):
                if snapshot.exists():
                    pid = json.loads(snapshot.read_text())["pid"]
                    if pid != previous_pid:
                        previous_pid = pid
                        break
                time.sleep(0.05)
            else:
                raise RuntimeError("no managed Xray process published an active-IP snapshot")
            config = json.loads((panel / "bin/config.json").read_text())
            assert config["log"]["access"] == "none", config["log"]
        except Exception:
            print((panel / "panel.log").read_text()[-4000:], file=sys.stderr)
            raise
        finally:
            stop(process)
        assert process.returncode == 0, (attempt, process.returncode)
    print("Verified live panel startup, persistent login, and orderly managed-core restart", flush=True)


def run(root, archive):
    with tarfile.open(archive, "r:gz") as bundle:
        for path, dest in (("x-ui/bin/xray-linux-amd64", "xray"), ("x-ui/x-ui", "x-ui")):
            with bundle.extractfile(path) as source:
                target = root / dest
                target.write_bytes(source.read())
                target.chmod(0o700)

    xray = str(root / "xray")
    version = subprocess.check_output([xray, "version"], text=True)
    assert "Xray 1.6.6" in version and "x-ui connection policy and audit v1" in version, version
    subprocess.run(
        [
            "openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
            "-subj", "/CN=localhost", "-keyout", "test.key", "-out", "test.crt",
        ],
        cwd=root, check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
    )
    hosts = {"vmess": free_port(), "vless": free_port()}
    accounts = {}
    inbounds = []
    for protocol, port in hosts.items():
        accounts[protocol] = [
            {"id": str(uuid.uuid4()), "email": protocol + "-one", "limitIp": 1},
            {"id": str(uuid.uuid4()), "email": protocol + "-two", "limitIp": 1},
        ]
        settings = {"clients": accounts[protocol]}
        if protocol == "vless":
            settings["decryption"] = "none"
        inbounds.append({
            "protocol": protocol, "tag": protocol, "listen": "127.0.0.1", "port": port,
            "settings": settings,
            "streamSettings": {
                "network": "ws", "security": "tls", "wsSettings": {"path": "/test"},
                "tlsSettings": {"certificates": [{"certificateFile": "test.crt", "keyFile": "test.key"}]},
            },
        })

    server_config = {"log": {"loglevel": "warning", "access": "none"}, "inbounds": inbounds,
                     "outbounds": [{"protocol": "freedom", "tag": "direct"}]}
    audit = root / "audit"
    env = dict(os.environ, XUI_FEATURES_CONFIG=str(root / "server.json"), XUI_AUDIT_DIR=str(audit))
    clients_env = {key: value for key, value in os.environ.items() if not key.startswith("XUI_")}
    processes = []
    try:
        server = launch(root, xray, "server", server_config, hosts["vmess"], env, processes)
        with socketserver.ThreadingTCPServer(("127.0.0.1", 0), Echo) as destination:
            destination.daemon_threads = True
            echo_port = destination.server_address[1]
            thread = threading.Thread(target=destination.serve_forever, daemon=True)
            thread.start()
            for proto, source_port in hosts.items():
                proxies = []
                for number, (address, account) in enumerate((
                    ("127.0.0.2", accounts[proto][0]), ("127.0.0.3", accounts[proto][0]),
                    ("127.0.0.3", accounts[proto][1]),
                )):
                    port = free_port()
                    user = {"id": account["id"]}
                    if proto == "vless":
                        user["encryption"] = "none"
                    else:
                        user["security"] = "auto"
                    client = {
                        "log": {"loglevel": "warning", "access": "none"},
                        "inbounds": [{"listen": "127.0.0.1", "port": port, "protocol": "socks"}],
                        "outbounds": [{
                            "protocol": proto, "sendThrough": address,
                            "settings": {"vnext": [{"address": "127.0.0.1", "port": source_port, "users": [user]}]},
                            "streamSettings": {
                                "network": "ws", "security": "tls",
                                "wsSettings": {"path": "/test", "headers": {"X-Forwarded-For": "203.0.113.8"}},
                                "tlsSettings": {"serverName": "localhost", "allowInsecure": True},
                            },
                        }],
                    }
                    launch(root, xray, f"{proto}-{number}", client, port, clients_env, processes)
                    proxies.append(port)
                with connect_socks(proxies[0], echo_port) as holder:
                    assert echo(holder) == b"managed-xui"
                    with connect_socks(proxies[0], echo_port) as same_ip:
                        assert echo(same_ip) == b"managed-xui"
                        try:
                            with connect_socks(proxies[1], echo_port) as challenger:
                                blocked = echo(challenger) != b"managed-xui"
                        except OSError:
                            blocked = True
                        assert blocked, "a second IP used the same limited credential"
                    with connect_socks(proxies[2], echo_port) as other_account:
                        assert echo(other_account) == b"managed-xui"
                    assert echo(holder) == b"managed-xui"
                wait_handoff(proxies[1], echo_port)
                print(f"{proto}: verified scoped limit, shared IP slot, and clean handoff", flush=True)

                if proto == "vmess" and "--liveness" in sys.argv[2:]:
                    with socketserver.ThreadingTCPServer(("127.0.0.1", 0), LossRelay) as relay:
                        relay.daemon_threads = True
                        relay.upstream = ("127.0.0.1", source_port)
                        relay.loss = threading.Event()
                        threading.Thread(target=relay.serve_forever, daemon=True).start()
                        port = free_port()
                        relay_client = json.loads((root / "vmess-0.json").read_text())
                        relay_client["inbounds"][0]["port"] = port
                        relay_client["outbounds"][0]["settings"]["vnext"][0]["port"] = relay.server_address[1]
                        launch(root, xray, "vmess-relay", relay_client, port, clients_env, processes)
                        wait_handoff(port, echo_port)
                        with connect_socks(port, echo_port) as holder:
                            assert echo(holder) == b"managed-xui"
                            relay.loss.set()
                            started = time.monotonic()
                            assert denied(proxies[1], echo_port), "silent holder lost its slot immediately"
                            time.sleep(max(0, 55 - (time.monotonic() - started)))
                            assert denied(proxies[1], echo_port), "silent holder lost its slot before 60 seconds"
                            deadline = started + 68
                            while denied(proxies[1], echo_port):
                                if time.monotonic() >= deadline:
                                    raise AssertionError("silent session held its slot more than 68 seconds")
                                time.sleep(0.35)
                            elapsed = time.monotonic() - started
                            assert elapsed >= 59, elapsed
                            print(f"VMess: verified silent-session expiry in {elapsed:.1f} seconds", flush=True)
                        relay.shutdown()

            stop(server)  # The writer flushes at normal shutdown before the next core starts.
            server = launch(root, xray, "server", server_config, hosts["vmess"], env, processes)
            snapshot = json.loads((audit / "active-ips.json").read_text())
            assert snapshot["clients"] == {} and snapshot["pid"] == server.pid
            destination.shutdown()

        records = []
        for segment in audit.glob("*.jsonl.gz"):
            with gzip.open(segment, "rt", encoding="utf-8") as file:
                records.extend(json.loads(line) for line in file)
        sample = next(record for record in records if record["kind"] == "dial" and record["result"] == "connected")
        assert sample["client_email"] and sample["flow"] and sample["remote_socket"].endswith(":" + str(echo_port))
        assert sample["source_ip"] in ("127.0.0.2", "127.0.0.3") and sample.get("local_socket")
        assert set(record["client_email"] for record in records) == {
            "vmess-one", "vmess-two", "vless-one", "vless-two",
        }
        print("Verified restart state, compressed audit, and client-to-socket correlation", flush=True)
        start = min(record["time"] for record in records)
        result = subprocess.check_output(
            [str(root / "x-ui"), "audit", "-from", start, "-destination", "127.0.0.1", "-port", str(echo_port)],
            env=env, text=True,
        )
        assert any(json.loads(line)["kind"] == "dial" for line in result.splitlines())
        print("Verified the packaged audit query", flush=True)
        verify_panel(root, archive)
    except Exception:
        for file in sorted(root.glob("*.log")):
            print(f"{file.name}:\n{file.read_text()[-2000:]}", file=sys.stderr)
        raise
    finally:
        for process in reversed(processes):
            stop(process)


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="xui-smoke-") as directory:
        run(Path(directory), Path(sys.argv[1]).resolve())
