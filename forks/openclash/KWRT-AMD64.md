# Kwrt 25.12（x86_64）+ OpenClash：换上 snowlink 内核，短清单

文件（项目文件库）：`forks/dist/openclash/mihomo-linux-amd64.gz`
SHA256（gz）：`43c904718c020064e8bea8dcaeab9850081fd9f784c9a8e1c58ac68182918553`
（若走分片：`forks/dist/openclash/parts/mihomo-linux-amd64.gz.part0`、`.part1`，`cat` 拼回去再核对。）

## 〇、先把 OpenClash 的核心类型切到 Meta（必须）

OpenClash 若处于 Smart 模式，启动时会检查 `clash_meta -v` 里有没有 `smart`，没有就自动下载官方 Smart 内核把我们的盖掉。所以先切回 Meta：

    uci set openclash.config.smart_enable=0; uci set openclash.config.core_type=Meta; uci commit openclash

（也可以在 LuCI 的 OpenClash 更新页把 Smart 关掉、内核类型选 Meta。）

## 一、换内核（在路由器 SSH 里）

1. 先把 `mihomo-linux-amd64.gz` 传到路由器 `/tmp/`（电脑上执行：`scp mihomo-linux-amd64.gz root@<路由器IP>:/tmp/`）。
2. 核对并解压，先试跑：

       cd /tmp
       sha256sum mihomo-linux-amd64.gz          # 必须等于上面的 SHA256
       gunzip -f mihomo-linux-amd64.gz && chmod 755 mihomo-linux-amd64
       ./mihomo-linux-amd64 -v                   # 应打印：Mihomo Meta v1.19.34-snowlink.835da7b linux amd64 …

3. 停 OpenClash、备份原内核、替换：

       /etc/init.d/openclash stop
       cp /etc/openclash/core/clash_meta /etc/openclash/core/clash_meta.orig
       mv /tmp/mihomo-linux-amd64 /etc/openclash/core/clash_meta
       chmod 755 /etc/openclash/core/clash_meta
       /etc/openclash/core/clash_meta -v

   （内核路径就是 `/etc/openclash/core/clash_meta`。如果 `ls /etc/openclash/core/` 里没有，再看 `/tmp/etc/openclash/core/`，换到那里。）
4. 关掉内核自动更新：LuCI → 服务 → OpenClash → 全局设置/更新设置里，关闭“自动更新内核”，也不要点“更新内核”，否则会被官方内核盖回去。

## 二、用节点

1. 复制 `snowlink-v6-node.yaml`，把 `<KEY>` 换成真实密钥，保存成 `snowlink.yaml`。
2. LuCI → OpenClash → 配置订阅 → 配置文件管理 → 上传 `snowlink.yaml`，选它为当前配置。
3. **IPv6 要开**：若节点域名（如 `v6.example.com`）只有 IPv6 地址，请在 OpenClash 的“DNS 设置”里打开“IPv6 DNS 解析”，“流量控制”里打开“IPv6 代理”，并确认路由器本身能 `ping6` 通外网，否则内核解析不到服务器地址。
4. 重启并看日志：

       /etc/init.d/openclash restart
       tail -f /tmp/openclash.log

   日志里不应出现 `unsupport proxy type: snowlink`（说明内核没换成功），也不应出现 “Core is not Detected installed”/“Download”（说明 OpenClash 又去下载内核了，回到第〇步检查）。
   检查内核没被盖：`/etc/openclash/core/clash_meta -v` 必须仍是 `…snowlink.835da7b`。

## 三、回滚

    /etc/init.d/openclash stop
    cp /etc/openclash/core/clash_meta.orig /etc/openclash/core/clash_meta
    /etc/init.d/openclash restart

## 说明
- amd64 内核在沙箱里用真服务端回环测试过，但没在 Kwrt 上跑过，所以第 2 步的 `-v` 试跑和第 3 步的日志检查别省。
- 如果 v6 不通，可改用 IPv4 链接（同样格式，将主机换成 IPv4 域名或 IP + `sni=` 参数）。
