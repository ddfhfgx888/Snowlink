# snowlink 服务端

单二进制、单配置文件的 Linux 服务端。目标：1 核 1 GB，≥ 300 Mbit/s（实测见 `BENCHMARK.md`）。

## 一键交互式安装（推荐）

```sh
wget -O install.sh https://github.com/ddfhfgx888/Snowlink/releases/latest/download/snowlink-install.sh
less install.sh                                      # 先看一遍；也可 sha256sum 后与发布页公布的哈希核对
sudo bash install.sh                                 # 打开菜单；装好后以后直接运行 `snowlink`
```

菜单：1 一键推荐安装 · 2 安装/更新 · 3 配置 SSL（自动证书 HTTP-01 / TLS-ALPN / Cloudflare DNS-01，或已有证书文件，或自签名）· 4 修改端口/域名/密码/传输模式/带宽/伪装站点 · 5 节点信息、`snowlink://` 链接与自适应订阅链接（装了 `qrencode` 还有二维码）· 6 启动/停止/重启/状态/日志 · 7 卸载。
传输模式三选一，写进分享链接的 `udpmode`：自动（`auto`，默认 TCP 优先，可选 `split=1`）、TCP 单模式（`off`）、UDP 单模式（`force`）；TCP 单模式的链接仍保留 `udp=` 端口，之后可在菜单 4 里改（只改链接，不用重启服务）。

要点：
- 下载二进制后必须通过 SHA256 校验才会安装；`SHA256SUMS` 与二进制同源时只能防传输损坏，要防篡改请用 `--sha256 <发布页的哈希>`。也可 `--binary 本地文件`。
- 随机生成密钥；`/etc/snowlink` 下的密钥、令牌、设置文件都是 0600。Cloudflare 令牌只写入 `/etc/snowlink/cf_api_token`（0600，不进命令行、环境、日志、`server.json`）。
- 不动主机上的其他服务：端口被占用会列出占用者并拒绝继续（`-y` 下直接失败）；伪装站点只监听 `127.0.0.1:18080`（默认，被占用会换端口）；也可转发到你已有的网站（`--cover-upstream`）。
- 每次改配置前先用 `snowlink-server check` 校验，启动失败会自动回滚到改动前。
- 1 GB 内存机器：systemd 内存上限与 `GOMEMLIMIT` 按物理内存自动取值；没有 swap 时可选建 512 MB（`--swap`）。
- 自动化：`sudo bash install.sh recommended -y --domain example.com --email me@example.com --cf-token-file /root/cf.token`；旧的环境变量（`ACME_DOMAIN`、`CF_API_TOKEN`、`CERT`/`KEY`、`PORTS` ……）仍然有效，`--help` 列出全部选项。
- 干跑：`--dest DIR --no-systemd` 把所有文件写到 `DIR` 下，不碰 systemd、sysctl 和真实的 `/etc`。

下面的 `install.sh`（`server/deploy/install.sh`）是随发布包附带的旧式脚本，保留给没有交互需求的场景。

## 手动安装

```sh
GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o snowlink-server ./cmd/snowlink-server
scp snowlink-server server/deploy/* root@VPS:/root/snowlink/
# 有域名（最省事）：服务端自己申请并自动续期免费证书（Let's Encrypt，失败时换 ZeroSSL）
ssh root@VPS 'cd /root/snowlink && ACME_DOMAIN=example.com ACME_EMAIL=me@example.com PORTS="443 8443 2053" ./install.sh ./snowlink-server'
# 443/80 从外面进不来时：用 Cloudflare DNS 验证（令牌只写进 /etc/snowlink/cf_api_token，0600）
ssh root@VPS 'cd /root/snowlink && ACME_DOMAIN=example.com ACME_EMAIL=me@example.com CF_API_TOKEN=<令牌> ./install.sh ./snowlink-server'
# 已经有证书（certbot / acme.sh 签好的）
ssh root@VPS 'cd /root/snowlink && CERT=/etc/letsencrypt/live/example.com/fullchain.pem KEY=/etc/letsencrypt/live/example.com/privkey.pem PORTS="443 8443 2053" ./install.sh ./snowlink-server'
# 没有域名：自签名证书，客户端按分享链接里的指纹固定它
ssh root@VPS 'cd /root/snowlink && NAME=example.com PORTS="443 8443 2053" ./install.sh ./snowlink-server'
```

