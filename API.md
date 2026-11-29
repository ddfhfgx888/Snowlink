# snowlink 客户端内核 API（稳定接口 v1）

> 本文件是协议内核线程交给客户端线程（路由/TUN/gomobile/Windows/Android）的**稳定契约**。
> 只有 `snowlink.local/api` 包是公开接口；`core/...` 下的一切都是内部实现，随时会变，客户端不要直接导入。
> **2026-11-14 握手更换（线上不兼容，Go 接口源码兼容）**：外层握手由“REALITY 式（认证藏在 ClientHello、无真实证书）”换成“AnyTLS 式（服务端真实证书的标准 TLS，隧道内认证）”。客户端与服务端必须同时升级。
> 对接方要做的事：① 新增可选字段 `CertPin` / URI 参数 `pin`（自签名服务端才有）；② `SNI` 现在可省略（默认等于 Server 域名），含义变成“证书上的域名”而不是“借用的伪装域名”；③ `Congestion` / `cc` 废弃，UDP 按 Hysteria 2 规则：填了 `UpMbps`/`DownMbps` 就用 Brutal，否则 BBR；④ `Stats.Congestion` 的取值改为 `bbr` / `brutal` / `brutal-capped`；⑤ 对冲开流改为默认关闭（`Hedge: true` 开启）。

> **2026-11-14 统一节点（向后兼容）**：一个节点 = 一条链接 = 一份配置，TCP 与 UDP 两个通道都在里面，由内核自动切换。**不要再把同一台服务器拆成“TCP 节点”和“UDP 节点”两个档案**；需要手动锁定时用同一条链接上的 `udpmode`。详见 §2.1。同时改了三个默认值：连接池 `PoolMinIdle` 2→4、`PoolMax` 4→12（上限 16），连接预热 `WarmupBytes` 改为默认关闭；新增可选的 `UDPSplit` / `split=1`。旧链接照常解析。

> **2026-11-28 自动切换修复（行为变化，接口不变）**：① 探测测速改为截止时间到也报实测值、只计第一秒之后的数据，TCP 参考值另取近期真实流量峰值，修复了限速/丢包线路上被限速的 UDP 反被选中的问题；② UDP 下行过载（发出的包长时间没被确认，但服务端统计照常到达）不再当作黑洞关闭 QUIC 连接，而是进 `suspect`：新流走 TCP、进行中的流跑完，之后要重新探测才会回到 `active`；③ 检测到限速且低于 TCP 时立即转 `suspect`；④ 自动模式改为 TCP 优先（UDP 须快 2 倍），30 分钟内两次退回就锁 TCP 30 分钟；`udpmode` 增加别名 `tcp` / `udp`。“TCP 长流 + UDP 短突发”的带迁移完整版经真实链路评估后不做，见 BENCHMARK.md §9。客户端升级即可，服务端无需改动。

> **2026-11-28 低质线路（HY2 式 UDP 通道，线上兼容，接口只增不改）**：① 链接的 `udp=` 支持端口段（`udp=443,20000-20100`），写了端口段就默认每 30 秒跳一次端口，`hop=` 可改间隔或写 `hop=0` 关闭；跳端口时客户端连本地端口一起换（同 Hysteria 2）。② UDP 关联（`ListenUDP`）在 QUIC 通道上改走 QUIC DATAGRAM，丢包时不再被重传卡住；放不下一个包的大数据报仍走流。双方都是新版本才启用，旧版本自动退回原来的流方式。③ QUIC 接收窗口改为固定 32 MiB（流）/ 64 MiB（连接），BBR 改为不因随机丢包减速的档位。模拟器里 5%~10% 丢包、250~300 ms 往返时 UDP 通道单流快了 1.4~6 倍，见 BENCHMARK.md §10。服务端开端口跳跃用新配置 `udp_hop_ports`（server/README.md）。对接方：链接照常交给 `ParseURI` 即可；自己拼配置的，`UDPHopInterval` 填 30s 或解析 `hop=`。

> 版本规则：v1 内只做**向后兼容的增加**（新字段、新方法、新常量）。任何破坏性修改都会升到 `api/v2` 并在本文件顶部写明。

模块路径：`snowlink.local`（单仓库 monorepo）。
客户端代码请放进同一个仓库的 `client/...` 目录（同一 module，无需 replace）；如需独立 module，用
`replace snowlink.local => ../gfw-proto`。**Go 1.26**（QUIC 依赖要求；`go.mod` 的 toolchain 会自动下载）。

