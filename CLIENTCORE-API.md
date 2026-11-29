# snowlink 客户端内核 API（CLIENTCORE v1，草案但按稳定接口维护）

> 面向 Windows / Android UI 线程。协议内核的公开接口见 `API.md`；本文件描述其**上层**：
> 路由、DNS、本地代理、TUN、配置/订阅、控制 API。
> 版本规则同 `API.md`：v1 内只做向后兼容的增加。当前状态见文末“实现状态”，**未实现的部分明确标注**。

代码位置：`client/`，**独立 Go module** `snowlink.local/client`
（通过 `replace snowlink.local => ../` 使用 `snowlink.local/api`，不污染协议内核的 go.mod）。

| 包 | 用途 |
|---|---|
| `client/engine` | 核心引擎（Go 库）：生命周期、模式切换、统计、事件 |
| `client/route` | 规则匹配（域名/后缀/关键字/CIDR/GeoIP/geosite/端口） |
| `client/dnsx` | DNS：fake-IP、远程解析、53 端口劫持 |
| `client/inbound` | 本地 SOCKS5 + HTTP(CONNECT/明文) 代理 |
| `client/tun` | TUN 设备 + gVisor 用户态 TCP/IP 栈 |
| `client/profile` | 配置档、订阅（snowlink:// 链接）持久化 |
| `client/ctl` | 本地 HTTP JSON + SSE 控制 API（Windows 用） |
| `client/mobile` | gomobile 绑定层（Android 用，只含基础类型） |
| `client/cmd/snowlink-client` | 命令行守护进程：同时承载 `ctl` |
| `client/fakeup` | 回环/伪造上游，测试用，**不是协议实现** |

---

## 1. 概念

- **模式 `mode`**：`rule`（按规则分流，默认）｜`global`（全部走代理）｜`direct`（全部直连，不经隧道）。运行时随时切换，只影响**新连接**；`block` 规则在 `rule` 模式外无效。
- **入站 inbound**：本地 SOCKS5、HTTP 代理（`127.0.0.1` 固定，端口可配）；TUN（可选）。三者可同时开。
- **动作 action**：`proxy`（走 snowlink 上游）｜`direct`（本机直连，socket 经 `Protect`/绑定物理网卡）｜`block`（TCP 立即 RST/拒绝，UDP 丢弃，DNS 返回 NXDOMAIN）。
- **DNS**：默认 `fakeip`。应用解析域名得到假 IP，连接建立时由假 IP 还原域名；`proxy` 的目标始终用**域名**交给服务端解析（不泄漏、省 1 RTT）；`direct` 的域名由本机经受保护 socket 用 `direct_dns` 解析。TUN 开启时，任意目的的 UDP/TCP 53 都被劫持到内部 DNS。
- **上游 `Upstream`**：对 `snowlink.local/api` 的抽象（见 §7），真内核到位前用 `fakeup`。

---

## 2. 配置 JSON（`engine.Config`）

所有字段可省略，取默认值。