`install.sh` 会：安装二进制、生成密钥与 `/etc/snowlink/server.json`（已存在则不覆盖）、写入 `/etc/sysctl.d/99-snowlink.conf`（BBR + fq、关闭空闲后慢启动、32 MB 缓冲）、安装并启动 systemd 单元（DynamicUser、内存上限 750 MB）。
`INITCWND=1` 会把默认路由的初始窗口设为 20（重启后失效，需要时自行写进网络配置）。

```sh
snowlink-server uri -c /etc/snowlink/server.json -host 203.0.113.7   # 打印分享链接
snowlink-server check -c /etc/snowlink/server.json                   # 校验配置
snowlink-server genkey                                               # 新密钥（加用户时用）
snowlink-server selfsign -name example.com -dir /etc/snowlink        # 生成自签名 cert.pem / key.pem
```

## 配置字段

| 字段 | 说明 | 默认 |
|---|---|---|
| `listen` | **统一写法**：每个地址同时监听 TCP 和 UDP（QUIC），端口号相同；它的第一个端口是分享链接的主端口 | 推荐 |
| `listen_tcp` | 额外的只走 TCP 的端口；建议总共 3–6 个端口 | 空 |
| `listen_udp` | 额外的只走 UDP 的端口；`listen` 和它都为空则不提供 UDP 承载 | 空 |
| `users[].name/key` | 用户名与 32 字节密钥（base64url）；可选单用户限额 `max_sessions`、`max_udp_mbps` | 必填 |
| `tls.cert` / `tls.key` | 服务端自己的证书链与私钥（PEM），和普通网站一样；相对路径相对于配置文件所在目录。文件被 certbot 等更新后一分钟内自动换上 | 必填（用 `tls.acme` 时可省略） |
| `tls.acme` | 自动申请、续期免费证书，见下节 | 关闭 |
| `tls.server_name` | 写进分享链接的 SNI | 证书里的第一个域名（ACME：第一个域名） |
| `cover.upstream` / `cover.http2` | 明文 HTTP 地址（如本机 nginx 的 `127.0.0.1:8080`）；完成 TLS 但没通过认证的访问者看到的就是它（QUIC 自动提供原生 HTTP/3 回落；`cover.http2: true` 额外开启 TCP HTTP/2 伪装回落） | 空 = 内置 404 / `false` |
| `dns.servers` / `prefer` | 服务端解析目标域名用的 DNS；`ipv4`/`ipv6` 优先 | 系统解析器 |
| `outbound.allow_private` | 允许代理到内网/回环/CGNAT/NAT64 地址 | false（防止被当跳板打内网） |
| `outbound.block_ports` / `block_domains` / `block_cidrs` | 出站 ACL 拦截规则（端口列表、域名后缀、IP CIDR） | 空 |
| `limits.max_sessions` / `max_sessions_per_user` / `max_fallbacks` | 全局 / 单用户并发会话上限（TCP+QUIC 统一生效，超限连接走伪装回落）与并发回落上限 | 512 / 0 / 256 |
| `limits.memory_mb` | 接收缓冲（已收到、应用还没读走的数据）的总预算；用满后流控窗口不再增长 | 256 |
| `limits.max_udp_mbps` | 客户端可请求的 Brutal 发送速率上限（对应 HY2 服务端的带宽上限） | 0 = 不限 |
| `padding` / `inner_tls_pad` / `pad_targets` | 握手期填充 / 内层 TLS 握手填充 / 自定义下发填充区间（经 `Settings` TLV 协商） | true / true / 默认 |
| `congestion` | 面向客户端的 TCP 拥塞控制 | `bbr` |
| `notsent_lowat` | `TCP_NOTSENT_LOWAT`，降低负载下的交互延迟 | 131072 |
| `stats_listen` | 本机统计端口（如 `127.0.0.1:9090`）：`/` 返回实时 JSON 统计、`/metrics` 返回 Prometheus 指标，**不要暴露到公网** | 关闭 |
| `subscription` | 自适应订阅链接，见下节 | 关闭 |

> **热重载与优雅停机**：修改用户、限额或出站 ACL 后，执行 `sudo kill -HUP $(pidof snowlink-server)` 即可热重载配置而不断开现有连接；`SIGINT`/`SIGTERM` 会先停止接收新连接，等正在传输的流结束（最多 5 秒）再退出；没有流在传输时立即退出，客户端会收到关闭通知并自行重连。

## 订阅链接（自适应）

