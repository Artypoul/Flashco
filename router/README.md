# Flashco Router Micro — KN-1112

Firmware-independent Linux userspace executable. Target: Keenetic Start KN-1112 (MIPS32 little-endian, soft-float, 128 MiB RAM). No Flutter or desktop IPC. The engine is sourced from the tracked tree in this repository; the historical directory and import names stay for application compatibility. This project retains the GPL-3.0 license and original upstream copyright and attribution notices. The initial source was the Flashco v0.9.3 core pin `024245dc72bc92f48237f865119afe0cd53ac9e6`.

## Build and verification

```sh
bash router/build.sh kn1112
CGO_ENABLED=0 go -C core test -mod=readonly -tags router_micro ./cmd/router
bash router/build.sh native
```

Use Go 1.27.1, Bash, gzip, GNU binutils. The router target sets GOOS=linux, GOARCH=mipsle, GOMIPS=softfloat and CGO_ENABLED=0. It strips symbols and omits the with_gvisor tag. The CI artifact `flashco-router-kn1112` contains the raw and gzip-compressed executable, size report, SHA256 sums and examples. Verify SHA256 before use. The compressed download size is not the installed flash footprint.

The micro parser accepts VLESS, DIRECT, DNS, REJECT and REMATCH; the normal build keeps its original parser. The initial profile accepts up to 32 static nodes, 16 groups and 512 rules in a file no larger than 1 MiB. Remote providers, GeoIP/GeoSite rules, external REST controller, TUN and automatic firewall configuration are deliberately not supported. Group fallback can be configured from static nodes. Use the PasarGuard node values in the sample or an equivalent compatible YAML; automatic subscription downloads/refresh and LuCI packaging are not included yet. VLESS over RAW/TCP with REALITY/Vision and XUDP is the tested scenario intended by CI; other transport variants are not claimed verified.

The default Go soft memory limit is 24 MiB, GOGC=50 and GOMAXPROCS=1. These can be overridden with environment variables. There is no hard RSS limit, and socket buffers, kernel memory, connection counts and unused dependencies still require measurement. Core operation is not a full router firmware or an automatic firewall installer.

## Run

On a compatible Linux system with sufficient storage, copy the raw executable to a writable executable filesystem, configure a private directory with mode 0700, and fill out the sample with your own node values. Never commit the subscription URL, UUID, key material or real endpoint configuration.

```sh
chmod 700 ./flashco-router-kn1112
./flashco-router-kn1112 -v
./flashco-router-kn1112 -d ./state -f ./config.yaml -t
./flashco-router-kn1112 -d ./state -f ./config.yaml
```

The example binds a mixed HTTP/SOCKS port only to 127.0.0.1 and does not alter firewall or routes. For a transparent deployment, use an IPv4 TPROXY port and configure firewall/policy routing separately with a restricted LAN ingress policy, exclusions for local management and the VPN endpoint, and an explicit IPv6/DNS policy. Do not expose the listener to WAN. TPROXY requires kernel support and permissions. The build does not install or modify OpenWrt/KeeneticOS. The original KeeneticOS ability to execute this binary and the installed firmware/kernel compatibility have not been verified. KN-1112's split flash layout requires checking actual free persistent space before installing; never write a firmware partition or use tmpfs for permanent installation.

## Memory and compatibility tests

The router workflow builds the executable, validates ELF architecture and runs native Linux amd64 TCP + UDP against a temporary Xray server (VLESS, REALITY, Vision), with synthetic credentials and a local TLS target. Native samples include PSS, RSS, lifetime RSS high-water mark, and available system RAM; 10 seconds idle, 30 seconds with 16 concurrent TCP workers, and 5 seconds recovery. The gate compares PSS if available, otherwise RSS, against 10 MiB idle peak and 25 MiB peak. A failed gate does not erase the binary artifact or the report. The MIPS user-mode QEMU smoke test verifies executable startup and local interop, but QEMU host RSS **is not** actual router RAM.

On the KN-1112 itself, run the sampling script with the process PID, e.g.:

```sh
sh measure-memory.sh PID 60 idle > idle.csv
sh measure-memory.sh PID 300 load > load.csv
sh measure-memory.sh PID 60 recovery > recovery.csv
```