---

## 1. 最小用法

```go
import snowlink "snowlink.local/api"

cfg, err := snowlink.ParseURI("snowlink://<key>@203.0.113.7:443?ports=443,8443&udp=8443&sni=www.example.com#home")
if err != nil { ... }
c, err := snowlink.NewClient(cfg)
if err != nil { ... }
c.SetObserver(myObserver)          // 可选：状态与统计回调
if err := c.Start(ctx); err != nil { ... } // 预热连接池；失败不致命，之后会自动重试
defer c.Close()

conn, err := c.DialTCP(ctx, "www.youtube.com:443") // 目标用域名，由服务端解析（省 1 RTT）
pc,   err := c.ListenUDP(ctx)                      // 一个 UDP 关联（类似 SOCKS5 UDP ASSOCIATE）
pc.WriteTo(payload, "8.8.8.8:53")
n, from, err := pc.ReadFrom(buf)
```

`DialTCP` 采用**乐观开流**：它在本地立即返回一个可写的 `net.Conn`，SYN 与第一次 `Write` 的数据合并发出，不等服务端确认。
目标不可达时，错误会在第一次 `Read`（或后续 `Write`）时以 `*snowlink.DialError` 返回，大约晚 1 RTT。
如果调用方需要“连上再返回”（例如 SOCKS5 要回 REP 码），用 `DialTCPWait`，它多等 1 RTT。

---

## 2. 配置结构

```go
type ClientConfig struct {
    // —— 服务器 ——
    Name      string     // 显示名，可空
    Server    string     // 主地址：IPv4、IPv6 或域名（不带端口）
    Ports     []int      // TCP 端口集合（4–8 个为宜）；至少 1 个
    UDPPorts  []int      // QUIC/UDP 端口集合；为空则不使用 UDP 承载
    AltServers []string  // 其他地址（如 IPv6），与 Server 共用端口集合；可空
    Key       string     // 预共享密钥：32 字节，base64url（无填充）编码。用 snowlink.GenerateKey() 生成

    // —— 伪装 ——
    SNI         string   // TLS 服务器名；空 = Server（Server 是域名时）。Server 是 IP 时必填
    QUICSNI     string   // QUIC 的服务器名；空则等于 SNI
    CertPin     string   // 服务端证书公钥（SPKI）SHA-256 的 base64url；空 = 按系统根证书校验证书链。自签名服务端必须填
    Fingerprint string   // "chrome"(默认) | "firefox" | "safari" | "edge" | "ios" | "random"

    // —— 承载与发速 ——
    UDPMode    UDPMode        // UDPOff | UDPAuto(默认) | UDPForce
    Congestion CongestionMode // 已废弃、不再起作用（保留只为兼容）
    UpMbps     int            // 上行带宽（Mbps）。与 Hysteria 2 相同：填了就用 Brutal 按此速率发，0 = BBR。只对 UDP 承载生效
    DownMbps   int            // 下行带宽（Mbps），规则同上（由服务端执行）

    // —— 连接池 ——（零值即用默认值）
    PoolMinIdle     int           // 每条路径保持的空闲热连接，默认 4（AnyTLS 参考客户端是 5）
    PoolMax         int           // 每条路径最大连接数，默认 12（≤ 16）。下载流会各占一条连接，空闲 60 秒后多余的连接自动收回
    StreamsPerConn  int           // 每条 TLS 连接最多逻辑流，默认 64
    RotateMin       time.Duration // 连接轮换最短寿命，默认 15m
    RotateMax       time.Duration // 最长寿命，默认 40m（区间内随机）
    DialTimeout     time.Duration // 单次建连超时，默认 8s

    // —— 可选机制 ——（v1 后加，零值 = 推荐默认）
    WarmupBytes    int           // 新连接预热字节数；0 或负数 = 关闭（默认）。设 2<<20 可让干净线路上的页面加载更快，但在丢包线路上实测会让部分下载变慢
    UDPSplit       bool          // UDP 被限速时保留给 UDP 关联，TCP 流走 TCP（状态 limited），默认关
    Hedge          bool          // 开启对冲开流（默认关闭：首包 max(2×RTT, 300 ms) 无回应时在另一条连接重发，服务端去重；实测在随机丢包线路上没有收益，见 BENCHMARK.md）
    NoHedge        bool          // 已废弃，保留只为兼容；不设 Hedge 时对冲本来就是关的
    NoPadding      bool          // 关闭握手期与内层 TLS 握手填充
    UDPHopInterval time.Duration // UDP 端口跳跃周期（±30% 随机），最小 5 s；0 = 关闭。每跳换一个新的本地 socket 和 UDPPorts 里的随机目的端口。ParseURI：udp= 里有端口段时默认 30 s（DefaultHopInterval），hop= 可覆盖。需要服务端 udp_hop_ports，见 server/README.md

    // —— 平台钩子 ——
    // Protect 在每个出站 socket connect 之前被调用（Android VpnService.protect / Windows 绑定物理网卡）。
    // 返回 false 则放弃这个 socket。为 nil 时不调用。
    Protect func(fd uintptr) bool
    // Resolver 用于解析 Server/AltServers 中的域名（不是目标域名；目标域名永远交给服务端）。
    // 为 nil 时用系统解析器。TUN 模式下请传入一个不走 TUN 的解析器，避免环路。
    Resolver func(ctx context.Context, host string) ([]netip.Addr, error)
    // Logf 内核日志输出；为 nil 时丢弃。级别前缀为 "D " "I " "W " "E "。
    Logf func(format string, args ...any)
}

type UDPMode int
const ( UDPAuto UDPMode = iota; UDPOff; UDPForce )

type CongestionMode int
const ( Stable CongestionMode = iota; Aggressive )

func GenerateKey() string                     // 新的随机 32 字节密钥（base64url）
func (c ClientConfig) Validate() error        // 字段检查（NewClient 内部也会调用）
```