一个地址给所有客户端：服务端按 `User-Agent` 返回对应格式，也可以在末尾加 `?target=` 指定。

| 客户端 | 识别 | 返回 |
|---|---|---|
| Clash Verge、OpenClash、Mihomo Party、FlClash、ClashMeta for Android | UA 含 `clash` / `mihomo` / `meta` / `stash`，或 `?target=clash` | 完整的 mihomo YAML（`type: snowlink` 节点、`PROXY` 选择组，多个节点时加 `AUTO` 测速组，私网与 `GEOIP,CN` 直连）。需要带 snowlink 的 mihomo 内核 |
| sing-box / snowbox | UA 含 `sing-box` / `snowbox` / `SFA/` 等，或 `?target=singbox` | 完整的 sing-box JSON（`type: snowlink` 出站、mixed 入站 127.0.0.1:2080；SFA/SFI/SFM 图形客户端自动加 tun，`&tun=1/0` 可覆盖） |
| v2rayN、v2rayNG、其他 | 默认，或 `?target=v2ray` | `snowlink://` 链接逐行，整体 base64 |
| 调试 | `?target=plain` | 同上，不做 base64 |

```json
"subscription": {
  "listen": ["0.0.0.0:2096", "[::]:2096"],
  "token": "<至少 16 位 A-Z a-z 0-9 _ ->",
  "host": "example.com",
  "params": "udpmode=off&up=30&down=200",
  "name": "hk"
}
```

- 地址是 `https://<host>:<端口>/<token>`，`snowlink-server sub-url -c server.json` 打印它；`snowlink-server sub -c server.json -target clash` 在本机直接输出内容。其他路径一律 404。
- 走 HTTPS，用节点自己的证书（ACME 续期后自动换上）；证书是 CA 签发的而 `host` 是 IP 时，地址里换成证书域名。自签名证书时客户端拉订阅要允许不受信任的证书。
- 每个用户一个节点（多个用户时名字是 `<name>-<用户名>`），`links` 里还能附加其他服务器的 `snowlink://` 链接。端口、UDP 端口、端口跳跃范围、证书指纹都取自当前配置，`params` 补上服务端配置里没有的客户端字段（`udpmode`、`up`/`down`、`cc`、`split`）。
- 安装脚本默认开启（端口 2096，被占用就随机），菜单 4 → 8 可改端口、重置令牌、改名或关闭；`--sub-port N|off`、`--sub-name` 用于非交互安装。改了传输模式或地址后服务会重启一次，客户端点“更新订阅”即可拿到新设置。

## 自动证书（ACME）

```json
"tls": {
  "acme": {
    "domains": ["example.com"],
    "email": "me@example.com",
    "ca": ["letsencrypt", "zerossl"],
    "challenges": ["tls-alpn", "http"]
  }
}
```

| 字段 | 说明 | 默认 |
|---|---|---|
| `domains` | 证书里的域名，第一个也是默认 SNI；HTTP/TLS-ALPN 验证要求它解析到本机 | 必填 |
| `email` | 在 CA 登记的联系邮箱（到期提醒）；ZeroSSL 没有单独给 EAB 时必须填 | 空 |
| `ca` | 按顺序尝试，一个失败换下一个：`letsencrypt`、`zerossl`，或任意 ACME 目录 URL | `["letsencrypt","zerossl"]` |
| `staging` | 用 Let's Encrypt 测试 CA（证书不受信任，限额宽松），调通后关掉；ZeroSSL 没有测试 CA，开启时跳过 | false |
| `challenges` | `tls-alpn`（外部 443）、`http`（外部 80，只在验证时临时监听）、`dns`（不需要任何入站端口） | 配了 `dns` 时 `["dns"]`，否则 `["tls-alpn","http"]` |
| `http_port` / `tls_alpn_port` | 外部 80/443 被 DNAT 到别的本地端口时填本地端口 | 80 / 443 |
| `dns.provider` | 目前支持 `cloudflare`（令牌需要该域的 Zone:DNS:Edit 权限） | — |
| `dns.api_token_env` / `dns.api_token_file` | 令牌从环境变量或文件读（文件相对配置文件目录，配合 systemd `LoadCredential`）；**不要把令牌写进配置** | `CF_API_TOKEN` |
| `dns.resolvers` / `dns.propagation_timeout` | 检查 TXT 记录生效用的 DNS、等待秒数 | 权威 DNS / 120 |
| `eab_kid_env` / `eab_hmac_env` | 需要 EAB 的 CA（ZeroSSL、Google、私有 CA）的凭据所在**环境变量名** | 空（ZeroSSL 用 email 自动获取） |
| `storage` | 账户私钥与证书目录（目录 0700、文件 0600） | `$STATE_DIRECTORY/acme`，即 `/var/lib/snowlink/acme` |
| `ca_root` | 额外信任的 CA 根（私有 CA / Pebble 测试） | 系统根 |
| `key_type` | `p256`、`p384`、`rsa2048` | `p256` |

