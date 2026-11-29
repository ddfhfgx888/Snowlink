<div align="center">

# snowlink

**看起来像普通 HTTPS 网站的代理协议：TCP 与 UDP 双通道自动切换，差线路有 Hysteria 2 式加速，一条命令装好服务端，主流客户端都有定制版。**

**A proxy protocol that looks like an ordinary HTTPS website, with automatic TCP/UDP failover, Hysteria 2-style speed on lossy lines, a one-command server installer and ready-made builds of popular clients.**

[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)
[![Go](https://img.shields.io/badge/Go-1.26%2B-00ADD8.svg)](go.mod)
[![Release](https://img.shields.io/github/v/release/ddfhfgx888/snowlink?include_prereleases)](https://github.com/ddfhfgx888/snowlink/releases)

[中文](#中文) · [English](#english) · [下载 / Download](https://github.com/ddfhfgx888/snowlink/releases/latest)

</div>

---

<a id="中文"></a>

## 中文

### snowlink 是什么

snowlink 是一个自研的**科学上网代理协议**（翻墙协议），面向需要稳定、快速、好部署的自建节点用户：

- **外观就是一个 HTTPS 网站**：外层是标准 TLS，用服务端自己的真实证书（AnyTLS 思路）；认证在加密隧道里完成。不知道密钥的访问者和主动探测只会看到你放的伪装网站。
- **一个节点、两条通道**：同一条 `snowlink://` 链接同时带 TCP（TLS）和 UDP（QUIC）。默认 TCP 优先，UDP 明显更快或 TCP 被阻断时自动切过去，UDP 出问题约 2 秒内退回 TCP。
- **差线路也能跑**：UDP 通道借鉴 Hysteria 2，并做了优化：大接收窗口、容忍随机丢包的 BBR、可选 Brutal 定速、QUIC DATAGRAM、UDP 端口跳跃。
- **装起来省事**：一条 `wget` 加交互菜单装好服务端，自动申请免费证书（Let's Encrypt / ZeroSSL），自动生成分享链接、二维码和**自适应订阅**（Clash / sing-box / v2rayN 格式按客户端自动输出）。
- **作者境内实测可用**：作者本人在中国大陆经真实 GFW 测试可以正常翻墙（个人验证，不作保证，详见下方说明）。
- **客户端现成可用**：提供 v2rayN、v2rayNG、Clash Verge Rev、FlClash 的定制版，以及 mihomo（Clash Meta）、Xray、sing-box（snowbox）三大内核；已有 OpenClash、Clash Verge 等客户端也可以用一键换核工具接入。

> **请先看这段**：snowlink 是个人项目，主要由作者自己在用。**作者本人在中国大陆境内、经过真实 GFW 测试，snowlink 可以正常使用**；但这只是作者个人在自己线路上的验证，不是系统性测试，不同地区、运营商和时段的结果可能不同，**不做任何可用性或抗封锁保证**。性能数字是作者的个人、非正式测量：真实链路数字为作者在中国大陆移动网络实测（个人非正式测量，不作保证），其余来自模拟器。请遵守你所在地的法律法规，使用后果自负。

### 和常见协议比一比

尽量公允的对比。每个协议都有自己擅长的场景，snowlink 最大的短板是**新**：生态小、没有第三方审计、需要用定制客户端。

| | **snowlink** | **AnyTLS** | **VLESS + REALITY** | **Hysteria 2** |
|---|---|---|---|---|
| 外层伪装 | 标准 TLS，自有证书；未认证者看到伪装网站 | 标准 TLS，自有证书；未认证者看到回落站 | 借用他人网站的 TLS 握手，不需要自己的域名和证书 | QUIC/HTTP3，未认证者看到伪装站；可选 Salamander 混淆 |
| 承载 | **TCP + UDP 同一节点，自动切换** | 仅 TCP | 仅 TCP（UDP 经 TCP 转发） | 仅 UDP（QUIC） |
| UDP 被封或限速时 | 自动留在 / 退回 TCP | 不受影响（本来就是 TCP） | 不受影响 | 无法使用 |
| 丢包、高延迟线路 | 可切到 QUIC 通道（Hysteria 2 式），模拟中 10% 丢包仍有 60–80 Mbit/s | TCP 在丢包下降速明显 | TCP 在丢包下降速明显 | 强项，Brutal 定速 |
| 端口跳跃 | 有（UDP） | 无 | 无 | 有 |
| 游戏 / 语音 UDP | QUIC DATAGRAM，无队头阻塞 | UDP over TCP | UDP over TCP | QUIC DATAGRAM |
| 需要域名 | 推荐（可自动申请证书）；也可自签名 + 证书指纹固定 | 推荐 | **不需要** | 推荐 |
| 客户端生态 | 需定制版客户端 / 内核（本仓库提供） | mihomo、sing-box 等原版已支持 | 几乎所有主流客户端 | 几乎所有主流客户端 |
| 成熟度 | 新项目，个人维护，未经审计 | 较新 | 成熟，用户量大 | 成熟，用户量大 |

**什么时候选 snowlink**：你想要 AnyTLS 那样的 TLS 网站外观，又希望在线路差时能自动用上 QUIC 加速、在 UDP 被限时自动退回 TCP，而且不想维护两个节点。**什么时候别选**：你没有域名又不想用自签名（REALITY 更合适），或者你需要原版客户端开箱即用。

### 性能（个人、非正式测量）

以下数字来自 [`BENCHMARK.md`](BENCHMARK.md)，**都是作者个人的非正式测量**，除标明“真实链路”的一项外都在本仓库自带的链路模拟器里跑出。模拟器数字只说明协议实现本身的开销和行为；真实链路数字只代表作者自己的线路，**都不代表你的线路速度，也不作抗封锁保证**。

- **与上游 AnyTLS 同条件对比（模拟器，§8）**：单流 1033–1086 对 973–1017 Mbit/s，8 并发 2098–2550 对 2093–2582 Mbit/s，基本持平；满载时小请求最大延迟 148–167 ms 对约 408 ms。也有落后的地方：1% 丢包下 8 并发约低 20%，冷启动多一个来回。
- **低质线路（模拟器，§10）**：往返 300 ms、10% 随机丢包、100 Mbit/s 瓶颈时，TCP 通道三次只有 1 / 8 / 31 Mbit/s，QUIC + BBR 通道 62 / 63，QUIC + Brutal 83 / 79。同一线路上游戏式小包走 DATAGRAM，p99 延迟 337–616 ms，走流是 1418–1737 ms。
- **单核小内存**：1 核服务端在 TCP 通道跑 586 Mbit/s 时进程 CPU 约 10%，常驻内存 13–23 MB（模拟器，§2）。
- **真实链路（§9.4，作者在中国大陆移动网络实测（个人非正式测量，不作保证），经过真实 GFW）**：TCP 通道 8 并发约 730–770 Mbit/s，单流约 207 Mbit/s；强制 UDP 单流约 270–310 Mbit/s，但并发和带载延迟不如 TCP，所以自动模式默认 TCP 优先。

### 快速开始

#### 1. 服务端（Linux，一条命令）

需要一台境外 VPS（1 核 1G 足够）。推荐准备一个域名，以便自动申请免费证书。

```sh
wget -O install.sh https://github.com/ddfhfgx888/snowlink/releases/latest/download/snowlink-install.sh
less install.sh          # 建议先看一眼脚本
sudo bash install.sh     # 交互式菜单（中文默认，输入 l 切换英文）；装好后运行 snowlink 管理
```

菜单里选「一键推荐安装」即可。装好后在「节点信息」里拿到 `snowlink://` 链接、自适应订阅地址和二维码（装了 `qrencode` 时）。证书（HTTP-01 / TLS-ALPN / Cloudflare DNS-01）、端口跳跃、手动部署见 [`server/README.md`](server/README.md)。

#### 2. 客户端

到 **[Releases](https://github.com/ddfhfgx888/snowlink/releases/latest)** 下载，每个版本附带 `SHA256SUMS` 校验文件。导入 `snowlink://` 链接或直接填订阅地址即可。

| 平台 | 推荐客户端 | 文件 | 测试情况 |
|---|---|---|---|
| Windows | v2rayN Snowlink | `v2rayN-snowlink-win-x64.zip` | 作者在 Windows 上运行过 |
| Windows | FlClash Snowlink | `FlClash-Snowlink_*_windows-x64-*` | 只编译打包，未运行 |
| Windows / macOS / Linux | Clash Verge Snowlink | `Clash.Verge.Snowlink_*` | 只做了解析器测试和构建 |
| macOS | v2rayN Snowlink | `v2rayN-snowlink-osx-{x64,arm64}.zip` | 未在真 Mac 上运行（未签名） |
| macOS | FlClash Snowlink | `*.dmg` | 仅 CI 构建，未在 Mac 上运行 |
| Android | FlClash Snowlink | `FlClash-Snowlink_*.apk` | 模拟器上测过订阅、链接导入、VPN（TUN）模式；真机未测 |
| Android | v2rayNG Snowlink | `v2rayNG_*.apk` | 模拟器上测过内核三种模式；界面未实际操作 |
| OpenWrt | OpenClash + 定制 mihomo | `mihomo-linux-*` | x86_64 作者路由器上运行；其他架构只编译 |

已经在用 OpenClash、Clash Verge Rev、Mihomo Party、Clash Nyanpasu、nikki、ShellCrash 等？用 [`tools/replace-core/`](tools/replace-core/) 一键把内核换成支持 snowlink 的 mihomo（自动备份，可一键还原）。OpenClash 需关闭 Smart 内核模式，详见 [`forks/openclash/README.md`](forks/openclash/README.md)。

> macOS 版本均未签名，首次打开请右键 → 打开，或执行 `xattr -cr /Applications/<应用名>.app`。

### 功能一览

- **三种传输模式**（链接参数 `udpmode`）：省略 = 自动（TCP 优先，UDP 快 2 倍以上或 TCP 不通时切换，带防抖动）；`off` = 只用 TCP；`force` = 优先 UDP。可选 `split=1`。
- **UDP 端口跳跃**：如 `udp=443,20000-20100`，默认每 30 秒换端口（`hop=` 可调，`hop=0` 关闭），服务端自动配置 iptables / ip6tables 转发。
- **QUIC DATAGRAM（RFC 9221）**：UDP 流量走不可靠数据报，游戏、语音、隧道里的 HTTP/3 不会互相阻塞。
- **拥塞控制**：默认容忍丢包的 BBR；填了 `up` / `down` 带宽则用 Brutal 定速。
- **自动证书**：Let's Encrypt → ZeroSSL 依次回退，续期热加载不断线；没有域名可用自签名 + `pin=` 证书指纹固定。
- **自适应订阅**：同一个 HTTPS 地址，按客户端 User-Agent 或 `?target=clash|singbox|v2ray|plain` 输出 mihomo YAML、sing-box JSON 或 Base64 链接列表。
- **双栈**：`alt=` 把 IPv4 / IPv6 合并成同一个节点。
- **客户端内核**（`client/`）：规则分流、全局、直连三种模式，本地 SOCKS5 / HTTP 代理与 TUN，fake-ip DNS，控制 API（见 [`CLIENTCORE-API.md`](CLIENTCORE-API.md)）。

### 支持的内核与客户端

| 客户端 / 内核 | 平台 | 接入方式 | 许可证 |
|---|---|---|---|
| **snowlink-server** | Linux (amd64 / arm64) | 原生服务端 | Apache-2.0 |
| **mihomo**（Clash Meta 定制内核） | Linux / macOS / Windows / Android / OpenWrt（11 个目标） | [`forks/mihomo/`](forks/mihomo/) 补丁 | GPL-3.0 |
| **snowbox**（sing-box 衍生，按上游条款改名） | 同上 | [`forks/sing-box/`](forks/sing-box/) 补丁 | GPL-3.0-or-later |
| **snowxray**（Xray-core 定制） | 同上 | [`forks/xray/`](forks/xray/) 补丁 | MPL-2.0 |
| **v2rayN** | Windows x64、macOS x64 / arm64 | [`forks/v2rayn/`](forks/v2rayn/) | GPL-3.0 |
| **v2rayNG** | Android | [`forks/v2rayng/`](forks/v2rayng/) | GPL-3.0 |
| **Clash Verge Rev** | Windows / macOS / Linux | [`forks/clash-verge/`](forks/clash-verge/) | GPL-3.0 |
| **FlClash** | Android / Windows / macOS | [`forks/flclash/`](forks/flclash/) | GPL-3.0 |
| **OpenClash** | OpenWrt | [`forks/openclash/`](forks/openclash/) + 定制 mihomo | MIT（内核 GPL-3.0） |

所有定制版都能和官方版共存，并关闭了会把内核换回官方版的自动更新。各组件的详细状态见 [`forks/STATUS.md`](forks/STATUS.md)。

### 从源码构建

需要 **Go 1.26+**、`git`、`bash`。

```sh
go test ./...                                    # 单元测试与端到端测试
GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' \
  -o snowlink-server ./cmd/snowlink-server       # 服务端
sh forks/fetch.sh mihomo sing-box xray           # 拉取固定版本的上游并打补丁
sh forks/build.sh mihomo                         # 构建内核（sing-box、xray 同理）
```

推送 `v*` 标签后，[`release.yml`](.github/workflows/release.yml) 会从同一提交构建服务端、全部内核和客户端，并发布到 Releases。

### 文档

[协议规格](docs/SPEC.md) · [链接与配置 API](API.md) · [客户端内核 API](CLIENTCORE-API.md) · [设计取舍](DESIGN-CHOICES.md) · [测试记录](BENCHMARK.md) · [服务端手册](server/README.md) · [更新日志](CHANGELOG.md) · [安全策略](SECURITY.md) · [参与贡献](CONTRIBUTING.md)

**关键词**：翻墙、科学上网、代理协议、自建节点、机场替代、GFW、AnyTLS、Hysteria 2、REALITY 替代、Clash、mihomo、Clash Verge、OpenClash、v2rayN、v2rayNG、sing-box、Xray、FlClash、TUN、端口跳跃、QUIC。

---

<a id="english"></a>

## English

### What is snowlink?

snowlink is an independent **anti-censorship proxy protocol** for people who run their own servers and want something fast, resilient and easy to deploy:

- **Looks like an HTTPS website.** Standard outer TLS with the server's own real certificate (the AnyTLS approach), with authentication inside the encrypted tunnel. Visitors and active probes without the key just see your cover website.
- **One node, two channels.** A single `snowlink://` link carries both TCP (TLS) and UDP (QUIC). TCP is used first; new streams move to UDP only when it is clearly faster or TCP is blocked, and fall back to TCP within about 2 seconds if UDP breaks.
- **Built for bad lines.** The UDP channel follows Hysteria 2 and tunes it further: large receive windows, loss-tolerant BBR, optional Brutal pacing, QUIC DATAGRAM and UDP port hopping.
- **Easy to set up.** One `wget` plus an interactive menu installs the server, gets a free certificate (Let's Encrypt / ZeroSSL), and prints a share link, a QR code and an **adaptive subscription URL** that serves Clash, sing-box or v2rayN format depending on the client.
- **Tested by the author inside China.** The author has personally verified that it gets through the real GFW from mainland China (personal testing only, no guarantee; see the note below).
- **Clients included.** Custom builds of v2rayN, v2rayNG, Clash Verge Rev and FlClash, plus the mihomo (Clash Meta), Xray and sing-box (snowbox) cores. Existing OpenClash and Clash Verge installs can switch with the one-click core-replace tool.

> **Please read**: snowlink is a personal project, used mainly by its author. **The author has personally tested it from inside mainland China, through the real GFW, and it works.** That is one person's verification on their own line, not systematic testing; results may differ by region, ISP and time of day, and **no guarantee of availability or circumvention is made**. Performance figures are the author's personal, informal measurements: the real-line figures were measured by the author in mainland China on China Mobile (personal, informal, no guarantee); the rest come from a link simulator. Follow the laws where you live; you use this at your own risk.

### Comparison

An attempt at a fair comparison. Each protocol has its strengths; snowlink's biggest weakness is that it is **new**: a small ecosystem, no third-party audit, and custom clients required.

| | **snowlink** | **AnyTLS** | **VLESS + REALITY** | **Hysteria 2** |
|---|---|---|---|---|
| Camouflage | Standard TLS with own cert; unauthenticated users see a cover site | Standard TLS with own cert; fallback site | Borrows another site's TLS handshake; no own domain or cert needed | QUIC/HTTP3 with masquerade site; optional Salamander obfs |
| Transport | **TCP + UDP in one node, automatic switching** | TCP only | TCP only (UDP over TCP) | UDP (QUIC) only |
| When UDP is blocked or throttled | Stays on / falls back to TCP | Unaffected | Unaffected | Unusable |
| Lossy, high-latency lines | QUIC channel (Hysteria 2 style); 60–80 Mbit/s at 10% loss in simulation | TCP slows down sharply | TCP slows down sharply | A strength; Brutal pacing |
| Port hopping | Yes (UDP) | No | No | Yes |
| Gaming / voice UDP | QUIC DATAGRAM, no head-of-line blocking | UDP over TCP | UDP over TCP | QUIC DATAGRAM |
| Needs a domain | Recommended (auto certs); self-signed + cert pinning also works | Recommended | **No** | Recommended |
| Client support | Custom clients/cores (provided here) | Stock mihomo, sing-box, etc. | Almost every client | Almost every client |
| Maturity | New, single maintainer, unaudited | Fairly new | Mature, widely used | Mature, widely used |

**Choose snowlink** if you want AnyTLS-style TLS camouflage plus automatic QUIC speed-up on bad lines and automatic TCP fallback when UDP is throttled, all from one node. **Look elsewhere** if you have no domain and don't want self-signed certs (REALITY fits better), or you need stock clients to work out of the box.

### Performance (personal, informal measurements)

From [`BENCHMARK.md`](BENCHMARK.md). **These are the author's own informal measurements**, all from the repository's link simulator except the one marked "real line". Simulator figures show the implementation's overhead and behaviour; the real-line figures reflect only the author's own line. **None of them predict the speed of your line, and none is a guarantee of getting through.**

- **Same-conditions A/B against upstream AnyTLS (simulator, §8)**: single stream 1033–1086 vs 973–1017 Mbit/s, 8 streams 2098–2550 vs 2093–2582 Mbit/s, roughly equal; worst small-request latency under load 148–167 ms vs about 408 ms. It also trails in places: about 20% lower with 8 streams at 1% loss, and one extra round trip on cold start.
- **Poor lines (simulator, §10)**: at 300 ms RTT, 10% random loss and a 100 Mbit/s bottleneck, the TCP channel managed 1 / 8 / 31 Mbit/s in three runs, QUIC + BBR 62 / 63, QUIC + Brutal 83 / 79. Game-style small packets over DATAGRAM had a p99 of 337–616 ms versus 1418–1737 ms over a stream.
- **Light on resources**: a single-core server pushed 586 Mbit/s on the TCP channel at about 10% CPU with 13–23 MB RSS (simulator, §2).
- **Real line (§9.4, measured by the author in mainland China on China Mobile, through the real GFW; personal, informal, no guarantee)**: about 730–770 Mbit/s with 8 TCP streams and about 207 Mbit/s single stream; forced UDP reached about 270–310 Mbit/s single stream but lost on concurrency and latency under load, which is why automatic mode prefers TCP.

### Quick start

#### 1. Server (Linux, one command)

Any overseas VPS with 1 core and 1 GB RAM is enough. A domain is recommended so a free certificate can be issued automatically.

```sh
wget -O install.sh https://github.com/ddfhfgx888/snowlink/releases/latest/download/snowlink-install.sh
less install.sh          # inspect before running
sudo bash install.sh     # interactive menu (press l for English); run `snowlink` later to manage
```

Choose the recommended install. Afterwards, "node info" shows the `snowlink://` link, the adaptive subscription URL and a QR code (if `qrencode` is installed). See [`server/README.md`](server/README.md) for certificates, port hopping and manual deployment.

#### 2. Clients

Download from **[Releases](https://github.com/ddfhfgx888/snowlink/releases/latest)**; every release ships a `SHA256SUMS` file. Import a `snowlink://` link or paste the subscription URL.

| Platform | Client | File | Testing status |
|---|---|---|---|
| Windows | v2rayN Snowlink | `v2rayN-snowlink-win-x64.zip` | Run by the author on Windows |
| Windows | FlClash Snowlink | `FlClash-Snowlink_*_windows-x64-*` | Built and packaged only, not run |
| Windows / macOS / Linux | Clash Verge Snowlink | `Clash.Verge.Snowlink_*` | Parser tests and builds only |
| macOS | v2rayN Snowlink | `v2rayN-snowlink-osx-{x64,arm64}.zip` | Not run on a real Mac (unsigned) |
| macOS | FlClash Snowlink | `*.dmg` | CI build only, not run on a Mac |
| Android | FlClash Snowlink | `FlClash-Snowlink_*.apk` | Subscription, link import and VPN (TUN) mode tested on an emulator; not on real devices |
| Android | v2rayNG Snowlink | `v2rayNG_*.apk` | Core tested in all three modes on an emulator; UI not exercised |
| OpenWrt | OpenClash + custom mihomo | `mihomo-linux-*` | Runs on the author's x86_64 router; other architectures build only |

Already using OpenClash, Clash Verge Rev, Mihomo Party, Clash Nyanpasu, nikki or ShellCrash? [`tools/replace-core/`](tools/replace-core/) swaps in a snowlink-capable mihomo core with automatic backup and one-step restore. On OpenClash, turn off Smart core mode first; see [`forks/openclash/README.md`](forks/openclash/README.md).

> macOS builds are unsigned: right-click → Open the first time, or run `xattr -cr /Applications/<App>.app`.

### Features

- **Three transport modes** (`udpmode` link parameter): omitted = automatic (TCP first; switch when UDP is at least 2× faster or TCP fails, with flap protection); `off` = TCP only; `force` = prefer UDP. Optional `split=1`.
- **UDP port hopping**: e.g. `udp=443,20000-20100`, hopping every 30 s by default (`hop=` to tune, `hop=0` to disable); the server manages iptables/ip6tables redirects for you.
- **QUIC DATAGRAM (RFC 9221)** for UDP traffic, so games, voice and tunnelled HTTP/3 don't block each other.
- **Congestion control**: loss-tolerant BBR by default; Brutal pacing when `up`/`down` bandwidth is set.
- **Automatic certificates**: Let's Encrypt with ZeroSSL fallback, hot-reloaded renewals; or self-signed with `pin=` certificate pinning.
- **Adaptive subscription**: one HTTPS URL serves mihomo YAML, sing-box JSON or a Base64 link list, chosen by User-Agent or `?target=clash|singbox|v2ray|plain`.
- **Dual stack**: `alt=` merges IPv4 and IPv6 into one node.
- **Client core** (`client/`): rule-based, global and direct modes, local SOCKS5/HTTP proxy and TUN, fake-ip DNS and a control API (see [`CLIENTCORE-API.md`](CLIENTCORE-API.md)).

### Supported cores and clients

| Client / core | Platforms | Integration | License |
|---|---|---|---|
| **snowlink-server** | Linux (amd64 / arm64) | Native server | Apache-2.0 |
| **mihomo** (patched Clash Meta) | Linux / macOS / Windows / Android / OpenWrt (11 targets) | [`forks/mihomo/`](forks/mihomo/) patches | GPL-3.0 |
| **snowbox** (sing-box derivative, renamed per upstream terms) | Same | [`forks/sing-box/`](forks/sing-box/) patches | GPL-3.0-or-later |
| **snowxray** (patched Xray-core) | Same | [`forks/xray/`](forks/xray/) patches | MPL-2.0 |
| **v2rayN** | Windows x64, macOS x64 / arm64 | [`forks/v2rayn/`](forks/v2rayn/) | GPL-3.0 |
| **v2rayNG** | Android | [`forks/v2rayng/`](forks/v2rayng/) | GPL-3.0 |
| **Clash Verge Rev** | Windows / macOS / Linux | [`forks/clash-verge/`](forks/clash-verge/) | GPL-3.0 |
| **FlClash** | Android / Windows / macOS | [`forks/flclash/`](forks/flclash/) | GPL-3.0 |
| **OpenClash** | OpenWrt | [`forks/openclash/`](forks/openclash/) + patched mihomo | MIT (core GPL-3.0) |

All custom builds install side by side with the official apps and have the auto-updates that would swap the core back turned off. Per-component status: [`forks/STATUS.md`](forks/STATUS.md).

### Building from source

Requires **Go 1.26+**, `git` and `bash`.

```sh
go test ./...                                    # unit and end-to-end tests
GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' \
  -o snowlink-server ./cmd/snowlink-server       # server
sh forks/fetch.sh mihomo sing-box xray           # fetch pinned upstreams and apply patches
sh forks/build.sh mihomo                         # build a core (same for sing-box, xray)
```

Pushing a `v*` tag runs [`release.yml`](.github/workflows/release.yml), which builds the server, all cores and all clients from one commit and publishes them to Releases.

### Documentation

[Protocol spec](docs/SPEC.md) · [Link & config API](API.md) · [Client core API](CLIENTCORE-API.md) · [Design choices](DESIGN-CHOICES.md) · [Benchmarks](BENCHMARK.md) · [Server guide](server/README.md) · [Changelog](CHANGELOG.md) · [Security](SECURITY.md) · [Contributing](CONTRIBUTING.md)

**Keywords**: anti-censorship, censorship circumvention, proxy protocol, self-hosted proxy, GFW, Great Firewall, AnyTLS, Hysteria 2, REALITY alternative, Clash, mihomo, Clash Verge, OpenClash, v2rayN, v2rayNG, sing-box, Xray, FlClash, TUN, port hopping, QUIC.

---

## License / 许可证

The snowlink core is licensed under the **Apache License 2.0** ([`LICENSE`](LICENSE)). Patches under `forks/` follow their upstream licenses (GPL-3.0, GPL-3.0-or-later, MPL-2.0, MIT); see [`THIRD_PARTY.md`](THIRD_PARTY.md). The custom client builds are unofficial and not affiliated with their upstream projects.

snowlink 核心采用 **Apache-2.0** 许可证；`forks/` 下各补丁遵循对应上游许可证，详见 [`THIRD_PARTY.md`](THIRD_PARTY.md)。定制客户端为非官方版本，与上游项目无关。
