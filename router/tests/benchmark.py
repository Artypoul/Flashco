#!/usr/bin/env python3
"""Local Xray interoperability and process-memory measurement; no live subscriptions."""
import argparse
import base64
import concurrent.futures
import contextlib
import http.client
import http.server
import json
import os
import pathlib
import socket
import statistics
import struct
import subprocess
import tempfile
import threading
import time
import uuid

PAYLOAD = b"Flashco benchmark traffic\n" * 4096
UDP_PAYLOAD = b"flashco-xudp-check"


def port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def exact(sock, size):
    data = bytearray()
    while len(data) < size:
        part = sock.recv(size - len(data))
        if not part:
            raise OSError("unexpected EOF")
        data.extend(part)
    return bytes(data)


def socks_command(sock, command, host, target_port):
    sock.sendall(b"\x05\x01\x00")
    if exact(sock, 2) != b"\x05\x00":
        raise OSError("SOCKS authentication negotiation failed")
    sock.sendall(b"\x05" + bytes([command]) + b"\x00\x01" +
                 socket.inet_aton(host) + struct.pack("!H", target_port))
    response = exact(sock, 4)
    if response[:3] != b"\x05\x00\x00":
        raise OSError("SOCKS command failed: " + response.hex())
    if response[3] == 1:
        address = socket.inet_ntoa(exact(sock, 4))
    elif response[3] == 4:
        address = socket.inet_ntop(socket.AF_INET6, exact(sock, 16))
    elif response[3] == 3:
        address = exact(sock, exact(sock, 1)[0]).decode()
    else:
        raise OSError("invalid SOCKS address type")
    return address, struct.unpack("!H", exact(sock, 2))[0]


def fetch(proxy, origin, timeout):
    with socket.create_connection(("127.0.0.1", proxy), timeout=timeout) as sock:
        socks_command(sock, 1, "127.0.0.1", origin)
        sock.sendall(b"GET / HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n")
        response = http.client.HTTPResponse(sock)
        response.begin()
        if response.status != 200 or response.read() != PAYLOAD:
            raise OSError("HTTP response mismatch")
        return len(PAYLOAD)


def check_udp(proxy, origin, timeout):
    with socket.create_connection(("127.0.0.1", proxy), timeout=timeout) as control:
        relay_host, relay_port = socks_command(control, 3, "0.0.0.0", 0)
        if relay_host in ("0.0.0.0", "::"):
            relay_host = "127.0.0.1"
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sock:
            sock.settimeout(timeout)
            header = b"\x00\x00\x00\x01" + socket.inet_aton("127.0.0.1") + struct.pack("!H", origin)
            sock.sendto(header + UDP_PAYLOAD, (relay_host, relay_port))
            data, _ = sock.recvfrom(65535)
            if data != header + UDP_PAYLOAD:
                raise OSError("UDP response mismatch")


class OriginServer(http.server.ThreadingHTTPServer):
    request_queue_size = 128
    daemon_threads = True


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Length", str(len(PAYLOAD)))
        self.send_header("Connection", "close")
        self.end_headers()
        self.wfile.write(PAYLOAD)

    def log_message(self, *_):
        pass


def wait_port(process, listen, timeout):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if process.poll() is not None:
            raise RuntimeError(f"process exited with {process.returncode}")
        try:
            with socket.create_connection(("127.0.0.1", listen), timeout=0.25):
                return
        except OSError:
            time.sleep(0.1)
    raise RuntimeError(f"port {listen} did not become ready")


def meminfo(path):
    result = {}
    try:
        for line in pathlib.Path(path).read_text().splitlines():
            if ":" in line:
                key, value = line.split(":", 1)
                fields = value.strip().split()
                if len(fields) >= 2 and fields[1] == "kB":
                    result[key] = int(fields[0])
    except (OSError, ValueError):
        return {}
    return result


def sample(pid, phase):
    info = meminfo(f"/proc/{pid}/status")
    if "VmRSS" not in info:
        raise RuntimeError("proxy process disappeared while sampling")
    pss = meminfo(f"/proc/{pid}/smaps_rollup").get("Pss")
    return dict(phase=phase, rss_kib=info["VmRSS"], hwm_kib=info.get("VmHWM"),
                pss_kib=pss, system_available_kib=meminfo("/proc/meminfo").get("MemAvailable"))


def keypair(directory):
    key = directory / "x25519.pem"
    subprocess.run(["openssl", "genpkey", "-algorithm", "X25519", "-out", str(key)], check=True)
    private = subprocess.check_output(["openssl", "pkey", "-in", str(key), "-outform", "DER"])
    public = subprocess.check_output(["openssl", "pkey", "-in", str(key), "-pubout", "-outform", "DER"])
    def encode(data):
        return base64.urlsafe_b64encode(data[-32:]).decode().rstrip("=")
    return encode(private), encode(public)


def terminate(process):
    if process.poll() is None:
        process.terminate()
        try:
            process.wait(timeout=10)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait()


