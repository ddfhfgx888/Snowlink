# snowlink 定制兼容版：状态（2026-11-14，已适配核心提交 9f567d4 的 AnyTLS 式握手）

适配要点：新增 `pin`（自签名服务端的证书公钥 SHA-256）和 `hedge`；`sni` 可省略（默认等于服务器域名；服务器是 IP 且无 sni 会报错）；`congestion`/`cc` 已删除，填 up 和 down 则 UDP 用 Brutal，否则 BBR。

内核全部以补丁形式保存（`<name>/patches/*.patch`），`sh fetch.sh` 克隆固定提交并 `git am`（已在全新克隆上验证 mihomo / sing-box / clash-verge / v2rayn 四个补丁都能应用）。构建：`sh build.sh mihomo|sing-box`。
内核补丁的 go.mod 用 `replace snowlink.local => ../../..` 指向本仓库根；客户端与服务端必须来自同一提交（线协议今天改过）。

| 目标 | 已做 | 已测 | 未做/未测 |
|---|---|---|---|
| mihomo（Clash Verge、OpenClash 的内核） | `type: snowlink` 出站，TCP 与 UDP，routing-mark / interface-name / Android socket hook，服务端解析 DNS | 单测 + 真服务端回环端到端（真实证书 + pin；TCP 回显、UDP 回显、选项校验）；5 个平台交叉编译通过 | 入站；真实网络；dialer-proxy 链式（明确报错） |
| sing-box（代替 Xray，改名 snowbox） | `type: snowlink` 出站，选项、socket 策略（bind_interface / routing_mark / auto_detect / Android protect）、DNS 走 sing-box 的 DNS 路由 | 单测 + 回环端到端；`check` 配置校验通过；linux amd64/arm64/arm/mipsle 与 windows/amd64 交叉编译 | 入站；detour 不支持（明确报错） |
| Xray-core | 早期曾以 sing-box 替代；后已补齐实现（见 `forks/xray/`） | | |
| Clash Verge Rev | `snowlink://` 导入解析、类型声明、分组编辑器类型列表 | vitest 3 个用例（仅解析器，依赖在沙箱装不上，未跑完整前端） | 完整 Tauri 打包；用法：替换其 mihomo sidecar（见 clash-verge/README.md） |
| v2rayN | Snowlink 配置类型、`snowlink://` 导入/导出（查询串原样保留，pin 等新参数自动带上）、sing-box 出站生成 | **ServiceLib 已编译（.NET SDK 10，apt 可装），ServiceLib.Tests 277 项全过**，含新增的链接往返与 sing-box 配置生成用例；WPF/Avalonia 界面工程未编译未运行 | 编辑窗口与菜单项（两套界面）；用法：替换 sing_box 为 snowbox，剪贴板导入链接 |
| OpenClash | 核心安装脚本、YAML 模板、说明 | 无（没有 OpenWrt） | LuCI 添加服务器对话框、订阅解析 |

许可证：mihomo、Clash Verge、v2rayN 为 GPL-3.0；Xray MPL-2.0；OpenClash MIT；sing-box GPL-3.0 且附加条款禁止衍生品沿用 “sing-box” 名称，所以二进制叫 snowbox。仅自用无分发义务，给别人用须同时给源码。

## 入站
两个内核都没做入站。理由：优先级低（真实服务端是核心线程的 Linux 服务端），且要在两个上游里各写监听器、处理 UDP 记录流。若要做：证书只从 tls.cert / tls.key 文件路径读，沿用核心 `server` 的做法（`tlsx.LoadCert`），不做 ACME，并用核心已提供的 `server.Handler` / `Serve` 钩子。

## 沙箱里装 .NET
`apt-get install dotnet-sdk-10.0` 可用（dot.net 与 GitHub 下载被拦，但 apt 与 nuget.org 可达）。

## v2rayN 桌面版（Windows x64）
- 成品：`dist/v2rayn-win-x64/`（同内容的 zip：`dist/v2rayn-win-x64.zip`）。
- 构建：沙箱里 `dotnet publish v2rayN/v2rayN.csproj -c Release -r win-x64 -p:EnableWindowsTargeting=true` 交叉发布 WPF 成功；`bin/sing_box/sing-box.exe` 是 snowbox（核心提交 91dadd1，与此提交的服务端配套）。
- **初版备注**：当时沙箱无法运行 WPF，尚未在 Windows 桌面验证；后续版本已补齐编辑窗口并在 Windows 实测（见 CHANGELOG.md）。不要点“检查内核更新”（会换回原版 sing-box）。