**默认值**由 `NewClient` 填充；客户端 UI 只需要暴露：Server、Ports、UDPPorts、Key、SNI、CertPin、Fingerprint、UDPMode、Up/DownMbps（Congestion 不必再暴露）。

---


### 2.1 统一节点：一条链接，两个通道

- 链接里同时有 TCP 端口（`host:port` 与 `ports=`）和 UDP 端口（`udp=`）就是统一节点；**两者可以是同一个端口号**（如 `snowlink://<key>@example.com:443?udp=443`）。IPv4 和 IPv6 两个地址也放进同一条链接：主地址写在 host，另一个写在 `alt=`。
- 没有 `udp=` 的旧链接仍然有效，含义是这个节点只有 TCP。
- `udpmode`（`ClientConfig.UDPMode` / `Client.SetUDPMode`，可运行时切换）是唯一的通道开关，界面上做成三选一：**TCP 单模式 / UDP 单模式 / 自动（默认）**。

| 界面名称 | URI 写法（推荐） | 也接受 | Go 常量 | 行为 |
|---|---|---|---|---|
| 自动（默认） | 省略，或 `udpmode=auto` | | `UDPAuto` | **TCP 优先**。后台探测 UDP，只有 UDP 实测比 TCP **快 2 倍以上**（或 TCP 完全测不出速度，即 TCP 被阻断）、探测丢包 < 25%、没被限速，才把**新流**放到 UDP；进行中的流不换通道。切到 UDP 后至少保持 60 秒（真黑洞与检测到限速除外）；UDP 黑洞约 2 秒内退回 TCP，未收到响应的请求在 TCP 上重发；UDP 只是过载时转 `suspect`，新流走 TCP、进行中的流跑完。30 分钟内因质量两次退回 TCP，就锁 TCP 30 分钟再探测。探测失败退避从 60 秒翻倍到 30 分钟 |
| TCP 单模式 | `udpmode=off` | `udpmode=tcp` | `UDPOff` | 只用 TCP，不探测 UDP |
| UDP 单模式 | `udpmode=force` | `udpmode=udp` | `UDPForce` | 跳过比较直接用 QUIC；只有 UDP 连不上（握手失败或黑洞）时才用 TCP 兜底，不会因为快慢来回切 |

  `tcp` / `udp` 是 2026-11-28 加的别名；生成链接时请继续写 `off` / `force`（`FormatURI` 也这样输出），因为之前构建的客户端（mihomo、snowbox、v2rayN 等旧定制版）不认识 `tcp` / `udp`，会报“bad udpmode”。服务端配置里没有模式字段：模式只在客户端链接里。选 TCP 单模式时也建议保留 `udp=` 端口，这样客户端以后改模式不用换链接。