Generate traffic from LAN client devices during the load period, not on the router. Measure actual link throughput, packet loss, connection counts, PSS/RSS, MemAvailable and OOM events. Test at least 1, 16, 64 concurrent connections, 24–72 h, WAN reconnect and DNS/IPv6 policy. Repeat with the reference build if comparing optimizations. Report the exact firmware version, hardware revision, config (with secrets removed), executable SHA256 and load profile. A native CI pass alone does not establish the 10/25 MiB limits on physical hardware.

Target compressed executable size: 5 MiB. Actual compressed and raw byte counts are reported by CI, not presumed to meet that target.

### First build evidence (2026-12-01)

[Run 46661008506](https://github.com/Artypoul/Flashco/actions/runs/46661008506), source head `a6145c70e93b6239074b012a49c0f2e8ec8a9da0`: source/configuration checks, MIPS compilation, artifact upload and native compilation passed. The ELF is static MIPS32 LE soft-float; 41,812,123 raw bytes and 13,030,279 gzip bytes exceed the router's storage target. Native and QEMU VLESS/REALITY interop failed before memory sampling (connection deadline/remote closed). QEMU version and configuration validation passed; no real hardware memory result. The failure does not establish whether the fixture or protocol is at fault. 109 linked module dependencies remain; a transport-only design is needed for meaningful size reduction. Do not install on KN-1112. No merge or device modifications.

The follow-up benchmark records native idle before interop, adds an explicitly labelled DIRECT baseline, and tests ML-KEM-capable REALITY against the pinned modern Xray. DIRECT measurements do not establish encrypted-tunnel memory consumption. The follow-up results must be checked independently.

### Follow-up diagnosis

Run [46663165288](https://github.com/Artypoul/Flashco/actions/runs/46663165288), head `1bd73f715eed37d40371fbe0373bb4e6f3600bf0`: native DIRECT TCP/UDP smoke passed; 16-worker load failed; native DIRECT PSS idle 30,812 KiB, peak observed 33,888 KiB; VPN-configured idle 28,560 KiB before failed interop. QEMU VLESS interop failed. Xray 26.11.9's REALITY server requires X25519MLKEM768 in ClientHello; omission is one confirmed incompatibility. Enabling it in the test alone did not resolve all failures. The old OpenSSL target is replaced by a concurrent local Go TLS 1.3 server with an isolated trusted test CA, and the same Xray binary is used as a positive-control client (TCP and UDP). New router configs default to ML-KEM while explicit legacy false remains respected. HTTP origin backlog increased and requests paced; test failures remain fatal. No production server or physical hardware access. New run not yet verified.


### Transport-only candidate

`bash router/build-transport.sh kn1112` builds an experimental alternative entry point at `core/cmd/routertransport`. It reuses the tracked VLESS/Vision/REALITY, TCP/UDP relay and TPROXY implementation, but does not intentionally link the universal config/executor or protocol adapter dispatcher. The `router_transport` build restricts the existing tunnel's UDP NAT table to 64 sessions, UDP queue to 16 packets per worker, sender queue to four packets, and defaults to one UDP worker (on GOMAXPROCS=1). TCP forwarding admits up to 64 concurrent sessions (configurable 1–128). These are admission limits, not hard bounds on total RAM. GOMEMLIMIT defaults to 16 MiB and GOGC to 50. The dedicated workflow checks dependency exclusion, the 5 MiB compressed target, native memory and real Xray interoperability.

The transport candidate uses a strict static YAML subset: RAW/TCP VLESS with authenticated REALITY and XUDP, optional Vision, DIRECT/REJECT, static select (first node) or fallback (dial-time failover only) groups, and a mandatory final MATCH rule. DOMAIN, DOMAIN-SUFFIX, IP-CIDR and SRC-IP-CIDR are supported; domain rules require hostname metadata and are not an automatic transparent DNS/sniffing solution. IPv6, remote providers, local DNS server, TUN, other protocols and controller APIs are not supported. An explicit `support-x25519mlkem768: false` is honored for legacy nodes; modern profiles default true. No automatic subscription import is implemented. Firewall policy, persistent storage, package integration, and physical-device verification remain required. Do not treat artifacts as installable on KeeneticOS or deploy without successful interoperability, size and memory verification.