## 2026-11-14 07:57 修复（Windows 桌面测试中发现的两个问题）
1. snowbox 少了 `with_clash_api`，v2rayN 生成的配置带 clash_api，内核启动即退出（“start core failed”，延迟测试全是 -1）。现在 `build.sh` 用的标签是 with_gvisor, with_quic, with_utls, with_clash_api, with_v2ray_api, with_dhcp, with_wireguard, with_acme, with_tailscale。已用 `verify-snowbox.sh` 对 v2rayN 为普通 socks 配置、Snowlink 域名/IPv4/IPv6/TUN 四种配置生成的 JSON 逐个跑 `snowbox check`，全部通过。
2. Snowlink 服务器域名走了 DNS 规则（最终 DNS 是经代理的 DoH），形成 DNS 环路。现在 snowbox 的 snowlink 出站解析服务器域名时，用该出站的 `domain_resolver`，没有就用 `route.default_domain_resolver`（v2rayN 配置里是直连 DNS），和 sing-box 自带拨号器一致；缺少解析器时明确报错而不是回退。v2rayN 补丁：Address 是 IP 时把档案里的 SNI 写进链接（证书名不能是 IP），IPv6 自动加方括号。
- 测试：ServiceLib.Tests 281 项通过（新增：域名/IPv4/IPv6/TUN 四种档案断言默认解析器存在、不走代理 detour、链接含 sni 与方括号）；真服务端端到端：用 v2rayN 形状的配置（最终 DNS = 经代理 DoH）+ 自签名证书 + pin，域名由 direct-dns 解析，curl 经 snowbox 取到回环 HTTP 页面，服务端关闭时失败。
- 只重建了 linux/amd64 与 windows/amd64 的 snowbox；dist 里旧的 arm/arm64/mipsle snowbox 已删除（缺新标签与修复），mihomo 的包不受影响。
- 包：`dist/v2rayn-win-x64.zip`（及同内容文件夹），核心提交 91dadd1。未在 Windows 上运行（交给部署线程）。

## 2026-11-15 适配核心 835da7b（与 91dadd1 线协议兼容）
- mihomo / snowbox / Clash Verge 解析器新增可选 `split`（对应 UDPSplit，默认关）。`udp-mode` 仍是唯一的承载开关；一个节点一条链接（`ports`、`udp` 可以同端口，`alt=` 放 IPv6）本来就由链接原样支持，无需改。
- 这些适配只改了补丁，**dist 里的二进制与 v2rayN 包没有重建**（线协议兼容，旧包仍可用；要用 split 或新默认值，需重建）。
- 池大小：我们的代码没有给连接池设上限，默认值来自核心。
- Health()/UDPState 在 mihomo、sing-box 里没有展示入口（上游没有对应界面）。

## 2026-11-15 基于核心 835da7b 重建
- OpenClash 优先：`dist/openclash/` 有 mihomo-linux-{arm64,amd64,arm,mipsle,mips}.gz、拆成 ≤10 MB 的 `parts/`、SHA256SUMS、README.md（查架构命令、安装、回滚）和 snowlink-example.yaml（一条链接一个节点，含 split）。amd64 用真实服务端（统一监听 listen）端到端通过；其余架构只编译通过，没在 OpenWrt 上跑过。
- v2rayN：`dist/v2rayn-win-x64.zip`（分片在 `dist/v2rayn-win-x64-parts/`，11 片），内含 835da7b 的 snowbox。旧的 snowbox 与 mihomo 的 arm/arm64/mipsle 压缩包已从 dist 顶层移除。
- 构建脚本现在对 mips 与 mipsle 都用 GOMIPS=softfloat。

## 2026-11-15 Kwrt 排查：OpenClash Smart 模式会覆盖定制内核
- 现象：OpenClash 显示“Smart 运行中”，状态栏出现下载 clash_meta.tar…，内核被盖。原因（读 OpenClash 源码 init.d/openclash 得出，未在路由器上验证）：Smart 模式启动时检查 `clash_meta -v | grep smart`，定制内核没有，于是下载官方内核。
- 处理：先 `uci set openclash.config.smart_enable=0; uci set openclash.config.core_type=Meta; uci commit openclash`，再放内核。已写进 openclash/KWRT-AMD64.md 与 README。
- mihomo 版本串改成 `v1.19.34-snowlink.835da7b`（原来是源码默认的 1.10.0，会让 OpenClash 一直显示红点）。构建用环境变量 SNOWLINK_VERSION；dist/openclash 的五个内核已全部重建，SHA256 在 dist/openclash/SHA256SUMS（amd64.gz：43c90471…18553）。

