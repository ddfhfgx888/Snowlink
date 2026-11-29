# snowlink

[中文](#中文) | [English](#english)

---

> **免责声明 / Disclaimer**
>
> 本项目为网络传输协议研究与工程实验项目。抗审查与连通性表现仅为作者个人网络环境下的观察与测试结果，**不作任何可用性或抗封锁保证**。请严格遵守您所在国家或地区的法律法规，一切使用后果由使用者自行承担。
>
> This project is a network transport protocol research and engineering project. Any censorship-resistance or connectivity observations reflect only tests in the author's personal network environment; **no guarantee of availability or bypass effectiveness is made**. Users are solely responsible for complying with all applicable local laws and regulations.

---

<a id="中文"></a>
## 中文

### 简介

**snowlink** 是一个自研的通用加密代理传输协议及 Go monorepo，采用**外层标准 TLS（服务端真实证书）+ 隧道内绑定会话的认证令牌**（AnyTLS 风格），未通过认证的访问者直接透传至伪装站点；同时在同一节点内集成 **TCP (TLS) 与 UDP (QUIC)** 双通道承载，并提供配套服务端、一键交互式安装脚本、自适应订阅服务以及主流代理内核与客户端的补丁套件。

### 核心特性

- **TCP / UDP 双通道统一节点**：单条 `snowlink://` 链接同时包含 TCP 与 UDP（QUIC）端口（支持同端口监听），IPv4 / IPv6 可通过 `alt=` 合并为同一节点。
- **三种传输模式（`udpmode`）**：
  - `auto`（默认）：TCP 优先，后台周期探测 UDP；仅当 UDP 实测显著快于 TCP（≥ 2× 且丢包 < 25%，或 TCP 不可用）时将新流切至 UDP，UDP 异常时约 2 秒内回退 TCP，带抖动保护与可选 `split=1` 分流。
  - `off`（别名 `tcp`）：仅使用 TCP 通道。
  - `force`（别名 `udp`）：优先强制使用 QUIC/UDP，仅在 UDP 不可达时回退 TCP。
- **UDP 端口跳跃（Hysteria 2 风格）**：支持 `udp=443,20000-20100` 端口段，默认每 30 秒随机切换本地与远端端口（`hop=` 可调间隔或 `hop=0` 关闭），服务端自动管理 `iptables`/`ip6tables` REDIRECT 规则。
- **QUIC DATAGRAM（RFC 9221）**：UDP 关联在 QUIC 通道上优先走不可靠数据报（避免丢包队头阻塞），超大报文自动回退流传输；支持 BBR（弱网容忍丢包档位）与 Brutal（按 `up`/`down` 带宽）。
- **自动申请与续期证书（ACME）**：内置 Let's Encrypt / ZeroSSL 自动证书（支持 TLS-ALPN-01、HTTP-01、Cloudflare DNS-01），续期热加载不断连；无域名时支持自签名证书 + SPKI SHA-256 指纹固定（`pin=`）。
- **自适应订阅链接**：服务端内置 HTTPS 订阅端点，根据客户端 `User-Agent` 或 `?target=clash|singbox|v2ray|plain` 自动输出 mihomo YAML、sing-box/snowbox JSON 或 Base64 `snowlink://` 列表。
- **伪装站回落**：未通过认证的 TLS 连接原样转发至 `cover.upstream`（如本机 nginx）。

### 快速开始

#### 1. 服务端一键交互式安装（Linux）

```sh
wget -O install.sh https://github.com/ddfhfgx888/snowlink/releases/latest/download/snowlink-install.sh
less install.sh          # 建议安装前先查阅脚本内容
sudo bash install.sh     # 启动交互式菜单；安装后可直接运行 snowlink 管理
```

安装完成后，在菜单中选择「节点信息」即可获取 `snowlink://` 分享链接、自适应订阅 URL 以及二维码（若安装了 `qrencode`）。详细服务端配置、ACME、端口跳跃及手动部署说明见 [`server/README.md`](server/README.md)。

#### 2. 客户端用法

从 GitHub Releases 下载对应平台的定制版客户端或内核（附带 `SHA256SUMS` 校验文件）：

- **Windows / macOS（v2rayN）**：下载 `v2rayN-snowlink-*` 压缩包解压运行，直接剪贴板导入 `snowlink://` 或订阅链接，支持内置 Snowlink 编辑窗口及 `snowbox` / `snowxray` / `mihomo` 三内核。
- **Android（v2rayNG）**：安装 `v2rayNG-snowlink-*.apk`（内含定制 `libv2ray.aar`），导入 `snowlink://` 或订阅链接。
- **Windows / macOS / Linux（Clash Verge Rev）**：使用定制版 Clash Verge Rev 或通过 `tools/replace-core/` 替换 `mihomo` 内核，导入自适应订阅链接（自动识别为 Clash YAML）。
- **OpenWrt / OpenClash**：使用 `tools/replace-core/replace-core-linux.sh` 或参考 [`forks/openclash/README.md`](forks/openclash/README.md) 替换 `clash_meta` 内核并关闭 Smart 模式。

### 支持的客户端矩阵

| 客户端 / 内核 | 平台 | 协议支持方式 | 传输模式 / 端口跳跃 / 订阅 | 许可证 |
|---|---|---|---|---|
| **snowlink-server** | Linux (amd64/arm64) | 原生服务端 | 全特性 | Apache-2.0 |
| **mihomo**（定制内核） | Linux / macOS / Windows / Android / OpenWrt (11 平台) | `forks/mihomo/` 补丁 | 全支持（YAML + `uri:`） | GPL-3.0 |
| **snowbox**（sing-box 衍生） | Linux / macOS / Windows / Android / OpenWrt (11 平台) | `forks/sing-box/` 补丁 | 全支持（JSON + Clash API） | GPL-3.0-or-later |
| **snowxray**（Xray-core 定制） | Linux / macOS / Windows / Android / OpenWrt (11 平台) | `forks/xray/` 补丁 | 全支持（JSON + Android protect） | MPL-2.0 |
| **v2rayN**（定制 GUI） | Windows (x64) / macOS (x64, arm64) | `forks/v2rayn/` 补丁 | 完整编辑页 + 导入/导出 + 订阅 | GPL-3.0 |
| **v2rayNG**（定制 GUI） | Android (arm64-v8a, armeabi-v7a, x86_64) | `forks/v2rayng/` 补丁 | Compose 编辑页 + 导入/导出 + 订阅 | GPL-3.0 |
| **Clash Verge Rev**（定制 GUI） | Windows / macOS / Linux | `forks/clash-verge/` 补丁 | URI 解析 + 内置定制 mihomo + 订阅 | GPL-3.0 |
| **OpenClash** | OpenWrt (amd64/arm64/armv7/mips/mipsle) | `forks/openclash/` 指南 + 定制 mihomo | 替换 `clash_meta` + 订阅 | MIT（内核 GPL-3.0） |

### 从源码构建

前置依赖：**Go 1.26+**（`go.mod` 会自动管理 toolchain）、`git`、`bash`。

```sh
# 1. 运行核心单元测试与端到端测试
go test ./...

# 2. 构建服务端二进制（Linux amd64）
GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o snowlink-server ./cmd/snowlink-server

# 3. 拉取上游源码并打上 snowlink 补丁，构建三大内核
sh forks/fetch.sh mihomo sing-box xray
sh forks/build.sh mihomo
sh forks/build.sh sing-box
sh forks/build.sh xray
```

更多文档：
- 协议规格：[`docs/SPEC.md`](docs/SPEC.md)
- Go 客户端内核稳定 API：[`API.md`](API.md)
- 设计取舍：[`DESIGN-CHOICES.md`](DESIGN-CHOICES.md)
- 沙箱与实测基准：[`BENCHMARK.md`](BENCHMARK.md)
- 服务端完整手册：[`server/README.md`](server/README.md)
- 第三方许可证声明：[`THIRD_PARTY.md`](THIRD_PARTY.md)

---

<a id="english"></a>
## English

### Overview

**snowlink** is an experimental encrypted proxy transport protocol and Go monorepo built around **standard outer TLS (with the server's own certificate) + an in-tunnel session-bound authentication token** (AnyTLS-style). Unauthenticated visitors are transparently proxied to a cover website. Each node unifies **TCP (TLS) and UDP (QUIC)** carriers behind a single share URI, accompanied by a standalone Linux server, an interactive one-command installer, an adaptive subscription endpoint, and patch sets for major proxy cores and GUI clients.

### Key Features

- **Unified TCP/UDP Dual-Channel Node**: One `snowlink://` URI carries both TCP and UDP (QUIC) ports (which may share the same port number), with optional `alt=` for dual-stack IPv4/IPv6.
- **Three Transport Modes (`udpmode`)**:
  - `auto` (default): TCP-first with background UDP probing; routes new streams to UDP only when UDP is measurably faster (≥ 2× with < 25% loss, or when TCP fails), falls back to TCP within ~2 s on blackhole, with flap-guard protection and optional `split=1`.
  - `off` (alias `tcp`): TCP carrier only.
  - `force` (alias `udp`): Prefer QUIC/UDP; falls back to TCP only if UDP cannot connect.
- **UDP Port Hopping (Hysteria 2 style)**: Port ranges such as `udp=443,20000-20100` enable 30 s port hopping by default (`hop=` overrides interval; `hop=0` disables). The server automatically manages `iptables`/`ip6tables` REDIRECT rules.
- **QUIC DATAGRAM (RFC 9221)**: UDP associations use unreliable QUIC datagrams to eliminate head-of-line blocking on lossy links, falling back to streams for oversized payloads; supports loss-tolerant BBR and bandwidth-paced Brutal (`up`/`down`).
- **Automatic TLS via ACME**: Built-in Let's Encrypt / ZeroSSL issuance and zero-downtime renewal (TLS-ALPN-01, HTTP-01, Cloudflare DNS-01), plus self-signed certificate support with SPKI SHA-256 pinning (`pin=`).
- **Adaptive Subscription Endpoint**: One HTTPS URL serves mihomo YAML, sing-box/snowbox JSON, or Base64 `snowlink://` lists based on `User-Agent` or `?target=clash|singbox|v2ray|plain`.
- **Cover Site Fallback**: Unauthenticated TLS traffic is forwarded verbatim to `cover.upstream` (e.g., local nginx).

### Quick Start

#### 1. Server One-Command Installer (Linux)

```sh
wget -O install.sh https://github.com/ddfhfgx888/snowlink/releases/latest/download/snowlink-install.sh
less install.sh          # Inspect before running
sudo bash install.sh     # Interactive menu; run `snowlink` afterwards to manage
```

See [`server/README.md`](server/README.md) for manual deployment, ACME configuration, port hopping, and subscription options.

#### 2. Clients

Download prebuilt clients or custom cores (verified via `SHA256SUMS`) from GitHub Releases:

- **v2rayN (Windows / macOS)**: Extract `v2rayN-snowlink-*`, import `snowlink://` or subscription URLs directly. Includes full Snowlink editor and `snowbox` / `snowxray` / `mihomo` cores.
- **v2rayNG (Android)**: Install `v2rayNG-snowlink-*.apk` (bundled with custom `libv2ray.aar`).
- **Clash Verge Rev (Windows / macOS / Linux)**: Use the custom Clash Verge Rev build or replace the `mihomo` sidecar via `tools/replace-core/`, then import the adaptive subscription URL.
- **OpenWrt / OpenClash**: Replace `clash_meta` using `tools/replace-core/replace-core-linux.sh` or follow [`forks/openclash/README.md`](forks/openclash/README.md) (disable Smart mode).

### Supported Client Matrix

| Client / Core | Platforms | Integration | License |
|---|---|---|---|
| **snowlink-server** | Linux (amd64, arm64) | Native server | Apache-2.0 |
| **mihomo** (patched) | Linux / macOS / Windows / Android / OpenWrt (11 targets) | `forks/mihomo/` patches | GPL-3.0 |
| **snowbox** (sing-box derivative) | Linux / macOS / Windows / Android / OpenWrt (11 targets) | `forks/sing-box/` patches | GPL-3.0-or-later |
| **snowxray** (Xray-core patched) | Linux / macOS / Windows / Android / OpenWrt (11 targets) | `forks/xray/` patches | MPL-2.0 |
| **v2rayN** (patched) | Windows x64, macOS x64/arm64 | `forks/v2rayn/` patches | GPL-3.0 |
| **v2rayNG** (patched) | Android (arm64-v8a, armeabi-v7a, x86_64) | `forks/v2rayng/` patches | GPL-3.0 |
| **Clash Verge Rev** (patched) | Windows, macOS, Linux | `forks/clash-verge/` patches | GPL-3.0 |
| **OpenClash** | OpenWrt (amd64/arm64/armv7/mips/mipsle) | `forks/openclash/` + patched mihomo | MIT (core GPL-3.0) |

### Building from Source

Requirements: **Go 1.26+**, `git`, `bash`.

```sh
# Run unit & e2e tests
go test ./...

# Build Linux amd64 server
GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o snowlink-server ./cmd/snowlink-server

# Fetch pinned upstreams, apply patches, and build proxy cores
sh forks/fetch.sh mihomo sing-box xray
sh forks/build.sh mihomo
sh forks/build.sh sing-box
sh forks/build.sh xray
```

### Documentation

- Protocol Specification: [`docs/SPEC.md`](docs/SPEC.md)
- Stable Go Client API: [`API.md`](API.md)
- Design Choices: [`DESIGN-CHOICES.md`](DESIGN-CHOICES.md)
- Benchmarks & Measurements: [`BENCHMARK.md`](BENCHMARK.md)
- Server Guide: [`server/README.md`](server/README.md)
- Security Policy: [`SECURITY.md`](SECURITY.md)
- Contributing Guide: [`CONTRIBUTING.md`](CONTRIBUTING.md)

### License

The snowlink core is licensed under the **Apache License 2.0** ([`LICENSE`](LICENSE)). Patches under `forks/` follow their respective upstream licenses (GPL-3.0, GPL-3.0-or-later, MPL-2.0, MIT). See [`THIRD_PARTY.md`](THIRD_PARTY.md) for complete attribution and compliance details.