- 证书由同一个监听端口提供：TCP 和 QUIC、伪装站点和隧道用的是同一张证书。TLS-ALPN 验证由 snowlink 自己的 443 监听应答（它占着 443 时）；没占 443 就在验证期间临时监听，HTTP 验证同理临时监听 80，验证完就关。
- 启动时先读已存的证书；还没有证书时先用手动的 `tls.cert/key`（若配置了），否则用一张临时自签名证书顶着，后台按退避重试申请。
- 到期前约 1/3 有效期自动续期，下一个新连接就用新证书，**已有连接不断**，不需要重启。
- 证书是 CA 签发的，分享链接里不带 `pin`。`staging` 证书客户端不认，只用来测试申请流程。
- `check` / `uri` 不联网；凭据只在 `run` 启动时从环境变量或文件读取，不进日志。
- 本地用 Pebble 测试：`PEBBLE_SRC=$(go env GOMODCACHE)/github.com/letsencrypt/pebble/v2@v2.10.1 sh server/acme_pebble_test.sh`。

## 一个节点，两个通道

服务端的 TCP 和 UDP 是同一个节点的两个通道，`uri` 命令给每个用户只打印**一条**链接，里面同时带 TCP 端口和 `udp=` 端口（用 `listen` 时两者端口号相同）。客户端只需要导入这一条：默认自动在 TCP 和 UDP 之间切换，要手动锁定就在同一条链接上加 `udpmode=off`（锁 TCP）或 `udpmode=force`（锁 UDP），不要建两个节点。IPv4 和 IPv6 也可以合成一条：`-host` 写一个地址，在链接后面加 `alt=` 写另一个。

### 分享链接格式

```
snowlink://<key>@<host>:<port>?ports=...&udp=...&sni=...&pin=...#<name>
```

`snowlink-server uri -c /etc/snowlink/server.json -host <公网地址>` 会按配置打印。例（用默认 `PORTS="443 8443"`、自签名证书时）：

```
snowlink://<key>@203.0.113.7:443?pin=<指纹>&ports=443%2C8443&sni=example.com&udp=443#me
```

| 参数 | 含义 |
|---|---|
| `<key>` | 用户密钥（base64url），等于密码，不要公开 |
| `<host>:<port>` | 主地址和第一个 TCP 端口；IPv6 写成 `[2001:db8::7]` |
| `ports` | 全部 TCP 端口（只有一个端口时省略） |
| `udp` | UDP（QUIC）端口；用 `listen` 时和主端口相同；没有这个参数 = 不用 UDP |
| `alt` | 另一个地址，IPv4+IPv6 合成一条链接时手动加，如 `alt=[2001:db8::7]` |
| `sni` | TLS 服务器名；和 host 相同时省略，host 是 IP 时必有 |
| `pin` | 只在自签名证书时出现；用 CA 证书时没有 |
| `udpmode` | 客户端可选：`auto`（默认，自动切换）/ `off`（锁 TCP）/ `force`（锁 UDP） |
| `split` | 客户端可选，见下 |
| `up` / `down` | 客户端可选带宽（Mbps）；填了的方向用 Brutal，否则 BBR |

`udpmode`、`split`、`up`、`down` 是客户端偏好，服务端 `uri` 不打印，需要时手动加在链接后面。完整说明见仓库根目录 `API.md` §2.1 和 §3。

### 可选策略 `split=1`（默认关）

给 UDP 长期被限速、但没有被完全封的网络用的。开了以后，客户端发现 UDP 能通但不比 TCP 快（被限速时就是这样）时，不整条放弃 UDP，而是进入 `limited` 状态：DNS、语音、游戏这类 UDP 流量走 QUIC，所有 TCP 流（网页、下载）都走 TCP；没有 UDP 流量时会定期重新测速，UDP 明显快过 TCP 就回到 `active`。