## 2026-11-29 v2rayN macOS 版（osx-x64 / osx-arm64，未签名）
- 新补丁 `v2rayn/patches/0002-*`：把 Snowlink 编辑窗口与“Add [Snowlink] server”菜单移植到 Avalonia 界面（v2rayN.Desktop，macOS/Linux 用的那套）。0001 只改了 WPF，Avalonia 版此前只能导入链接、编辑窗口是空的。
- 构建（Windows 上交叉发布，非 AOT，单文件+裁剪沿用上游设置）：`dotnet publish v2rayN.Desktop/v2rayN.Desktop.csproj -c Release -r osx-<x64|arm64> -p:SelfContained=true -p:IsAot=false`，再用 `v2rayn/package-macos.py` 打成 `v2rayN.app` 的 zip（zip 内带 Unix 权限位，含 bin/{sing_box,xray,mihomo} = snowbox/snowxray/mihomo darwin 内核）。apphost 与 darwin/arm64 内核都带 ad-hoc 签名。
- 成品：`dist/d20640f/v2rayn-osx-{x64,arm64}-d20640f.zip`，SHA256 已写入 `dist/d20640f/SHA256SUMS`。ServiceLib.Tests 283 项通过。**没在真 Mac 上运行过。**
- 首次打开：右键 v2rayN.app > 打开，或 `xattr -cr /Applications/v2rayN.app`。配置在 `~/Library/Application Support/v2rayN`；若那里已有旧版 v2rayN 留下的 bin/，内核不会被覆盖，需删掉该 bin/ 再启动。
- `fetch.sh` 现在会初始化子模块（v2rayN.Desktop 依赖 GlobalHotKeys）；release.yml 新增 `v2rayn-macos` 任务。

## 2026-11-29 FlClash Snowlink（Android + Windows + macOS）
- 新目录 `forks/flclash/`：上游 FlClash v0.9.5（deba70d），内置核心是它自己的 Clash.Meta 分支（fea29264），在上面打 `mihomo/patches`（snowlink 出站）和 `flclash/core-patches`（转换器认 snowlink://）。`sh fetch.sh flclash && sh flclash/build.sh android|macos|windows|linux`。
- 与原版共存：Android 包名 `io.github.snowlink.flclash`、名称 FlClash Snowlink；桌面版独立的数据目录、安装器 AppId、卸载路径、helper 服务（FlClashSnowlinkHelperService，端口 47891），桌面只注册 flclash://（clash:// 留给已装的 Clash Verge）。更新检查永远报告已是最新。
- snowlink:// 导入：配置 > + > 链接，粘贴即可（转成 `type: snowlink` + `uri:`）；分享时还原成链接。订阅：直接填 snowlink 服务端的订阅地址（FlClash 的 UA 含 clash-verge，拿到 mihomo YAML）。
- 成品（`dist/d20640f/`，SHA256 已写入 SHA256SUMS）：`android/FlClash-Snowlink_0.9.5_{arm64-v8a,armeabi-v7a,x86_64}-d20640f.apk`（自签名，以后升级需使用同一签名密钥）、`FlClash-Snowlink_0.9.5_windows-x64-{setup,portable}-d20640f.{exe,zip}`。核心版本串 v1.19.34-snowlink.d20640f，链接的 snowlink 源码是 d20640f。
- 已测：Go 单测（转换器、分享链接往返）；Android x86_64 模拟器（Android 17）上：订阅导入、snowlink:// 粘贴导入、IPv4/IPv6 节点延迟测试、VPN（TUN）模式流量经服务端正常出口。Windows 包只编译打包、检查了版本信息与内核版本串，没有在本机运行（会装 helper 服务、改系统代理）。macOS 只有 release.yml 的 `flclash-macos` 任务（arm64 + Intel，未签名），没在 Mac 上跑过；Linux 只改了 helper/打包名，没出包。真机 arm64/armv7 没测。
- 本机构建坑：Windows 版 NDK 不带 libclang.dll（rquickjs 的 bindgen 要用），见 flclash/README.md。

## 2026-12-22 所有定制版移到最新上游
固定提交见 `PINS.txt`：mihomo 1.19.35、Xray 主线（12-22）、sing-box 1.15.0-beta.4、v2rayN 8.0.6、v2rayNG 2.4.7、Clash Verge Rev 2.6.1、FlClash 0.9.7；OpenClash 没有新版本。`fetch.sh` 已从空目录重跑，补丁全部能打上。