```jsonc
{
  "mode": "rule",                          // rule | global | direct
  "profile": "snowlink://KEY@203.0.113.7:443?ports=443,8443&udp=8443&sni=www.example.com#home",
  // ↑ 也可由 profile 管理器按 id 注入；engine 只接收最终 URI

  "inbound": {
    "socks":  "127.0.0.1:7890",            // "" = 关闭
    "http":   "127.0.0.1:7891",            // "" = 关闭
    "allow_lan": false,                    // true 则允许绑定 0.0.0.0（UI 应提示风险）
    "auth": {"user": "", "pass": ""}       // 可选，SOCKS/HTTP 共用
  },

  "dns": {
    "mode": "fakeip",                      // fakeip | remote（remote：不发假 IP，经隧道解析真实 IP）
    "fakeip_v4": "198.18.0.0/15",
    "fakeip_v6": "fd7a:7a6e:6f77::/64",    // "" = 不返回 AAAA 假地址（AAAA 返回空）
    "proxy_dns":  "https://1.1.1.1/dns-query", // remote 模式或需要真实 IP 时，经上游解析；
                                           // 支持 "udp://ip:53"、"tcp://ip:53"（经 DialTCP）
    "direct_dns": ["system"],              // 直连域名使用；"system" 或 ["223.5.5.5:53", "..."]
    "block_aaaa": false,
    "fakeip_ttl": 1,                       // 秒，应答 TTL
    "hijack": true                         // TUN 下是否劫持 53 端口（默认 true，不建议关）
  },

  "tun": {
    "enabled": false,
    "name": "snowlink0",                   // Windows/Linux 设备名
    "address": "198.18.0.1/15",            // 与 fakeip_v4 同网段，.1 为栈自身
    "address_v6": "fd7a:7a6e:6f77::1/64",
    "mtu": 1400,
    "fd": -1,                              // Android：VpnService.establish() 得到的 fd；>=0 时忽略 name
    "auto_route": true,                    // Windows/Linux：核心自动加/撤销路由；Android 由 VpnService.Builder 负责
    "strict_route": true,                  // 同时拦截 IPv6，防泄漏
    "exclude_routes": []                   // CIDR；这些不进 TUN（上游服务器地址会被自动加入）
  },

  "rules": [                               // 按顺序，首个命中生效
    {"type": "domain_suffix", "value": "example.cn", "action": "direct"},
    {"type": "geosite",       "value": "cn",         "action": "direct"},
    {"type": "geoip",         "value": "cn",         "action": "direct"},
    {"type": "ip_cidr",       "value": "10.0.0.0/8", "action": "direct"}
  ],
  "final": "proxy",                        // 默认动作；缺省 proxy
  "bypass_private": true,                  // 内置：私有/回环/链路本地地址直连（先于 rules）
  "geo": {
    "geoip_file":   "geoip.txt",           // 路径相对 data_dir；可 .gz；不存在则对应规则不匹配并告警
    "geosite_file": "geosite.txt"
  },

  "data_dir": "",                          // 配置/订阅/日志目录；移动端由 App 传入
  "log_level": "info"                      // debug | info | warn | error
}
```

**规则类型**：`domain`（全等）｜`domain_suffix`（`example.com` 匹配自身与所有子域）｜`domain_keyword`｜`domain_regex`｜`ip_cidr`｜`geoip`｜`geosite`｜`port`（`443` 或 `1000-2000`）｜`network`（`tcp`/`udp`）。
可选 `"invert": true`。**域名规则只对带域名的连接生效**（fakeip/SOCKS5 域名/HTTP 代理）；纯 IP 连接依次尝试 IP 类规则。fakeip 连接会同时具有域名，不会因“只有 IP”而跳过域名规则。

**geosite / geoip 文件格式**（本地文本，可 gzip，轻量，便于 UI 下载更新）：

```
# geosite.txt
[cn]
domain:baidu.com         # 后缀匹配
full:www.qq.com          # 全等
keyword:taobao
regexp:^ad[0-9]+\.example\.com$
include:cn-extra         # 引用同文件内另一个分组

# geoip.txt
[CN]
1.0.1.0/24
2400:3200::/32
```
v2ray `.dat` 暂不直接读取（见“未实现”），可先转成文本。

---

## 3. Go 库接口（`client/engine`）

```go
func New(opts Options) (*Engine, error)
type Options struct {
    Config   Config                      // §2
    Upstream Upstream                    // nil → 由 Config.Profile 创建真内核（需内核到位）
    Protect  func(fd uintptr) bool       // Android 必填；Windows/Linux 可 nil（核心自己绑定物理网卡）
    DataDir  string
    Logf     func(level, msg string)
}

func (e *Engine) Start(ctx context.Context) error // 起 inbound、DNS、(TUN)、上游；失败回滚并返回原因
func (e *Engine) Stop() error                      // 撤销路由、关 TUN、关全部连接；幂等
func (e *Engine) SetMode(m Mode) error             // 立即生效于新连接
func (e *Engine) SetRules(r []Rule, final Action) error // 热更新规则（原子替换）
func (e *Engine) ReloadGeo() error
func (e *Engine) Route(target string, network string) Decision // 试算：给 UI “测试域名走哪条”
func (e *Engine) NetworkChanged()                  // 转发 Upstream.ResetNetwork，并刷新物理网卡绑定
func (e *Engine) Status() Status                   // 快照
func (e *Engine) Subscribe() (<-chan Event, func()) // 事件流；取消函数释放；慢消费者丢旧事件
```

### Status / Event

