## Snowlink v0.3.0

所有定制客户端和内核都移到了最新上游，并修复了一批卡顿和误判断线的问题。协议没有变化，新旧版本可以混用，服务端和客户端不必同时更新。

> **安卓用户请先看**：安卓版换了签名。装过旧版的手机要先卸载旧版（会清除应用内配置）再安装，然后重新导入订阅。以后的版本可以直接覆盖升级。

### 修复

**客户端和内核**
- 一条暂停的下载或视频，不再卡住同一连接上的其他流量。
- 切换网络后，不再误判“密钥被拒绝”而断线 30 秒。
- 新连接建不起来时，最多等 1–3 秒就改用还活着的连接，原来要等 8 秒。
- 应用取消一次请求，不再弄断整条 UDP 通道。
- 服务器域名只有 IPv4 时，UDP 通道可以正常工作。

**服务端**
- 客户端断开后，立即释放到目标网站的连接。
- 监听不会因一次临时的系统错误而停止。
- UDP 通道丢一个包，不再拖住后面的新连接。
- 停机和重启不再固定等满 5 秒。

### 上游版本

| 定制版 | 版本 |
|---|---|
| mihomo | 1.19.35 |
| snowxray（Xray） | 2026-12-22 主线 |
| snowbox（sing-box） | 1.15.0-beta.4 |
| v2rayN | 8.0.6 |
| v2rayNG | 2.4.7 |
| Clash Verge Rev | 2.6.1 开发版 |
| FlClash | 0.9.7，**内核从 mihomo 换成了 Concord** |

v2rayNG 补上了 VPN 要用的 HEV 隧道库。

### 测试情况

各平台编译通过，内核与服务端的 TCP、UDP 联通测试通过。**图形界面、真机和真实线路还没有重新测试**，建议先在一台设备上试用，尤其是换了内核的 FlClash。

### 怎么选

| 平台 | 文件 |
|---|---|
| Windows | `v2rayN-snowlink-win-x64.zip`、`FlClash-Snowlink_*-windows-amd64-setup.exe` 或 `Clash.Verge.Snowlink_*_x64-setup.exe` |
| macOS | Apple 芯片：`v2rayN-snowlink-osx-arm64.zip`（FlClash 和 Clash Verge 稍后补传）；Intel：文件名带 `amd64` 或 `x64` 的包 |
| Linux 桌面 | `Clash.Verge.Snowlink_*_amd64.deb` |
| Android | `FlClash-Snowlink_*_arm64-v8a-*.apk` 或 `v2rayNG_*_arm64-v8a.apk` |
| OpenWrt、已有客户端 | 对应架构的 `mihomo-*`、`snowbox-*`、`snowxray-*`，加 `replace-core-*` |
| 服务器 | `snowlink-server-linux-*`，或用 `snowlink-install.sh` 安装 |

macOS 安装包未签名。首次打开请右键选择“打开”，或执行 `xattr -cr /Applications/<应用名>.app`。

安卓签名证书 SHA-256：`47ce2923277d392f71ab24119b4e36a15327a50291eaa5d7a192e7d7215a2e38`

完整明细见 [CHANGELOG](https://github.com/ddfhfgx888/Snowlink/blob/main/CHANGELOG.md)。
