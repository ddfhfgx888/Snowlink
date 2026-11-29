# snowlink 定制兼容版：可行性与计划

个人自用构建，不分发、不出售。上游固定在 `PINS.txt` 的提交上；`fetch.sh` 会把上游克隆到 `<name>/src/` 并按顺序 `git am` 打上 `<name>/patches/*.patch`。上游历史一律不改，补丁可以随上游新版本 rebase。

所有内核补丁只依赖公开包 `snowlink.local/api`（契约见 `../API.md`），通过 `replace snowlink.local => ../../..` 指向本仓库根目录；不改协议内核、服务端和客户端内核。

## 许可证与对个人分叉的要求

| 目标 | 许可证 | 对个人自用分叉的要求 |
|---|---|---|
| Xray-core | MPL-2.0 | 文件级 copyleft：修改过的上游文件若对外分发须公开源码；新增文件可自定许可。只自用时没有义务。 |
| mihomo | GPL-3.0 | 自用无义务；一旦把二进制给别人（包括家人用的路由器镜像），须同时提供完整对应源码（含 snowlink 代码），并以 GPL-3.0 授权。 |
| Clash Verge Rev | GPL-3.0 | 同上。 |
| v2rayN | GPL-3.0 | 同上。 |
| OpenClash | MIT | 保留版权声明即可。 |
| sing-box | GPL-3.0+（附加条款） | 只作参考，不改。 |

结论：自用全部可行。将来若给别人用，snowlink 代码也得随 GPL 分发源码，这点要提前想好。

## 每个目标怎么加协议

### mihomo（便宜，最优先）
- 出站：新增 `adapter/outbound/snowlink.go`（实现 `C.ProxyAdapter` 的 `DialContext` / `ListenPacketContext`），`constant/adapters.go` 加 `Snowlink` 类型，`adapter/parser.go` 加 `case "snowlink"`。
- YAML：`type: snowlink`，字段 `server/port/ports/udp-ports/key/sni/...`，或直接 `uri: snowlink://...`。
- 路由器关键点：`routing-mark` 和 `interface-name` 通过 API 的 `Protect(fd)` 钩子设置 `SO_MARK` / `SO_BINDTODEVICE`，否则 OpenClash 透明代理会回环。服务器域名用 mihomo 自己的 resolver。
- 不支持 `dialer-proxy` 链式（snowlink 自己拨号），会在配置时报错而不是静默忽略。
- 入站：等协议内核线程提供服务端的“按目标域名交给宿主”钩子后再做（现有 `server.DialTarget` 只拿到解析后的 IP，且 UDP 不经过钩子）。

### Xray-core（中等，第二）
- 出站：新增 `proxy/snowlink/`（`config.proto` + 生成的 `config.pb.go` + `client.go`，`common.RegisterConfig` 注册），`infra/conf/snowlink.go` 解析 JSON，`infra/conf/xray.go` 的 `outboundConfigLoader` 加 `"snowlink"`，`main/distro/all` 导入包。
- JSON：`{"protocol":"snowlink","settings":{"uri":"snowlink://..."}}` 或展开字段。
- `streamSettings` / `sockopt` 不适用（snowlink 自带 TLS 伪装和多端口），`sockopt.mark` 通过 `Protect` 支持。
- 入站：同 mihomo，等服务端钩子。

### Clash Verge Rev（前端便宜，完整打包重）
- 它把 YAML 原样交给 mihomo sidecar。最小方案：官方安装包 + 替换 `verge-mihomo.exe` 为我们的 mihomo（Windows amd64 交叉编译），YAML 里直接写 `type: snowlink`。
- UI 补丁：`src/utils/uri-parser/` 加 `snowlink.ts`（分享链接导入），`src/types/global.d.ts` 加类型。前端可在沙箱里类型检查和构建；Tauri 的 Windows 安装包需要 Windows（或 cargo-xwin），沙箱里不做。

### v2rayN（中等偏重）
- 驱动 Xray 或 sing-box 配置。需要：`EConfigType.Snowlink`、`Handler/Fmt/SnowlinkFmt.cs`（`snowlink://` 解析与导出）、Xray 出站生成器里加 snowlink、添加服务器窗口（WPF 与 Avalonia 各一份）。
- 零代码方案：v2rayN 的“自定义配置”服务器 + 替换 `bin/xray/xray.exe` 为我们的 Xray，今天就能用。
- 沙箱可装 .NET SDK 编译 ServiceLib 和跑单元测试；WPF 界面能编译（EnableWindowsTargeting）但无法运行。

### OpenClash（核心便宜，UI 中等）
- 本质是 LuCI 前端 + 生成配置，内核放在 `/etc/openclash/core/clash_meta`。最小方案：交叉编译 mihomo（linux/arm64、amd64、mipsle softfloat、armv7）替换内核，并上传自己写的 YAML。
- UI 补丁：`proxies-config.lua` 加类型和字段，`yml_proxys_set.sh` 生成 YAML，`openclash_sub_parser.lua` / `server_url.js` 解析 `snowlink://`。只能检查语法，无法在沙箱里跑 OpenWrt。

## 顺序
1. mihomo 出站 + 单测 + 本地回环端到端（真 snowlink 服务端）。
2. Xray 出站 + 单测 + 端到端。
3. 交叉编译：mihomo 给 OpenClash（arm64/amd64/mipsle/armv7）和 Clash Verge（windows/amd64）；Xray 给 v2rayN（windows/amd64）。
4. 前端补丁：Clash Verge 的 URI 导入 → v2rayN 的 Fmt + 出站生成 + 窗口 → OpenClash 的 LuCI 字段与订阅解析。
5. 入站：服务端提供钩子后补上。
