# CHANGELOG

## 未发布（传输与故障恢复）

- TCP 下载中继将帧头计入 16 KiB 的 TLS 记录空间，减少大流量下的短记录。接收窗口达到上限后，最多每消费 2 MiB 就归还一次额度，窗口上限和内存预算不变。
- 并发开流时，在连接池锁内认领空闲 TCP 连接。多端口或多地址节点丢失最后一条可用连接后，新请求优先复用可用备用连接，否则按 250 ms 间隔尝试其他地址。
- 自动模式遇到正在传输的大流量 TCP 会话时，比较测速最多推迟 30 秒，空闲后提前恢复。强制 UDP 和 UDP 分流模式不受此延迟影响。
- QUIC 重新探测时清除旧连接的限速、丢包和峰值记录，忽略旧连接的迟到统计。空闲后首次发送从本次发送开始计算 ACK 等待时间。
- 线协议不变。下载中继优化需要更新服务端，客户端窗口、调度和重探测优化需要更新客户端内核。不会迁移正在传输的流。

## v0.3.0（所有定制版跟到最新上游，修复卡顿与误判）

### 所有定制版跟到最新上游

协议没有变化。各定制版重新移植到 2026-12-22 时的上游最新代码，并链接了下面“代码复审修复”一节的 snowlink 内核。

| 定制版 | 原来 | 现在 | 上游值得知道的变化 |
|---|---|---|---|
| mihomo | 1.19.34 | 1.19.35 | 以修复为主 |
| Xray（snowxray） | 11-11 主线 | 12-22 主线 | 删除 `features` 包和旧的 `vnext`/`servers` 嵌套写法；旧的 `mux` 字段不再生效，改用 `settings.multiplex`；需要 Go 1.27 |
| sing-box（snowbox） | 11-14 测试版 | 1.15.0-beta.4 | 新增 SSTP、IKEv2、MASQUE；TUN 的 `stack` 选项弃用 |
| v2rayN | 11-14 主线 | 8.0.6 | Windows 界面工程改名 `v2rayN.Windows` |
| v2rayNG | 11-28 主线 | 2.4.7 | 新的电视界面；构建需要 JDK 21、NDK 30 |
| Clash Verge Rev | 11-14 开发版 | 2.6.1 开发版 | 不再内置 Mihomo Alpha；Tailscale 分流 |
| FlClash | 0.9.5 | 0.9.7 | **内核从 mihomo 换成 Rust 写的 Concord** |
| OpenClash | 0.48.002 | 0.48.002 | 上游没有新版本 |

- **FlClash 的 snowlink 出站重写**：Concord 不能再用 mihomo 补丁。snowlink 客户端编进 Concord 本来就带的 Go 动态库，不增加新的运行时和文件；TCP、UDP、分享链接、节点编辑都支持。
- **修复 v2rayNG 安装包缺少 HEV 隧道库**：之前的 APK 没有打包 `libhev-socks5-tunnel.so` 和 `libhevsockstun.so`，而应用默认使用它们建立 VPN。现在 CI 会编译并检查每个 APK 里都有。32 位 x86 的 APK 原来连 Xray 核心库也没有，一并补上。
- **Clash Verge 去掉 Mihomo Alpha 选项**：上游改为切换时现场下载官方内核，会丢掉 snowlink。
- v2rayN 里给 Xray 节点设置的旧式“多路复用”在新 Xray 上不起作用，只会有一条警告；snowlink 自带多路复用，不受影响。
- **安卓版换了签名**：旧签名密钥已丢失，装过 v0.2.1 及以前安装包的手机要先卸载旧版（会清除应用内配置）再安装，之后重新导入订阅。以后的版本沿用新签名，可以直接覆盖升级。
- 修复 Windows 版 FlClash 的自动构建（上游 Flutter 安装脚本依赖的 `unzip` 已从 Git for Windows 移除）。

### 代码复审修复

线协议没有变化：新旧客户端与服务端四种组合、TCP 与 UDP 都已互连测试。每一项都有回归测试，且在旧代码上能复现（注明的除外）；回环吞吐与之前没有差别。改善的是卡顿、误判和资源占用，不是峰值速度；以下均为本机测试，尚未在真实线路上验证。