```go
type Status struct {
    Running  bool
    Mode     string                 // rule|global|direct
    State    string                 // 上游状态：idle|connecting|ready|degraded|no_path|closed
    Profile  string                 // 显示名
    Up, Down uint64                 // 累计字节（含直连）
    UpRate, DownRate uint64         // 最近 1 s
    Proxy    api.Stats              // 上游 Stats 原样（Mode/Congestion/...）
    Paths    []api.PathHealth
    Conns    int                    // 当前活动连接数
    TUN      bool
    DNS      DNSStats               // 查询数/假 IP 数/命中缓存/泄漏计数（应恒为 0）
    Error    string                 // 最近一次致命错误
}
type Event struct { Type string; Time time.Time; Data any }
// Type: "status"(状态/模式变化) "stats"(每秒) "path" "log" "conn_open"(采样) "conn_close" "error"
```

---

## 4. 控制 API（`client/ctl`，Windows 推荐）

由 `snowlink-client run --api 127.0.0.1:0 --data-dir <dir>` 启动。启动后在 **stdout 打印一行 JSON**：
`{"api":"127.0.0.1:53211","token":"<随机64位hex>"}`，同时写入 `<data_dir>/ctl.json`（权限 0600）。
UI 线程读取后所有请求带 `Authorization: Bearer <token>`；只监听回环，Host 头必须是回环地址（防 DNS rebinding）；
无 token 一律 401。

| 方法与路径 | 说明 |
|---|---|
| `GET  /v1/status` | `Status` JSON |
| `POST /v1/start` / `POST /v1/stop` | 用当前活动配置启停（body 可选：覆盖 `Config`） |
| `PUT  /v1/mode` `{"mode":"global"}` | 切换模式 |
| `GET/PUT /v1/config` | 读/写 `Config`（写入后若运行中则热应用可热应用的字段，其余返回 `restart_required: true`） |
| `PUT  /v1/rules` `{"rules":[...],"final":"proxy"}` | 热更新规则 |
| `POST /v1/geo/reload` | 重新加载 geo 文件 |
| `POST /v1/route/test` `{"target":"www.baidu.com:443","network":"tcp"}` | 返回命中规则与动作 |
| `GET/POST /v1/profiles`、`GET/PUT/DELETE /v1/profiles/{id}`、`POST /v1/profiles/import` `{"text":"snowlink://..."}` | 配置档（见 §5） |
| `POST /v1/profiles/{id}/activate` | 设为活动配置（运行中则切换上游） |
| `GET/POST /v1/subscriptions`、`POST /v1/subscriptions/{id}/update`、`DELETE ...` | 订阅 |
| `POST /v1/network/reset` | 网络切换时调用 |
| `GET /v1/connections` | 当前连接列表（目标、规则、动作、字节） |
| `GET /v1/events` | SSE：`event: <type>\ndata: <json>\n\n`，每秒一个 `stats` |
| `GET /v1/logs?n=200` | 最近日志 |
| `GET /v1/version` | 版本与能力：`{"tun":true,"platform":"windows",...}` |

错误统一：HTTP 4xx/5xx + `{"error":"code","message":"人类可读"}`。常见 code：`unauthorized` `bad_config` `not_running` `needs_admin` `tun_failed` `no_profile`。

---

## 5. 配置档与订阅（`client/profile`）

存储在 `<data_dir>/`：

```
profiles.json     // 0600，含密钥（snowlink:// 内含 key）
settings.json     // 即 Config（不含 profile）
geoip.txt geosite.txt
logs/
```
`profiles.json`：
```json
{"active":"p_1","profiles":[
  {"id":"p_1","name":"home","uri":"snowlink://…","source":"manual","added":"2026-11-14T00:00:00Z"},
  {"id":"p_2","name":"jp","uri":"snowlink://…","source":"sub:s_1"}],
 "subscriptions":[{"id":"s_1","name":"my","url":"https://…","interval_h":24,"via":"auto","last_update":"…","last_error":""}]}
```
- 订阅内容：每行一个 `snowlink://` 链接，或整体 base64（标准或 URL-safe）；空行与 `#` 开头行忽略；无法解析的行跳过并计入 `skipped`。
- 订阅更新会**替换** `source` 为该订阅的配置档，保留 `active`（按 name+server 匹配；匹配不到则保持原活动档并告警）。
- 拉取订阅 `via`：`direct`｜`proxy`（经本地代理）｜`auto`（默认：先直连，失败且核心在运行则走代理）。
- 密钥不进日志、不进事件、不进 `/v1/status`；`/v1/profiles` 返回的 `uri` 默认**掩码密钥**（形如 `snowlink://****@host…`），要完整 URI 用 `GET /v1/profiles/{id}?reveal=1`（二维码/复制时用）。

---

## 6. 平台：权限与 TUN 如何启动