- 为什么自动模式偏向 TCP（作者实测线路，2026-11-28，4 轮）：UDP 只在单条长下载上快（约 286 对 208 Mbit/s），8 并发慢 38%（464 对 747），网页慢（290 对 236 ms），边下载边用时延迟 p99 多 150–400 ms（TCP 约 1 ms）。见 BENCHMARK.md §9.4。
- 每个节点的通道状态在 `Health()[i].UDPState`：`off` / `tcp_only` / `probing` / `active` / `suspect` / `blocked` / `limited`，界面显示这一个字段即可。
- 可选策略 `UDPSplit`（URI `split=1`，默认关）：UDP 能通但被限速、比 TCP 慢时，不整条放弃，而是进入 `limited` 状态，只让 UDP 关联（DNS、通话、游戏这类小流量实时数据）走 QUIC，所有 TCP 流走 TCP；按退避周期重新测速（只在没有 UDP 关联占用时），UDP 明显快于 TCP（≥ 2 倍、丢包 < 25%）时回到 `active`。不开时这种情况直接回到 `tcp_only`。注意：探测只测 2 秒，远距离线路上两边都还在慢启动，UDP 很少能“明显更快”，所以开了 `split=1` 后，即使 UDP 没被限速，通常也会停在 `limited`，效果就是“UDP 关联走 QUIC、TCP 流走 TCP”；这本身没有坏处，只是界面上的 `limited` 不一定代表真被限速。
- 一次探测最多用 2×8 MiB 流量（TCP 与 UDP 各测 2 秒），退避从 60 秒翻倍到 30 分钟。

## 3. 分享 URI

```
snowlink://<key>@<host>:<port>?<query>#<name>
```

| 部分 | 含义 | 例 |
|---|---|---|
| `<key>` | 32 字节密钥，base64url 无填充 | `q3V…` |
| `<host>` | 主地址；IPv6 用方括号 | `203.0.113.7`、`[2001:db8::7]` |
| `<port>` | 第一个 TCP 端口（也会出现在 `ports` 里） | `443` |
| `ports` | 全部 TCP 端口，逗号分隔 | `ports=443,8443,2053` |
| `udp` | 全部 UDP 端口，可写端口段；省略=不用 UDP。写了端口段（3 个以上连续端口）即开启端口跳跃 | `udp=8443,9443`、`udp=443,20000-20100` |
| `hop` | 端口跳跃间隔（`30s`、`1m` 或秒数）；`0` = 关闭。有端口段时默认 30 s，没有时默认关 | `hop=20s` |
| `alt` | 其他地址，逗号分隔，IPv6 加方括号 | `alt=[2001:db8::7]` |
| `sni` | TLS 服务器名（省略 = host，host 是 IP 时必填） | `sni=example.com` |
| `pin` | 自签名服务端的证书指纹（省略 = 按系统根证书校验） | `pin=47DEQpj8…` |
| `qsni` | QUIC 服务器名（省略=同 sni） | |
| `fp` | 指纹 | `fp=chrome` |
| `udpmode` | `auto`（默认）/ `off`（锁定 TCP）/ `force`（锁定 UDP），见 §2.1 | |
| `split` | `1` = UDP 被限速时只留给 UDP 关联（`UDPSplit`），默认关 | `split=1` |
| `cc` | 已废弃，解析但忽略 | |
| `up`、`down` | 带宽（Mbps）；填了该方向用 Brutal，不填用 BBR | `up=30&down=200` |
| `#name` | 显示名（URL 编码） | `#home` |

```go
func ParseURI(s string) (ClientConfig, error)
func FormatURI(c ClientConfig) string   // 只输出非默认字段；Protect/Resolver/Logf 不进入 URI
```
未知查询参数会被忽略（向前兼容）。URI 含密钥，UI 里展示二维码/复制时请提示用户不要外发截图。

---

## 4. Client