#### 客户端一侧（需要更新客户端内核）
- **一条暂停的下载不再卡住同一连接上的其他流**：会话窗口原来和单流窗口一样大，应用停止读取的流（暂停的视频、限速的下载器）能占光整条连接的额度。现在会话窗口至少是单流的 2 倍。
- **切换网络后不再误报“密钥被拒绝”**：刚连上就断开的连接曾被当成服务器拒绝密钥，之后 30 秒内所有新连接直接失败。现在只有服务器真的以网站身份应答，或连续多次没有回应，才这样判断。
- **新连接建不起来时改用还活着的连接**：原来新流最多等 8 秒拨号超时，连续失败进入退避后，活着的连接（包括 UDP 通道）也不再使用。现在最多等 1–3 秒就走现有连接。
- **应用取消一次请求不再弄断整条 UDP 通道**，其他正在走 UDP 的流不受影响。
- **服务器域名只有 IPv4 时 UDP 通道可以工作**：Go 解析器返回 `::ffff:a.b.c.d` 形式的地址，原来误用了 IPv6 套接字。填 IP 地址或自带解析器的客户端不受影响。
- 小数据包不再各占一个 16 KiB 缓冲（两端都有：20000 个 1 字节的帧原来占用约 328 MB，现在约 33 KB）。
- UDP 关联读超时落在一条记录中间时，不再丢失记录边界。
- 突发开流时连接数不再超过 `PoolMax`；上传在收到首个响应后改走零拷贝路径（这一项没有专门的回归测试）。

#### 服务端一侧（需要更新服务端）
- **客户端断开后立即释放到目标的连接**：目标不响应半关闭时，原来会一直占着连接和流计数。
- **QUIC 上一条流的首包丢失不再拖住后面的新流**（原来最多 10 秒）。
- **监听不会因一次临时错误而停止**（如内存或缓冲不足 `ENOBUFS`），改为退避重试并写日志。
- **停机与重启**：只等正在传输的流，不再因空闲连接固定等满 5 秒；QUIC 客户端会收到关闭通知，不必等超时。
- UDP 关联里解析失败的域名记住 5 秒，避免每个包都重新等待解析（这一项没有专门的回归测试）。

## v0.2.1（修复客户端跑久后下载变慢）

- **修复客户端运行一段时间后下行变慢**（`core/mux`，自 `835da7b` 起就有）：流控预算原来按“已发放的窗口”记账，空闲的长连接会一直占着额度；额度用完后，新下载停在 256 KiB 初始窗口（130 ms 延迟下每条约 15 Mbit/s）。现在只按实际缓冲、应用还没读走的数据记账。真实链路 8 并发、带 48 条空闲连接：修复前 105–119 Mbit/s，修复后 735–814 Mbit/s，与刚启动的客户端（704–787）一致。修复在客户端一侧生效，需要更新客户端内核。
  - 三个内核和所有图形客户端共用这份代码，**v0.1.0、v0.2.0 的 mihomo / snowbox / snowxray、v2rayN、v2rayNG、Clash Verge、FlClash 都受影响**，请升级到 v0.2.1。Windows 版内核实测（条件同上）：mihomo 112 → 817，snowbox 105 → 785，snowxray 99 → 792 Mbit/s。
- **新增 `tools/replace-core/replace-openclash-from-windows.cmd`**：在 Windows 上双击，通过 SSH 给路由器上的 OpenClash 换内核。上传后先校验 SHA256 并试运行，再备份、替换、重启；新内核 90 秒内没有稳定运行就自动换回旧内核。脚本会标出带上述问题的旧内核。

## v0.2.0（全面安全加固、并发/性能优化与协议运维增强）

