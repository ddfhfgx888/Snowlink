# CHANGELOG（snowlink 第一版全套客户端适配与一键换核工具）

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