```go
func NewClient(cfg ClientConfig) (*Client, error)

func (c *Client) Start(ctx context.Context) error   // 开始预热；返回首个可用连接建立的结果（ctx 超时也返回）
func (c *Client) Close() error                      // 关闭全部连接；之后所有 Dial 返回 ErrClosed

func (c *Client) DialTCP(ctx context.Context, target string) (net.Conn, error)     // 乐观开流
func (c *Client) DialTCPWait(ctx context.Context, target string) (net.Conn, error) // 等服务端确认
func (c *Client) ListenUDP(ctx context.Context) (UDPConn, error)

func (c *Client) SetUDPMode(m UDPMode)             // 运行时切换，立即生效于新流
func (c *Client) SetCongestion(m CongestionMode, upMbps, downMbps int)
func (c *Client) SetObserver(o Observer)           // 可在任意时刻替换；nil 取消
func (c *Client) Stats() Stats                     // 快照，无锁竞争，可每秒调用
func (c *Client) Health() []PathHealth             // 每条路径的健康评分与承载状态
func (c *Client) ResetNetwork()                    // 网络切换（Wi-Fi↔蜂窝）时调用：丢弃旧连接、重新预热、UDP 状态机回到探测
```

- `target` 格式：`host:port`，host 可为域名、IPv4、`[IPv6]`。
- 所有方法并发安全。
- `net.Conn` 实现 `CloseWrite()`（半关闭），以及 `io.ReaderFrom`/`io.WriterTo`（`io.Copy` 走零额外拷贝路径）。
- `SetDeadline` 系列已实现。

### UDPConn

```go
type UDPConn interface {
    WriteTo(p []byte, target string) (int, error) // target: host:port；域名由服务端解析
    ReadFrom(p []byte) (n int, from string, err error) // from 为服务端看到的源地址（IP:port 字符串）
    SetReadDeadline(t time.Time) error
    Close() error
}
```
单个数据报 ≤ 65 507 字节。QUIC 承载上，放得进一个包的数据报走 QUIC DATAGRAM（不重传，丢了就丢了，和真 UDP 一样），放不下的走该关联的流（可靠、按序）；TCP 承载上全部走流。UDP 关联空闲 120 s 自动关闭。

### 错误

```go
var ErrClosed      = errors.New("snowlink: client closed")
var ErrNoPath      = errors.New("snowlink: no usable path")   // 所有端点都连不上
var ErrAuth        = errors.New("snowlink: server rejected or certificate mismatch") // 密钥错（服务端把我们当成普通访客）、证书校验或指纹不符（可能是中间人）
type DialError struct { Target string; Code uint8; Msg string } // 服务端连接目标失败：Code 见下
// Code: 1=解析失败 2=拒绝连接 3=超时 4=网络不可达 5=被服务端策略禁止 6=内部错误
```

---

## 5. 回调与统计

```go
type Observer interface {
    OnState(s State)              // 整体状态变化
    OnPath(h PathHealth)          // 某条路径健康或承载状态变化（≤ 每秒 1 次/路径）
    OnLog(level LogLevel, msg string)
}

type State int
const ( StateIdle State = iota; StateConnecting; StateReady; StateDegraded; StateNoPath; StateClosed )
// Degraded = 有可用路径但当前最佳路径健康分 < 45 或 UDP 已降级

type PathHealth struct {
    Endpoint   string        // "203.0.113.7:443"
    Score      int           // 0–100（TCP 承载，规格 §9.3）
    UDPState   string        // "off" "tcp_only" "probing" "active" "suspect" "blocked"
    UDPScore   int
    RTT        time.Duration // 平滑 RTT
    MinRTT     time.Duration
    Conns      int           // 本路径当前 TLS 连接数
    Policed    bool          // 检测到限速特征（§9.4）
    NextProbe  time.Time     // UDP 下一次探测时间（零值=无计划）
}

type Stats struct {
    UpBytes, DownBytes   uint64  // 累计，代理负载字节（不含协议开销）
    UpRate, DownRate     uint64  // 最近 1 s，字节/秒
    ActiveStreams        int
    ActiveUDP            int
    TCPConns, QUICConns  int
    Mode                 string  // "tcp" | "udp" | "mixed"
    Congestion           string  // "bbr" | "brutal" | "brutal-capped"（检测到限速或高丢包后被钳制）
    Hedges, HedgeWins    int     // 发出的对冲开流数 / 对冲取胜数（v1 后加）
}
```

Observer 的方法在内核的独立 goroutine 中串行调用，**不要在回调里阻塞**（gomobile 回调到 Java 时请转线程）。

---

## 6. gomobile / Windows 说明