### 安全与稳定性修复
- **QUIC Brutal 防崩溃**：修复 `pacer` 零带宽除零 panic 及 `cc.Brutal` 极值速率整数溢出，统一将速率钳位在安全区间（`64 KiB/s` ~ `1 TiB/s`）并受服务端全局/单用户上限约束。
- **连接上限与资源泄漏修复**：修复 TCP 超过 `max_sessions` 时的连接泄漏（统一转入 `tlsx.FallbackConn` 伪装回落），并在 QUIC 通道同步实施全局与单用户 `max_sessions` 限制。
- **`mux` 并发与内存防护**：修复 `synCh` 重复关闭 panic、`Write`/`ReadFrom` 抢占 `synSent` 导致的丢 SYN 与服务端先发死锁、`s.hi` 控制队列无界 OOM（新增 4 MiB `MaxControlQueue`）、`Stream ID == 0` 恶意 `SYN`、畸形控制帧长度及 `ParseHeader` 短切片越界；`rbuf` 改为环形缓冲并修复定时器泄漏。
- **TLS / QUIC 握手加固**：修复 `fp=random` 命中非 TLS 1.3 指纹导致 EKM 失败的问题；强化 `withinSkew` 无溢出校验、`WaitSynAck` 临时超时可重试且保留读超时、Datagram 长度前缀校验。
- **`api/` 拨号与探测稳定化**：修复 `udpCtl.probe` 过期探测竞态与认证失败 socket 泄漏、Hedge 持锁写死锁/数据错乱、`TCP_INFO` `uint32` 下溢、双栈多地址 Happy Eyeballs 拨号，以及 `hopConn` 零分配缓冲池与来源 IP 过滤。
- **客户端（`client/`）修复**：修复域名服务器在规则/全局模式下被 `dnsx` 拒绝解析的问题（新增 `LookupDirectBypass`）、FakeIP 误触发 `ip_cidr`/`geoip` 规则、`MultiResolver` 透传 `Exchanger`、新增 TTL DNS 缓存、修复 TUN 启动顺序与 Windows `bind_windows.go`/`wintun` 关闭竞态、Android 切节点 `tunFD` 复用与事件泵重建、订阅更新期删除竞态、SOCKS5 UDP 零分配切片解析及 `trackedConn` 零拷贝统计。
- **脚本与 CI 加固**：修复 `install.sh` 覆盖 `KEY` 环境变量及 `snowlink-install.sh` 临时目录泄漏；`ci.yml` 为 `client` 开启 `-race`；`release.yml` 收敛最小权限、锁定 `appdmg@0.6.6`，并修复 `v2rayN`（.NET 10 TUnit）与 `Clash Verge`（`pnpm@12.18.0`）构建配置。

### 新增特性与运维增强
- **QUIC 原生 HTTP/3 伪装回落**：接入 `quic-go/http3`，主动探测或未认证 QUIC 访问直接由真实 HTTP/3 服务响应伪装站。
- **可选 TCP HTTP/2 伪装回落**：新增 `cover.http2`，支持 HTTP/2 ALPN 伪装回落。
- **`Settings` TLV 能力协商**：支持协议版本、最大流数及服务端动态下发握手填充方案（`pad_targets`）。
- **服务端运维增强**：支持 `SIGHUP` 热重载配置与优雅停机 `Shutdown`、单用户配额（`max_sessions` / `max_udp_mbps`）、TCP+QUIC 实时聚合流量统计与 Prometheus `/metrics` 端点、出站 ACL（`block_ports` / `block_domains` / `block_cidrs` 及 CGNAT/NAT64/Benchmark 网段屏蔽）。
- **代理链钩子与文档同步**：`api.ClientConfig` 新增 `DialContext` / `ListenPacket`；同步更新 `docs/SPEC.md` 线格式规范并全面改版 `README.md`。
- **测试与 Fuzz 覆盖**：新增覆盖核心协议、服务端 HTTP/3 回落/热重载/ACL 与客户端全路径的回归测试及 4 组 Fuzz 测试。

---

## v0.1.0（snowlink 第一版全套客户端适配与一键换核工具）

> 构建基准提交：`89721d9` 及后续各组件适配提交（同源构建，不含二进制文件进 git；完整产物由 `.github/workflows/release.yml` 自动构建并输出 `SHA256SUMS`）。

## 做了什么

### 一、三大代理内核（独立补丁方式维护于 `forks/<name>/patches/`）
1. **mihomo（Clash Meta）**（提交 `531a147`，GPL-3.0）：
   - `type: snowlink` 出站支持全部 `API.md` 链接与 YAML 参数，新增端口段跳跃（`udp-ports: "443,20000-20100"` 自动启用 30s 跳跃，`hop-interval`/`hop` 可覆盖或 `0` 关闭）、`udp-mode` 接受 `tcp`/`udp` 别名、`no-padding`、`warmup-bytes`、IPv6 方括号剥离。
   - 默认版本串含 `snowlink` 标识（`v1.19.34-snowlink.<rev>`），供 OpenClash 识别。
   - `lookup` 对 IPv4/IPv6 字面量直接返回，服务器用 IP + SNI 时不触发 DNS 回环解析。
2. **snowbox（sing-box 改名版）**（提交 `0318eb3`，GPL-3.0 衍生改名）：
   - `type: snowlink` 出站新增 `udp_port_ranges`、`hop_interval`（含 `"0s"` 显式关闭）、`tcp`/`udp` 别名、`no_padding`、`warmup_bytes`、IPv6 剥离及 IP 字面量直返（无 DNS 回环）。
   - 构建标签强制包含 `with_clash_api`（及 `with_gvisor,with_quic,with_utls,with_v2ray_api,with_dhcp,with_wireguard,with_acme,with_tailscale`）。
