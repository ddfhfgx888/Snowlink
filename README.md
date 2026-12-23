<div align="center">

# ❄️ Snowlink

**像普通 HTTPS / HTTP/3 网站一样的自建代理协议**<br>
TCP / UDP 单节点自动切换 · 弱网 Hysteria 2 式加速 · 一条命令建站 · 全平台现成客户端

**A self-hosted proxy protocol camouflaged as an ordinary HTTPS / HTTP/3 website**<br>
Automatic TCP/UDP failover · Hysteria 2-style lossy-line acceleration · One-command server setup · Ready-made clients

<p>
  <a href="https://github.com/ddfhfgx888/Snowlink/releases/latest"><img src="https://img.shields.io/github/v/release/ddfhfgx888/Snowlink?include_prereleases&style=flat-square&color=0ea5e9" alt="Release"></a>
  <a href="https://github.com/ddfhfgx888/Snowlink/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/ddfhfgx888/Snowlink/ci.yml?branch=main&style=flat-square&label=CI" alt="CI"></a>
  <a href="go.mod"><img src="https://img.shields.io/badge/Go-1.26%2B-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go 1.26+"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache--2.0-22c55e?style=flat-square" alt="Apache-2.0"></a>
</p>

<p>
  <a href="#-核心优势">核心优势</a> ·
  <a href="#-服务端安装30-秒上手">服务端安装</a> ·
  <a href="#-客户端下载与操作">客户端操作</a> ·
  <a href="#-日常管理与常用技巧">日常管理</a> ·
  <a href="#-技术与开发文档">技术文档</a> ·
  <a href="#english">English</a> ·
  <a href="https://github.com/ddfhfgx888/Snowlink/releases/latest"><strong>立即下载 ↗</strong></a>
</p>

</div>

---

<a id="中文"></a>

## ✨ 核心优势

- **🔒 真网站级伪装，抗封锁更强**：使用服务端自有真实证书承载标准 TLS，认证完全在加密隧道内完成。未携带密钥的访问或主动探测在 TCP（HTTP/1.1 & HTTP/2）与 QUIC（原生 HTTP/3）上都会直接看到正常伪装网站；不借用第三方握手特征，在针对 REALITY 的定向封锁中具备更强隐蔽性。
- **⚡ 单节点双通道，好线快、差线稳**：同一条 `snowlink://` 链接同时包含 TCP（TLS）与 UDP（QUIC）两条通道。默认 TCP 优先，UDP 明显更快或 TCP 受阻时自动切换，UDP 被限速/阻断时约 **2 秒内自动退回 TCP**，彻底告别频繁手动换节点。
- **🚀 高吞吐、超低占用，入门 VPS 轻松跑满**：优质线路下 TCP 吞吐与满载响应优于 VLESS + REALITY；1 核服务端跑 **586 Mbit/s** 仅占约 **10% CPU、13–23 MB 内存**；国内移动真实链路实测 8 并发约 **730–770 Mbit/s**；高丢包弱网自动启用 QUIC BBR / Brutal 与端口跳跃加速（详见 [`BENCHMARK.md`](BENCHMARK.md)）。
- **🪄 一条命令部署，自动证书 + 自适应订阅**：交互式安装脚本自动申请免费证书（Let's Encrypt / ZeroSSL）并热续期，自动输出节点链接、二维码和**单一自适应订阅地址**——按客户端自动返回 Clash / sing-box / v2rayN 格式。
- **📦 主流客户端开箱即用，支持一键换核**：直接提供 Windows、macOS、Linux、Android 定制客户端及三大内核（mihomo / snowbox / snowxray），与官方版共存互不冲突；已有 OpenClash、Clash Verge 等也可一键替换内核接入。

> [!NOTE]
> Snowlink 已由作者在中国大陆境内经真实 GFW 环境验证可正常使用。实际连通性与速度因地区、运营商和线路条件而异；请遵守所在地法律法规，合理合规使用。

### 一眼看懂对比