- gomobile 不能直接导出 `context.Context`、`net.Conn`、`func` 字段。客户端线程应在 `client/mobile` 写一层包装（如 `Tun2Proxy`），把 TUN fd 交给 Go 内的 tun 栈（gVisor netstack 或 sing-tun），再调用本 API；不要尝试把 `net.Conn` 暴露给 Java。
- Android：务必设置 `Protect`，否则出站 socket 会被 VpnService 回环到 TUN。
- Windows：TUN 推荐 wintun；`Protect` 可用来 `IP_UNICAST_IF` 绑定物理网卡。
- 内核不创建 TUN、不做分流、不做 DNS 劫持——这些是客户端内核线程的职责。

---

## 7. 服务端配置（供 UI 生成配置/二维码参考）

服务端读取 JSON 配置（`/etc/snowlink/server.json`），示例与字段说明见 `server/README.md`；与客户端相关的只有：

```json
{
  "listen_tcp": ["0.0.0.0:443", "[::]:443", "0.0.0.0:8443"],
  "listen_udp": ["0.0.0.0:8443"],
  "users": [{"name": "me", "key": "<GenerateKey 输出>"}],
  "tls": {"cert": "cert.pem", "key": "key.pem"},
  "cover": {"upstream": "127.0.0.1:8080"}
}
```
`snowlink-server uri -c server.json -host 203.0.113.7` 会打印每个用户的分享 URI。

证书也可以由服务端自动申请、续期（ACME，Let's Encrypt / ZeroSSL，HTTP-01、TLS-ALPN-01、Cloudflare DNS-01），把 `tls` 换成：
```json
"tls": {"acme": {"domains": ["example.com"], "email": "me@example.com"}}
```
这种证书是 CA 签发的，分享 URI 里不带 `pin`，客户端无需任何改动。字段见 `server/README.md`「自动证书」。

---

## 7.1 把服务端嵌进别的程序（Xray/mihomo 入站等）

```go
s, _ := server.New(cfg)             // cfg.ListenTCP / ListenUDP 可以留空
s.Handler = func(ctx context.Context, user string, kind byte, target string, st server.Stream) bool {
    // kind: server.KindTCP / server.KindUDP；target 是客户端发来的原始 "host:port"（域名未解析）
    // 接管：返回 true，自己在目标就绪后调用 st.SynAck()（或 st.Reset(code, msg)），用完 st.Close()
    // 不接管：返回 false，走内置直连转发
    return false
}
go s.Serve(tcpListener)             // TLS、认证、未认证者交给网站、多路复用都在里面
// 嵌入时可以不写 tls.cert/key，直接给 cfg.Certs = tlsx.StaticCert(证书) 或 tlsx.LoadCert(cert, key)
// 或者 cfg.Certs = tlsx.DynamicCert(tlsx.DynamicSource{...})：接自己的证书管理器（每次握手取一次，续期不断连）
// 用 cfg.TLS.ACME 时，只用 Serve 不调 Start 的程序要先调一次 s.StartACME()
s.ServePacket(udpPacketConn)        // 可选：QUIC 承载
// 或者逐连接：s.ServeConn(conn)
```
UDP 流里是连续的记录 `[长度 2B = len(地址)+len(负载)][地址][负载]`，地址编码同 SOCKS5（1=IPv4，3=域名，4=IPv6，后跟 2 字节端口），双向相同。

## 8. 稳定性承诺与当前限制

- 稳定：本文件列出的类型、字段、方法、URI 参数和语义。
- 可能增加：Observer 新方法会以**新接口**（如 `ObserverV2`）的形式出现，内核用类型断言探测，旧实现不受影响。
- 当前限制（v1 首版）：
  - 承载间流迁移（规格 §4.3 完整版）未实现，且经 2026-11-28 真实链路评估决定暂不实现（短传输走 UDP 没有收益）；UDP 承载判定失效时，只有“尚未收到任何响应字节”的流会在 TCP 上重开。突发额度超过约 1 秒的 UDP 限速器能骗过 2 秒探测，这时已经开在 UDP 上的长流会停在限速值直到结束，新流约 20 秒内回到 TCP。
  - 规格 §9.5 的竞速开流以“对冲开流”的形式实现：服务端按对冲 ID 去重，目标只会收到一次请求；但它只救“开流帧被卡住”的情况，已经开始下发的响应被丢包卡住时不会迁移。
  - 高峰时段学习（§9.6）只保存在内存里，重启后从先验重新开始。
  - 本内核**无法在本地验证对真实 GFW 的抵抗力**，只验证功能与性能。