def summarize(report):
    samples = report["samples"]
    if not samples or report["emulated"]:
        return
    idle = [s for s in samples if s["phase"] == "idle"]
    pss_available = all(s["pss_kib"] is not None for s in samples)
    metric = "pss_kib" if pss_available else "rss_kib"
    report.update(metric=metric,
                  idle_median_kib=round(statistics.median(s[metric] for s in idle)) if idle else None,
                  idle_peak_kib=max((s[metric] for s in idle), default=None),
                  peak_kib=max(s[metric] for s in samples),
                  peak_rss_kib=max(s["rss_kib"] for s in samples),
                  peak_hwm_kib=max(s["hwm_kib"] or 0 for s in samples))
    report["within_target"] = (
        bool(idle) and report["idle_peak_kib"] <= 10 * 1024 and
        report["peak_kib"] <= 25 * 1024 and
        report["tcp_interop"] and report["udp_interop"] and
        report.get("completed_requests", 0) >= report["workers"] and
        not report.get("error"))


def run(args, report):
    with tempfile.TemporaryDirectory(prefix="flashco-router-") as tmp, contextlib.ExitStack() as stack:
        directory = pathlib.Path(tmp)
        httpd = OriginServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=httpd.serve_forever, daemon=True).start()
        stack.callback(httpd.server_close)
        stack.callback(httpd.shutdown)
        origin = httpd.server_address[1]
        udp = stack.enter_context(socket.socket(socket.AF_INET, socket.SOCK_DGRAM))
        udp.bind(("127.0.0.1", 0))
        udp.settimeout(0.2)
        udp_port = udp.getsockname()[1]
        stop_udp = threading.Event()
        def echo():
            while not stop_udp.is_set():
                try:
                    data, addr = udp.recvfrom(65535)
                    udp.sendto(data, addr)
                except socket.timeout:
                    pass
                except OSError:
                    break
        threading.Thread(target=echo, daemon=True).start()
        stack.callback(stop_udp.set)

        private, public = keypair(directory)
        node_id = str(uuid.uuid4())
        short_id = "0123456789abcdef"
        sni = "www.example.com"
        tls_port, xray_port, proxy_port = port(), port(), port()
        while len({tls_port, xray_port, proxy_port}) != 3:
            tls_port, xray_port, proxy_port = port(), port(), port()
        cert, key = directory / "cert.pem", directory / "key.pem"
        subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
                        "-subj", f"/CN={sni}", "-addext", f"subjectAltName=DNS:{sni}",
                        "-addext", "basicConstraints=critical,CA:TRUE",
                        "-addext", "keyUsage=critical,digitalSignature,keyCertSign",
                        "-addext", "extendedKeyUsage=serverAuth",
                        "-keyout", str(key), "-out", str(cert)], check=True, stdout=subprocess.DEVNULL,
                       stderr=subprocess.DEVNULL)
        def start(command, name, env=None):
            log = stack.enter_context(open(directory / f"{name}.log", "w+"))
            process = subprocess.Popen(command, stdout=log, stderr=subprocess.STDOUT, env=env)
            stack.callback(terminate, process)
            return process

        trusted_env = dict(os.environ, SSL_CERT_FILE=str(cert))
        tls = None if args.direct else start([args.tls_target, "-listen", f"127.0.0.1:{tls_port}",
                     "-cert", str(cert), "-key", str(key)], "tls")
        if tls is not None:
            wait_port(tls, tls_port, 10)
        xray_config = directory / "xray.json"
        xray_config.write_text(json.dumps({
            "log": {"loglevel": "info"},
            "inbounds": [{"listen": "127.0.0.1", "port": xray_port, "protocol": "vless",
                          "settings": {"clients": [{"id": node_id, "flow": "xtls-rprx-vision"}],
                                       "decryption": "none"},
                          "streamSettings": {"network": "raw", "security": "reality",
                                             "realitySettings": {"target": f"127.0.0.1:{tls_port}",
                                                                 "serverNames": [sni], "privateKey": private,
                                                                 "shortIds": [short_id]}}}],
            "outbounds": [{"protocol": "freedom", "settings": {"finalRules": [
                {"action": "allow", "network": "tcp", "ip": ["127.0.0.1/32"], "port": origin},
                {"action": "allow", "network": "udp", "ip": ["127.0.0.1/32"], "port": udp_port},
                {"action": "block", "network": "tcp,udp"}
            ]}}]
        }))
        xray = None if args.direct else start([args.xray, "run", "-config", str(xray_config)], "xray", trusted_env)
        try:
            if xray is not None:
                wait_port(xray, xray_port, 20)
            config = directory / "config.json"
            config.write_text(json.dumps({
                "mixed-port": proxy_port, "ipv6": False, "mode": "rule", "log-level": "warning",
                "dns": {"enable": False}, "proxies": [
                    {"name": "local-xray", "type": "vless", "server": "127.0.0.1", "port": xray_port,
                     "uuid": node_id, "network": "tcp", "tls": True, "servername": sni,
                     "client-fingerprint": "chrome", "flow": "xtls-rprx-vision", "udp": True,
                     "packet-encoding": "xudp", "reality-opts": {"public-key": public, "short-id": short_id,
                                                                  "support-x25519mlkem768": True}}
                ], "rules": ["MATCH,DIRECT" if args.direct else "MATCH,local-xray"]
            }))
            command = (["qemu-mipsel"] if args.emulated else []) + [args.binary, "-d", str(directory), "-f", str(config)]
            subprocess.run(command + ["-t"], check=True, timeout=60)
            core = start(command, "core")
            wait_port(core, proxy_port, 60)
            timeout = 30 if args.emulated else 15
            samples = report["samples"]
            if not args.emulated:
                for _ in range(10):
                    samples.append(sample(core.pid, "idle"))
                    time.sleep(1)
            if not args.direct:
                reference_port = port()
                reference_config = directory / "reference.json"
                reference_config.write_text(json.dumps({
                    "log": {"loglevel": "info"},
                    "inbounds": [{"listen": "127.0.0.1", "port": reference_port,
                                  "protocol": "socks", "settings": {"udp": True}}],
                    "outbounds": [{"protocol": "vless",
                                   "settings": {"vnext": [{"address": "127.0.0.1", "port": xray_port,
                                               "users": [{"id": node_id, "encryption": "none",
                                                          "flow": "xtls-rprx-vision"}]}]},
                                   "streamSettings": {"network": "raw", "security": "reality",
                                                      "realitySettings": {"fingerprint": "chrome",
                                                                          "serverName": sni,
                                                                          "password": public,
                                                                          "shortId": short_id}}}]
                }))
                reference = start([args.xray, "run", "-config", str(reference_config)],
                                  "reference", trusted_env)
                wait_port(reference, reference_port, 20)
                # REALITY's target-record probes may take up to 10 seconds.
                time.sleep(11)
                fetch(reference_port, origin, 30)
                report["reference_tcp"] = True
                check_udp(reference_port, udp_port, 30)
                report["reference_udp"] = True
                terminate(reference)
            fetch(proxy_port, origin, timeout)
            report["tcp_interop"] = True
            check_udp(proxy_port, udp_port, timeout)
            report["udp_interop"] = True
            if args.emulated:
                report["note"] = "QEMU user-mode smoke test only; host RSS is not target RSS."
                return
            deadline = time.monotonic() + args.seconds
            def load():
                count = 0
                transferred = 0
                while time.monotonic() < deadline:
                    transferred += fetch(proxy_port, origin, timeout)
                    count += 1
                    time.sleep(0.02)
                return count, transferred
            with concurrent.futures.ThreadPoolExecutor(max_workers=args.workers) as pool:
                tasks = [pool.submit(load) for _ in range(args.workers)]
                while any(not task.done() for task in tasks):
                    samples.append(sample(core.pid, "load"))
                    time.sleep(0.2)
                results = [task.result() for task in tasks]
            report["completed_requests"] = sum(x[0] for x in results)
            report["transferred_bytes"] = sum(x[1] for x in results)
            if report["completed_requests"] < args.workers:
                raise RuntimeError("insufficient successful traffic")
            for _ in range(5):
                samples.append(sample(core.pid, "recovery"))
                time.sleep(1)

        except Exception:
            for name in ("xray", "reference", "core", "tls"):
                path = directory / f"{name}.log"
                if path.exists():
                    print(f"--- {name} log ---\n{path.read_text(errors='replace')[-8000:]}", flush=True)
            raise


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", required=True, type=lambda s: str(pathlib.Path(s).resolve()))
    parser.add_argument("--xray", type=lambda s: str(pathlib.Path(s).resolve()))
    parser.add_argument("--report", required=True, type=pathlib.Path)
    parser.add_argument("--tls-target", type=lambda s: str(pathlib.Path(s).resolve()))
    parser.add_argument("--emulated", action="store_true")
    parser.add_argument("--direct", action="store_true", help="unencrypted direct-routing baseline; not a VPN test")
    parser.add_argument("--seconds", type=int, default=30)
    parser.add_argument("--workers", type=int, default=16)
    args = parser.parse_args()
    if not args.direct and (not args.xray or not args.tls_target):
        parser.error("--xray and --tls-target are required unless --direct is selected")
    if args.seconds <= 0 or args.workers <= 0:
        parser.error("seconds and workers must be positive")
    report = {"architecture": os.uname().machine, "emulated": args.emulated,
              "route": "DIRECT" if args.direct else "VLESS_REALITY",
              "reference_tcp": None if args.direct else False,
              "reference_udp": None if args.direct else False,
              "tcp_interop": False, "udp_interop": False, "samples": [],
              "idle_limit_kib": 10240, "peak_limit_kib": 25600, "workers": args.workers,
              "load_seconds": args.seconds}
    try:
        run(args, report)
    except Exception as error:
        report["error"] = str(error)
        raise
    finally:
        summarize(report)
        args.report.parent.mkdir(parents=True, exist_ok=True)
        args.report.write_text(json.dumps(report, indent=2) + "\n")
        print(json.dumps({k: v for k, v in report.items() if k != "samples"}, indent=2))
    if not args.emulated and not report.get("within_target"):
        raise SystemExit("Native memory target exceeded; see report. Device measurements remain required.")


if __name__ == "__main__":
    main()