### Windows
- **不用 TUN**（SOCKS/HTTP + 系统代理）：普通权限即可。系统代理开关由 `PUT /v1/sysproxy {"enabled":true}` 完成（写当前用户注册表 `Internet Settings` 并广播变更；退出时必须恢复）。*（未实现，见文末）*
- **TUN**：需要管理员权限与 `wintun.dll`（与 `snowlink-client.exe` 同目录；由 UI 随安装包带上，核心不下载）。推荐做法：UI 以普通权限运行，需要 TUN 时用 `ShellExecute runas` 启动提权的 `snowlink-client.exe run --api … --tun`；UI 用本节 token 连接。非管理员启动 TUN 会返回 `needs_admin`。
- 防环路：核心的上游与直连 socket 用 `IP_UNICAST_IF` 绑定到物理网卡（`Protect` 自动实现，无需 UI 参与）。
- 停止时核心撤销自己加的路由；崩溃残留可用 `snowlink-client cleanup` 清除。*（未实现）*

### Android
- UI 线程实现 `VpnService`，用 Builder 设置地址/路由/DNS/MTU（地址须与 `tun.address` 一致；DNS 指向 `tun.address` 的 .1 / 栈自身；路由 0.0.0.0/0 与 ::/0；`addDisallowedApplication` 排除自身包名可不加，因为用 `protect`）。
- `establish()` 得到 `ParcelFileDescriptor`，`detachFd()` 后把 int 传给 `mobile.Core.Start(configJSON, fd)`。
- **必须**实现 `Protector.protect(fd)`（= `VpnService.protect(int)`），否则出站 socket 回环。
- 网络变化（`ConnectivityManager.NetworkCallback`）调用 `Core.NetworkChanged()`。
- gomobile 层只用基础类型与接口，见 `client/mobile`（草案）：
  ```go
  type Protector interface{ Protect(fd int) bool }
  type EventSink interface{ OnEvent(json string) }       // 回调线程由 Go 决定，Java 侧需切线程
  func NewCore(dataDir string, p Protector, s EventSink) *Core
  func (c *Core) Start(configJSON string, tunFd int) string      // 返回 "" 或错误文本
  func (c *Core) Stop()
  func (c *Core) SetMode(mode string) string
  func (c *Core) Status() string                                 // JSON
  func (c *Core) ImportLinks(text string) string                 // JSON：{added,skipped,errors}
  func (c *Core) Profiles() string / SetActive(id string) string / UpdateSubscription(id string) string
  func (c *Core) NetworkChanged()
  ```

### Linux（测试/开发）
- 需要 root 或 `CAP_NET_ADMIN`；创建 TUN 设备与路由，防环路用 `SO_MARK=0x1c6e` + `ip rule fwmark … lookup main`（核心自动设置）。测试在 netns 内进行。

---

## 7. 上游抽象（内部，但 UI 线程用 fake 时需要知道）

```go
// 与 snowlink.local/api.*Client 的方法子集一致，*api.Client 直接满足。
type Upstream interface {
    Start(ctx context.Context) error
    Close() error
    DialTCP(ctx context.Context, target string) (net.Conn, error)
    DialTCPWait(ctx context.Context, target string) (net.Conn, error)
    ListenUDP(ctx context.Context) (api.UDPConn, error)
    SetObserver(o api.Observer)
    Stats() api.Stats
    Health() []api.PathHealth
    ResetNetwork()
}
```
`fakeup.New(opts)` 返回满足该接口的回环实现：DialTCP 直接连本机真实目标（可映射表重定向到本地测试服务器）、可注入延迟/丢包/断开、记录**它被要求拨号的 target 字符串**（用于断言 DNS 不泄漏：代理目标必须是域名）。

---

## 8. 实现状态（随提交更新）

见 `client/STATUS.md`。首版承诺范围：§2 配置全部字段；§3；§4 除 `sysproxy`；§5；Linux TUN；Windows TUN 代码可交叉编译但**未在 Windows 上实测**；Android 绑定可 `gomobile bind` 但**未在真机实测**。

**已知不做/后做**：v2ray `.dat` 解析；进程名规则；`sysproxy`；`cleanup` 子命令；TUN 上的 ICMP 回包仅做 echo 应答于栈地址；QUIC/HTTP3 经 UDP 关联转发（走 `ListenUDP`，依赖上游 UDP 通道）。

**重要说明**：协议内核（`api.NewClient`）尚未落地，上述一切目前基于 `fakeup` 测试，**没有任何真实链路数据**。