3. **Xray-core（`snowxray`）**（提交 `67da7be`，MPL-2.0）：
   - 新增 `proxy/snowlink`、`infra/conf/snowlink.go`（`protocol: "snowlink"`），注册于 `main/distro/all/all.go`。
   - 支持 TCP/UDP 双通道、三种 `udpmode`（含 `tcp`/`udp` 别名）、端口段与跳跃、`DATAGRAM`、IPv6、IP+SNI 无回环解析，并通过 `internet.Controllers` 自动接入 Android `VpnService.protect`。
   - `forks/build.sh` 支持全部 11 个目标平台（`linux/{amd64,arm64,armv7,mips,mipsle}`、`windows/{amd64,arm64}`、`darwin/{amd64,arm64}`、`android/{arm64,armv7}`）；`xray` 增加 `-checklinkname=0` 修复 `android/arm64` 链接。

### 二、一键替换内核工具（`tools/replace-core/`，提交 `ba7295d`）
- **Windows (`replace-core.ps1`)**：自动定位 v2rayN（`snowbox`/`xray`/`mihomo`）、Clash Verge Rev、Mihomo Party、Clash for Windows 的内核，先停进程、时间戳备份、强制 HTTPS + SHA256 校验后替换，支持 `-Restore` 一键还原。
- **Linux / OpenWrt (`replace-core-linux.sh`)**：兼容 busybox `ash`，支持 OpenClash（替换 `/etc/openclash/core/clash_meta` 并自动执行 `uci set openclash.config.core_type=Meta; smart_enable=0` 防止 Smart 模式覆盖）及 Linux `mihomo`/`sing-box` 服务，支持 `--restore`。
- **macOS (`replace-core-macos.sh`)**：支持 Clash Verge Rev / Mihomo Party 替换与还原，自动处理 `xattr -dr com.apple.quarantine` 与 `codesign --force --sign -`。
- 脚本与 README 均明确提示：仅换内核后官方 v2rayN/v2rayNG 仍无法直接导入 `snowlink://`，需使用定制版 GUI 或「自定义配置」。

### 三、GUI 客户端定制
1. **v2rayN（Windows）**（提交 `5759cad`，GPL-3.0）：
   - 新增完整的 Snowlink 编辑窗口（`gridSnowlink`）与菜单项，覆盖全部 `API.md` 字段及传输模式三选一（`auto` / `off` / `force`）；导入支持 `tcp`/`udp` 别名与端口段，导出保持 `off`/`force` 向后兼容。
   - 支持选择并生成 **snowbox（sing-box）**、**Xray（`protocol: "snowlink"`）**、**mihomo（YAML）** 三种内核配置。
2. **Clash Verge Rev**（提交 `9913d6c`，GPL-3.0）：
   - 确认 YAML 原样透传给定制 mihomo sidecar，`groups-editor-viewer` 放行 `snowlink`。
   - URI 解析器新增 `hop-interval` 与 `tcp`/`udp` 别名规范化。
3. **v2rayNG（Android）**（提交 `ee0de9c`，GPL-3.0）：
   - 新增 `EConfigType.SNOWLINK`、`SnowlinkFmt.kt`（导入/导出）、`ServerSnowlinkActivity.kt`（Jetpack Compose 编辑页，含传输模式三选一与全部字段）、`CoreOutboundBuilder.kt`（生成 Xray `protocol: "snowlink"` 出站）、JUnit 测试及 `build-libv2ray.sh`（基于定制 Xray-core 构建 `libv2ray.aar`）。

### 四、CI / 自动发布
- 新增 `.github/workflows/release.yml`：统一基于同一提交构建服务端、三内核（11 平台）、v2rayN、Clash Verge Rev 解析测试、v2rayNG APK（含 `libv2ray.aar`）并生成 `SHA256SUMS`。