移植时要知道的上游变化（下次升级先看这里）：
- **Xray**：`features/` 包和各包 `init` 里的自注册都没了，出站要在 `core/creators.go` 里登记；`infra/conf/snowlink.go` 仍在 `xray.go` 的加载表里。旧的 `mux` 字段被忽略（只有警告），新写法是 `settings.multiplex`。需要 Go 1.27。
- **sing-box**：出站生命周期变成 `Start(stage, scope)`。签名不对时编译照样通过、只是永远不被调用，所以 `protocol/snowlink` 里有编译期接口断言，别删。
- **v2rayN**：WPF 工程目录改名 `v2rayN.Windows`。
- **v2rayNG**：核心库固定在子模块 `AndroidLibXrayLite` 的提交上，它还按旧 Xray 写，补丁在 `v2rayng/submodule-patches/`。上游仓库不带 hev-socks5-tunnel 的 .so，由 `v2rayng/build-hevtun.sh` 编译；从代码和旧工作流看，v0.2.1 及以前的 APK 漏了这两个库，x86 的 APK 连 Xray 核心库都没有。现在四种 ABI 都编，CI 会检查。
- **Clash Verge**：上游不再内置 Alpha 内核，切换时才下载官方版，所以补丁去掉了 Alpha 选项，只剩 `verge-mihomo` 一个 sidecar。
- **FlClash**：12-14 起内核从 mihomo 分支换成 Rust 的 Concord（GPL-3.0-or-later）。snowlink 出站重写，补丁在 `flclash/submodule-patches/concord/`：Go 客户端编进 Concord 自带的 `libconcord_tsnet`（全进程只有一个 Go 运行时），Rust 侧在 `crates/tsnet/src/snowlink.rs` 和 `crates/proxy/src/snowlink.rs`。这个库只认 Go 1.27.3。Concord 自己有一套规则检查（`cargo test -p xtask`）：新常量要登记出处、任务要经 `Tasks` 启动。发布用的 `xtask dist` 拒绝工作区以外的源码目录，所以 `build.sh` 先把 `api/`、`core/` 复制到 `concord/crates/tsnet/snowlink`。

已测（Linux x64 沙箱，回环）：
- mihomo、snowbox、snowxray、Concord 四个真实二进制配真实 `snowlink-server`：60 MB 下载逐字节一致、上传、20 次短连接、SOCKS5 UDP 各种包长都通过。Concord 另测了 UDP 单模式、60 路并发、错误密钥、服务端停掉再起来（1 秒内恢复）。
- 单测：mihomo / Xray / sing-box 的 snowlink 用例；v2rayN ServiceLib.Tests 593 项；Clash Verge Rust 304 项、前端 44 项；Concord 配置与代理相关用例；FlClash 里受改名影响的用例。FlClash 的更新提示用例在本版必然失败，因为更新检查被关掉了。
- 测试坑：沙箱里 `NO_PROXY` 含 127.0.0.1 时 curl 会绕过代理直连，必须 `--noproxy ''`，并先确认代理没开时会失败。
- FlClash 内核另按发布方式（`xtask dist`，Linux x64）编过一次，联通测试同样通过。
- GitHub Actions 试编译（分支 `upstream-2026-12-22`，标签留空所以不发布，运行 51148046286 和 51153276816）：全部任务都至少成功过一次：三个内核和工具 11 个平台，v2rayN（Windows、macOS 双架构）、v2rayNG（四种 ABI，三个 .so 齐全，单测通过）、Clash Verge（Windows、Linux、macOS 双架构）、FlClash（Android、Windows、macOS 双架构）。试编译用的是公开仓库的旧 snowlink 内核，不含代码复审那次修复，所以这些产物只证明能编过，不要拿去发布。FlClash 的 macOS Intel 任务要一个多小时，不是卡死。

没测：任何定制版的图形界面、真机、真实线路。FlClash 换了内核，建议先在一台设备上试用再替换。

发版（v0.3.0 起）：带标签的 Actions 只生成**草稿**。CI 没有签名密钥，FlClash 的 APK 用一次性密钥签名（只为得到正式包名），v2rayNG 的 APK 没有签名；发布前要在有密钥的电脑上用 `apksigner` 重签、替换草稿里的 APK 和 `SHA256SUMS`，再公开。v0.2.1 的两把密钥已丢失，v0.3.0 起两个应用共用一把新密钥，证书 SHA-256 `47ce2923277d392f71ab24119b4e36a15327a50291eaa5d7a192e7d7215a2e38`；以后每次发版都必须用这一把，否则手机上不能覆盖升级。