- 好处：限速网络里 UDP 应用不用经过 TCP 隧道（没有队头阻塞），大下载也不会被丢到限速的 UDP 上。
- 代价：多保持一条 QUIC 连接。
- 测速只测 2 秒，远距离线路上 UDP 很少“明显更快”，所以开了以后即使 UDP 没被限速，状态也常停在 `limited`，效果同上，没有坏处。
- 没做的部分：“短时间爆发走 UDP、长下载走 TCP”需要流在中途换通道，目前不支持。
- 服务端不需要任何改动，`split` 只在客户端链接或配置里设置。

## 握手方式与证书

外层是**标准 TLS，用服务端自己的证书**（和 AnyTLS 相同的思路），认证在加密隧道里面进行：客户端完成 TLS 后的第一个记录里带一个与本次 TLS 会话绑定的令牌。没有密钥的访问者（浏览器、探测器）完成 TLS 后看到的是一个普通网站。QUIC 通道使用同一张证书。

- **推荐：真实域名 + CA 签发的证书**。域名解析到本机，客户端按系统根证书正常校验，分享链接里不需要 `pin`。证书续期后把新文件拷到 `/etc/snowlink/` 并 `systemctl restart snowlink`（systemd 单元用 LoadCredential 读取证书，不重启读不到新文件；直接运行二进制时会在一分钟内自动重载）。
- **没有域名：自签名证书**。`uri` 命令会自动在链接里加 `pin=`（证书公钥的 SHA-256），客户端只认这一张证书。从外面看这是“一个用自签名证书的站点”，比真实证书更可疑，仅作为备选。
- `cover.upstream` 建议配一个真实的站点（同机 nginx 监听 `127.0.0.1:8080`，明文 HTTP）。内置的 404 页面是 Go 标准库的样子，容易被认出不是常见的 Web 服务器。
- 服务端只协商 `http/1.1`（未认证的流要原样交给 HTTP/1.1 站点），浏览器访问不受影响。

## UDP 发包策略（与 Hysteria 2 相同）

客户端填了带宽（`up`/`down`，Mbps）的方向用 Brutal 按该速率发送，没填的方向用 BBR（2026-11-28 起是不因随机丢包减速的档位）。在此之上保留两条保护：丢包率连续 5 秒超过 25% 或检测到限速平台时退出 Brutal 或降到平台速率的 0.9 倍；`limits.max_udp_mbps` 可以给客户端请求的速率封顶。带宽请按线路真实带宽填，填高了只会多发重传。

## UDP 端口跳跃（可选，Hysteria 2 式）

在配置里加一个端口段即可：

```json
"listen": ["0.0.0.0:443"],
"udp_hop_ports": "20000-20100"
```

服务端会：
- 添加、删除 `iptables` / `ip6tables` 的 REDIRECT 规则，把 20000–20100 的 UDP 全部转到第一个 UDP 监听端口（已有同样规则则不动它）。以 root 运行时服务端自己在启动时加、退出时删；用自带的 systemd 单元（非特权 DynamicUser）时，由单元里以特权运行的 `snowlink-server hop-rules add|del -c /etc/snowlink/server.json` 完成，需要 `iptables` 命令存在。添加失败时日志里会给出手动命令。想自己管防火墙就加 `"udp_hop_manual": true`，规则等价于：
  ```sh
  iptables  -t nat -A PREROUTING -p udp --dport 20000:20100 -j REDIRECT --to-ports 443
  ip6tables -t nat -A PREROUTING -p udp --dport 20000:20100 -j REDIRECT --to-ports 443
  ```
- 关闭 QUIC 的 UDP GSO（测试台上 GSO 与 REDIRECT 同时用时 100 Mbit/s 链路只剩 7~9 Mbit/s，关掉后恢复，CPU 约多 4%）；
- `snowlink-server uri` 生成的链接带上端口段（`udp=443,20000-20100`），客户端看到端口段就默认每 30 秒跳一次，可在链接里加 `hop=20s` 调整或 `hop=0` 关闭。

云厂商的安全组/防火墙要放行整个 UDP 端口段。端口跳跃只是让单个五元组的寿命变短，**不保证**能绕过任何封锁。

## 安全说明

- 密钥只存在 `/etc/snowlink/server.json`，不要提交到任何仓库，不要截图外发分享链接。
- 私钥文件权限保持 0600；自签名证书的私钥泄露等于任何人都能冒充本服务端。
- **本项目无法在本地验证对真实 GFW 的抵抗力**，只验证了功能与性能。