## 修了什么 Bug
- **mihomo `ParsePorts` 64 端口上限**：旧补丁限制端口段跨度 `b-a > 64`，导致 `udp=443,20000-20100`（101 端口）解析失败；已移除人工上限并增加去重，与 `api/uri.go` 一致。
- **mihomo / snowbox IP+SNI 潜在回环**：`Resolver` 入口增加 IP 字面量直返，避免 IP+SNI 场景进入代理 DNS。
- **Xray-core `android/arm64` 链接失败**：Go 1.27 链接 `github.com/wlynxg/anet` 报 `invalid reference to net.zoneCache`；在 `forks/build.sh` 为 `xray` 增加 `-checklinkname=0`。
- **v2rayN `GenerateSnowlinkMihomoConfig` 空指针**：`config.Inbound` 为空时调用 `FirstOrDefault()` 抛 `ArgumentNullException`；已加空安全保护。
- **v2rayNG `SnowlinkFmt.kt` 编译错误与 16KB 页对齐**：Gradle 真实编译发现 `Utils.urlEncode` 不存在，改用标准 `URLEncoder` 编码；`build-libv2ray.sh` 增加 `CGO_LDFLAGS="-Wl,-z,max-page-size=16384"` 支持 Android 15+/37 16KB 页大小；`.github/workflows/release.yml` 修正为 `testFdroidDebugUnitTest assembleFdroidRelease`。

## 测了什么
- **go test**：`snowlink.local/api`、`mihomo/adapter/outbound`、`sing-box/protocol/snowlink`、`xray-core/proxy/snowlink` 全部通过（覆盖端口段、`hop=0`、`tcp`/`udp` 别名、IPv6、错误校验及 `off`/`auto`/`force` 三模式）。
- **三内核真实二进制端到端验证**：本地起真实 `snowlink-server`（127.0.0.1 TCP+UDP）+ 本地 HTTP 测试站 + 本地 UDP 回显站，分别用编译出的 `mihomo-windows-amd64.exe`、`snowbox-windows-amd64.exe`（同时验证 `clash_api /version` 返回 200）、`snowxray-windows-amd64.exe` 经 SOCKS5 实测 `udpmode=off/auto/force` 各一次 TCP HTTP 与 UDP 回显，全部通过；`mihomo -v` 确认包含 `v1.19.34-snowlink.<rev>`。
- **全平台交叉编译（11/11 全通）**：mihomo / snowbox / snowxray 全部 11 个目标平台在本机编译通过（含用 NDK 27 编译的 `android/armv7` 与 `android/amd64`）。
- **Windows 一键换核脚本真实二进制实测**：使用刚编译的真实 `snowbox-windows-amd64.exe`、`mihomo-windows-amd64.exe` 与 `SHA256SUMS`，在桌面 `v2rayn` 与 `Clash Verge` 真实内核的隔离副本上实测「SHA256 校验 → 时间戳备份 → 替换 → 运行版本校验 → 逐字节还原」，全部通过；同时在临时目录实测非 HTTPS 拒绝与错误 SHA256 拒绝（Linux/OpenWrt 与 macOS 脚本亦在临时目录完成模拟测试）。
- **v2rayN**：`ServiceLib.Tests` 283/283 全过；`v2rayN.csproj`（Windows WPF）Release 构建 0 错误。
- **Clash Verge Rev**：Node v24 直接运行 `URI_Snowlink` 测试用例全部通过。
- **v2rayNG（Android 端真实编译与模拟器实测）**：
  - 使用 NDK 27 + `gomobile bind` 编译出三架构（`arm64-v8a`、`armeabi-v7a`、`x86_64`）16KB 页对齐的定制 `libv2ray.aar`（46.6 MB）。
  - Gradle 运行 `testFdroidDebugUnitTest`（`SnowlinkFmtTest` 通过）并成功构建 `v2rayNG_2.4.3-fdroid_{arm64-v8a,armeabi-v7a,x86_64,universal}.apk`。
  - `v2rayNG_2.4.3-fdroid_x86_64.apk` 已成功安装至 `Pixel_10_Pro`（`emulator-5554`，Android 37.2 16KB x86_64）。
  - 在 `emulator-5554` 模拟器内运行定制 `snowxray-android-amd64`，经 `10.0.2.2` 连接宿主机 `snowlink-server` 访问本地 HTTP 测试站，`udpmode=off/auto/force` 三种模式全部返回 HTTP 200 通过。

## 没测什么
- `Pixel_10_Pro` 模拟器屏幕处于锁屏状态（CE 存储未解锁），未在解锁后点开 `v2rayNG` 界面进行 UI 交互（APK 已装好，解锁后可直接打开）。
- Clash Verge Rev 完整 Tauri 桌面打包：本机未装 Rust/Cargo。
- Linux / OpenWrt / macOS 实机环境与真实跨境网络抗封锁效果。