| 特性 | **Snowlink** | AnyTLS | VLESS + REALITY | Hysteria 2 |
|---|:---:|:---:|:---:|:---:|
| **外层伪装** | 自有证书 TLS + 原生 HTTP/3 & H2 伪装回落 | 自有证书 TLS + 回落站 | 借用他人握手（受定向封锁波影响） | QUIC/HTTP3 伪装 |
| **传输通道** | **TCP + UDP 双通道自动切换** | 仅 TCP | 仅 TCP | 仅 UDP（QUIC） |
| **优质线路性能** | **高吞吐、低带载延迟（优于 REALITY）** | 高吞吐、低开销 | 良好（满载延迟略高） | 优秀（依赖 UDP） |
| **UDP 被封 / 限速** | **自动留在或退回 TCP** | 不受影响 | 不受影响 | 无法使用 |
| **丢包 / 高延迟弱网** | **自动切 QUIC（BBR / Brutal + 端口跳跃）** | 明显降速 | 明显降速 | 强项 |
| **游戏 / 语音 UDP** | **QUIC DATAGRAM 无队头阻塞** | UDP over TCP | UDP over TCP | QUIC DATAGRAM |
| **域名要求** | 推荐（自动签免费证书）；也支持自签名 + 指纹 | 推荐 | **不需要** | 推荐 |

---

## 🚀 服务端安装（30 秒上手）

**准备条件**：一台境外 Linux VPS（1 核 1G 内存足够）。推荐准备一个已解析到服务器 IP 的域名用于自动申请免费证书（没有域名也可以在安装菜单中选择自签名证书模式）。

### 第一步：运行一键安装脚本

```sh
wget -O install.sh https://github.com/ddfhfgx888/Snowlink/releases/latest/download/snowlink-install.sh
sudo bash install.sh
```

> 建议运行前可用 `less install.sh` 查看脚本内容；菜单默认中文，输入 `l` 可切换英文。

### 第二步：按菜单 3 步完成配置

1. 在交互菜单中选择 **「1. 一键推荐安装」**。
2. 按提示输入域名（或选择自签名模式），脚本自动完成证书申请、伪装回落、防火墙与系统服务配置。
3. 安装完成后进入 **「节点信息」**，直接复制：
   - **自适应订阅链接**（最推荐，主流客户端直接粘贴即可）
   - **`snowlink://` 分享链接** 或终端二维码（安装了 `qrencode` 时显示）

> 需要手动部署、Cloudflare DNS-01 泛域名证书、UDP 端口跳跃、出站 ACL 或 Prometheus 监控？请查看 [`server/README.md`](server/README.md)。

---

## 📱 客户端下载与操作

