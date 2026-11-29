# client 状态（2026-11-14）

## 已完成并测试（Linux 沙箱，回环，`go test -race ./...` 全绿）
- `route`：有序规则、geoip/geosite 文本文件、反选、私有地址旁路。
- `dnsx`：fake-IP(v4/v6)、HTTPS/SVCB 抑制、直连/代理解析器分离、泄漏计数（应恒为 0）。
- `engine`：模式切换(rule/global/direct)、SOCKS5(CONNECT+UDP ASSOCIATE)、HTTP 代理、统计/事件、真 `api.Client` 工厂。
- `profile`：配置档、订阅（明文/base64、auto 回退、失败不删旧档、活动档保留）、密钥掩码、0600。
- `tun`：gVisor(sagernet fork) 用户态栈；内存栈测试（v4/v6/UDP 源地址正确）。
- Linux 真 TUN：netns 内跑通——53 端口劫持(UDP/TCP)、代理域名经真 server、直连域名走直连 DNS、拦截域名、UDP 直连、停止后路由/规则/设备全撤销、ISP 侧 DNS 0 查询。
- `app`/`ctl`/`cmd/snowlink-client`/`mobile`：控制 API(token+Host 守卫+SSE)、守护进程、gomobile 接口层。

## 未验证 / 未做
- **IPv6**：沙箱内核无 IPv6，v6 假地址与 v6 路由路径未测（无 v6 时自动降级为 v4 且 AAAA 返回空）。
- **Windows**：`tun/device_windows.go`(wintun+netsh/route)、`engine/bind_windows.go`(IP_UNICAST_IF) 仅交叉编译通过，**未在 Windows 实测**；`exclude_routes` 在 Windows 未实现；`sysproxy` 接口与 `cleanup` 子命令未实现。
- **Android**：`mobile` 包可交叉编译，**未运行 gomobile bind、未真机测试**。
- UDP 经代理：server 的 QUIC 载体刚落地，客户端侧 UDP 代理路径只用 fakeup 测过。
- v2ray `.dat`、进程名规则、TUN 上 ICMP 转发：未做。
- 所有数字来自回环，**无真实链路数据**，不代表对真实 GFW 的效果。

## 维护提示
- `client/` 是独立 module；core 增加依赖后在 `client/` 运行 `go mod tidy`。
- Windows 构建需 `wintun.dll` 与管理员权限。