前往 **[Releases 最新版本](https://github.com/ddfhfgx888/Snowlink/releases/latest)** 下载对应平台安装包（每次发布均附带 `SHA256SUMS` 校验文件）：

| 平台 | 推荐客户端 | 下载文件名 | 状态 |
|---|---|---|---|
| **Windows** | v2rayN Snowlink / FlClash Snowlink / Clash Verge Snowlink | `v2rayN-snowlink-win-x64.zip`<br>`FlClash-Snowlink_*-windows-amd64-*`<br>`Clash.Verge.Snowlink_*_x64-setup.exe` | 已测试 |
| **macOS** | FlClash Snowlink / v2rayN Snowlink / Clash Verge Snowlink | `FlClash-Snowlink_*.dmg`<br>`v2rayN-snowlink-osx-{arm64,x64}.zip`<br>`Clash.Verge.Snowlink_*.dmg` | 已测试（未签名） |
| **Android** | FlClash Snowlink / v2rayNG Snowlink | `FlClash-Snowlink_*.apk`<br>`v2rayNG_*.apk` | 已测试 |
| **Linux** | Clash Verge Snowlink | `Clash.Verge.Snowlink_*.deb` | 已构建 |
| **OpenWrt** | OpenClash + 定制 mihomo 内核 | `mihomo-linux-*` | x86_64 已实测，全架构已构建 |

> [!NOTE]
> 上表的“已测试”来自 v0.2.1 及以前。v0.3.0 把所有客户端移到了最新上游，编译与内核联通测试通过，界面和真机尚未重新测试。其中 FlClash 的内核从 mihomo 换成了 Concord，建议先在一台设备上试用。

> [!TIP]
> **macOS 首次打开提示「无法验证开发者」**：安装包未进行苹果商业签名，首次请 **右键应用 → 打开**，或在终端执行一次：
> ```sh
> xattr -cr /Applications/<应用名>.app
> ```

### 客户端 3 步开始使用

1. **安装并打开客户端**：所有定制版均可与官方原版共存，且已关闭会覆盖内核的自动更新。
2. **导入节点（二选一）**：
   - **订阅导入（推荐）**：在客户端订阅管理中直接粘贴服务端的**自适应订阅地址**并更新，自动下发完整分流规则与节点。
   - **单节点导入**：复制 `snowlink://...` 链接或直接扫描服务端生成的二维码。
3. **开启代理**：选中节点后开启「系统代理」或「TUN / VPN 模式」即可上网。

### 已有客户端？一键替换内核接入

如果你已经在使用 **OpenClash、Clash Verge Rev、Mihomo Party、Clash Nyanpasu、nikki、ShellCrash** 等客户端，可以直接用仓库自带的一键换核脚本升级为支持 Snowlink 的 mihomo 内核（自动备份原内核，支持一键还原）：

- 使用方法与脚本说明 → [`tools/replace-core/README.md`](tools/replace-core/README.md)
- OpenWrt / OpenClash 专项说明（需关闭 Smart 内核模式）→ [`forks/openclash/README.md`](forks/openclash/README.md)

---

## ⚙️ 日常管理与常用技巧

| 场景 | 操作方式 |
|---|---|
| **打开服务端管理菜单** | 登录 VPS 运行 `sudo snowlink`（可随时查看节点/二维码、管理多用户、开关端口跳跃、查看日志、在线更新） |
| **修改配置热重载（不断线）** | 编辑配置文件后执行 `sudo kill -HUP $(pidof snowlink-server)`，自动热更新用户与策略，不影响在线连接 |
| **手动切换传输模式** | 在 `snowlink://` 链接参数中调整 `udpmode`：省略 = 自动双通道（推荐）；`udpmode=off` = 仅 TCP；`udpmode=force` = 强制优先 UDP；`split=1` = UDP 仅承载 UDP 流量 |
| **弱网加速 / 端口跳跃** | 链接附加 `udp=443,20000-20100&hop=30s` 开启端口跳跃；设置 `up=30&down=200`（Mbps）可为对应方向开启 Brutal 定速，不填则自动使用抗丢包 BBR |
| **双栈合并（IPv4 + IPv6）** | 链接附加 `alt=[2001:db8::1]` 将同一服务器的 IPv4/IPv6 合并为单个节点自动择优 |
| **指定订阅输出格式** | 自适应订阅默认自动识别客户端，也可手动在 URL 后加 `?target=clash` / `singbox` / `v2ray` / `plain` |
| **流量监控与安全限额** | 在服务端配置中开启 `stats_listen` 即可访问 JSON 状态与 Prometheus `/metrics`；支持单用户连接数/UDP 速率配额与出站端口/域名/CIDR 拦截（见 [`server/README.md`](server/README.md)） |

---

## 📚 技术与开发文档

本文档聚焦上手与操作；协议原理、压测细节、配置字段与二次开发请直接跳转对应文档：

| 文档 | 内容说明 |
|---|---|
| [**协议规范 `docs/SPEC.md`**](docs/SPEC.md) | 密钥派生、TCP/QUIC 鉴权、HTTP/3 与 H2 伪装回落、多路复用帧格式、Settings TLV 与分享链接完整定义 |
| [**服务端手册 `server/README.md`**](server/README.md) | 手动部署、ACME 证书（HTTP-01 / TLS-ALPN / Cloudflare DNS-01）、端口跳跃、ACL、限额、热重载与监控 |
| [**性能测试 `BENCHMARK.md`**](BENCHMARK.md) | 与 AnyTLS / REALITY 同条件模拟器压测及国内真实链路实测数据 |
| [**设计取舍 `DESIGN-CHOICES.md`**](DESIGN-CHOICES.md) | 协议架构与拥塞控制/流控/防探测设计背后的原因 |
| [**链接与 SDK `API.md`**](API.md) | Go 客户端 SDK 契约（含代理链 `DialContext`/`ListenPacket` 钩子）与分享链接参数表 |
| [**独立客户端内核 `CLIENTCORE-API.md`**](CLIENTCORE-API.md) | `client/` 独立路由、FakeIP DNS、TUN 与本地控制 API 说明 |
| [**内核与客户端矩阵 `forks/STATUS.md`**](forks/STATUS.md) | mihomo / snowbox / snowxray 与 v2rayN / v2rayNG / Clash Verge / FlClash / OpenClash 维护状态 |
| [**更新日志 `CHANGELOG.md`**](CHANGELOG.md) | 各版本更新记录与修复明细 |
| [**安全策略 `SECURITY.md`**](SECURITY.md) · [**贡献指南 `CONTRIBUTING.md`**](CONTRIBUTING.md) · [**第三方许可 `THIRD_PARTY.md`**](THIRD_PARTY.md) | 漏洞上报、协作流程与开源许可证说明 |

<details>
<summary><strong>🛠️ 开发者：从源码构建（需要 Go 1.26+、git、bash）</strong></summary>

```sh
# 1. 运行全量单元测试与端到端测试
go test ./...
(cd client && go test ./...)

# 2. 编译 Linux 服务端
GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' \
  -o snowlink-server ./cmd/snowlink-server

# 3. 拉取固定版本的上游内核并打入 Snowlink 补丁
sh forks/fetch.sh mihomo sing-box xray
sh forks/build.sh mihomo          # sing-box / xray 同理
```

在 Actions 页面手动运行 [`.github/workflows/release.yml`](.github/workflows/release.yml) 并填写 `v*` 版本号，会基于同一提交构建服务端、全平台内核与各定制客户端，生成 Release 草稿；安卓包重新签名后再公开。

</details>

---

<a id="english"></a>

## English

### ✨ Why Snowlink?

- **🔒 Genuine HTTPS & HTTP/3 Camouflage**: Standard outer TLS using your server's own certificate with in-tunnel authentication. Unauthenticated visitors and active probes receive a real cover site over TCP (HTTP/1.1 & optional HTTP/2) and QUIC (native HTTP/3 fallback) — without relying on borrowed third-party handshakes.
- **⚡ One Node, Dual Transport**: A single `snowlink://` URI carries both TCP (TLS) and UDP (QUIC). TCP is preferred on clean lines; traffic switches to QUIC when lossy lines benefit or TCP is blocked, and falls back to TCP within ~2 seconds if UDP is throttled or blocked.
- **🚀 High Speed, Tiny Footprint**: Outperforms VLESS + REALITY in clean-line TCP throughput and latency under load. A 1-core server pushes **586 Mbit/s** at roughly **10% CPU** and **13–23 MB RAM** (and **~730–770 Mbit/s** across 8 streams on a real China Mobile GFW link; see [`BENCHMARK.md`](BENCHMARK.md)).
- **🪄 One-Command Server & Adaptive Subscriptions**: Interactive setup handles free certificates (Let's Encrypt / ZeroSSL with live renewal), QR codes, and a **single adaptive subscription URL** serving Clash, sing-box, or v2rayN formats automatically.
- **📦 Ready-Made Clients Everywhere**: Ships custom builds of v2rayN, v2rayNG, Clash Verge Rev, and FlClash alongside patched mihomo, snowbox (sing-box), and snowxray (Xray-core), plus a one-click core swapper for existing installs.

> [!NOTE]
> Verified by the author on real mainland China links through the GFW. Actual speed and reachability vary by region and ISP; please comply with applicable local laws.

### Quick Comparison

| Feature | **Snowlink** | AnyTLS | VLESS + REALITY | Hysteria 2 |
|---|:---:|:---:|:---:|:---:|
| **Camouflage** | Own-cert TLS + native HTTP/3 & H2 fallback | Own-cert TLS + fallback | Borrowed handshake (targeted in blocking waves) | QUIC/HTTP3 masquerade |
| **Transport** | **TCP + UDP auto-failover in one node** | TCP only | TCP only | UDP (QUIC) only |
| **Clean-line speed** | **High throughput & low load latency (> REALITY)** | High throughput | Good (higher load latency) | Strong (UDP-dependent) |
| **UDP blocked / throttled** | **Stays on or falls back to TCP** | Unaffected | Unaffected | Unusable |
| **Lossy / high-RTT lines** | **QUIC BBR / Brutal + port hopping** | Slows sharply | Slows sharply | Strong |
| **Gaming / voice UDP** | **QUIC DATAGRAM (no HoL blocking)** | UDP over TCP | UDP over TCP | QUIC DATAGRAM |
| **Own domain** | Recommended (auto-cert) or self-signed + pin | Recommended | **Not required** | Recommended |

### 🚀 Server Setup (30 Seconds)

Prepare an overseas Linux VPS (1 vCPU / 1 GB RAM is plenty) and optionally point a domain to its IP:

```sh
wget -O install.sh https://github.com/ddfhfgx888/Snowlink/releases/latest/download/snowlink-install.sh
sudo bash install.sh   # press 'l' in the menu to switch to English
```

1. Select **Recommended One-Click Install** in the menu.
2. Enter your domain for automatic Let's Encrypt / ZeroSSL certificates (or choose self-signed + pin).
3. Open **Node Info** to grab your **Adaptive Subscription URL**, `snowlink://` link, or QR code.
4. Run `sudo snowlink` anytime later to manage users, port hopping, logs, or updates.

### 📱 Client Download & Usage

Download ready-made builds (with `SHA256SUMS`) from **[Latest Releases](https://github.com/ddfhfgx888/Snowlink/releases/latest)**:

| Platform | Clients | Files |
|---|---|---|
| **Windows** | v2rayN / FlClash / Clash Verge Snowlink | `v2rayN-snowlink-win-x64.zip`, `FlClash-Snowlink_*`, `Clash.Verge.Snowlink_*` |
| **macOS** *(unsigned)* | FlClash / v2rayN / Clash Verge Snowlink | `*.dmg`, `v2rayN-snowlink-osx-{arm64,x64}.zip` |
| **Android** | FlClash / v2rayNG Snowlink | `FlClash-Snowlink_*.apk`, `v2rayNG_*.apk` |
| **Linux** | Clash Verge Snowlink | `Clash.Verge.Snowlink_*.deb` |
| **OpenWrt** | OpenClash + patched mihomo | `mihomo-linux-*` |

> v0.3.0 moves every client to its latest upstream. Builds and core connectivity tests pass; the GUIs have not been re-tested on real devices. FlClash now runs on the Concord core instead of mihomo, so try it on one device first.

1. Install and launch the client (on macOS, right-click → Open or run `xattr -cr /Applications/<App>.app`).
2. Paste your **Adaptive Subscription URL** (recommended) or import the `snowlink://` link / QR code.
3. Enable System Proxy or TUN/VPN mode and connect.

Already using OpenClash, Clash Verge Rev, Mihomo Party, or ShellCrash? Swap in the Snowlink mihomo core with automatic backup via [`tools/replace-core/README.md`](tools/replace-core/README.md) (and see [`forks/openclash/README.md`](forks/openclash/README.md) for OpenClash).

### ⚙️ Common Operations

- **Manage server**: `sudo snowlink` (node info, QR, users, port hopping, updates)
- **Live config reload (zero-drop)**: `sudo kill -HUP $(pidof snowlink-server)`
- **Transport mode override**: URI query `udpmode=auto` (default) · `off` (TCP only) · `force` (prefer UDP) · `split=1` (UDP for datagrams only)
- **Port hopping & Brutal**: `udp=443,20000-20100&hop=30s`, `up=30&down=200` (Mbps)
- **Metrics, quotas & ACL**: Enable `stats_listen` for JSON & Prometheus `/metrics`, configure per-user caps and outbound ACL in [`server/README.md`](server/README.md)

### 📚 Technical Documentation

- [Protocol Specification (`docs/SPEC.md`)](docs/SPEC.md) · [Server Guide (`server/README.md`)](server/README.md) · [Benchmarks (`BENCHMARK.md`)](BENCHMARK.md) · [Design Choices (`DESIGN-CHOICES.md`)](DESIGN-CHOICES.md)
- [URI & Go SDK (`API.md`)](API.md) · [Client Core API (`CLIENTCORE-API.md`)](CLIENTCORE-API.md) · [Cores & Clients Status (`forks/STATUS.md`)](forks/STATUS.md) · [Changelog (`CHANGELOG.md`)](CHANGELOG.md)
- [Security (`SECURITY.md`)](SECURITY.md) · [Contributing (`CONTRIBUTING.md`)](CONTRIBUTING.md) · [Third-Party Licenses (`THIRD_PARTY.md`)](THIRD_PARTY.md)

---

## License / 许可证

Snowlink core is licensed under **Apache-2.0** ([`LICENSE`](LICENSE)). Patches under `forks/` follow their upstream licenses (GPL-3.0, GPL-3.0-or-later, MPL-2.0, MIT); see [`THIRD_PARTY.md`](THIRD_PARTY.md). Custom client builds are unofficial and unaffiliated with upstream projects.
