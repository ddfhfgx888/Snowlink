# OpenClash + snowlink（内核：mihomo，基于核心提交 835da7b）

状态：内核已用真实服务端在 Linux amd64 上跑通（YAML 的 `uri` + `split`，经 mihomo 的 HTTP 代理访问到回环页面）；
arm64 / arm / mipsle / mips 只交叉编译通过，**没在 OpenWrt 设备上跑过**。OpenClash 的 LuCI 界面没有 snowlink 的表单，用“上传配置文件”的方式。

## 1. 一条命令查出路由器架构（SSH 登录路由器后执行）

    echo "uname=$(uname -m)  openwrt_arch=$(. /etc/openwrt_release; echo $DISTRIB_ARCH)  endian_bit=$(echo -n I | hexdump -o | awk '{print substr($2,6,1); exit}')"

按输出选文件：

| 输出里有 | 用这个文件 |
|---|---|
| `aarch64`（openwrt_arch 形如 aarch64_cortex-a53 / aarch64_generic） | `mihomo-linux-arm64.gz` |
| `x86_64` | `mihomo-linux-amd64.gz` |
| `armv7l`（openwrt_arch 形如 arm_cortex-a7_neon-vfpv4 / arm_cortex-a9） | `mihomo-linux-arm.gz`（ARMv7 软浮点兼容，ARMv5/v6 不支持） |
| `mips` 且 openwrt_arch 以 `mipsel_` 开头（endian_bit=1） | `mihomo-linux-mipsle.gz`（softfloat） |
| `mips` 且 openwrt_arch 以 `mips_` 开头（endian_bit=0） | `mihomo-linux-mips.gz`（softfloat） |

不确定就把整行输出发回来。二进制约 50 MB（压缩后约 18 MB）：先看 `df -h /etc/openclash /tmp`，flash 不够的设备内核只能放 /tmp（重启后要重新放）或用 extroot。

## 2. 安装内核

**先把 OpenClash 核心类型切到 Meta**（Smart 模式会因版本串里没有 `smart` 而自动下载官方内核覆盖本内核）：`uci set openclash.config.smart_enable=0; uci set openclash.config.core_type=Meta; uci commit openclash`

文件在 `forks/dist/openclash/`（也有拆成每片 ≤10 MB 的 `parts/`，用 `cat 文件.gz.part* > 文件.gz` 拼回，`SHA256SUMS` 核对）。

    # 电脑上：把 mihomo-linux-<arch>.gz 传到路由器 /tmp
    scp mihomo-linux-arm64.gz root@192.168.1.1:/tmp/
    # 路由器上：
    cd /tmp && sha256sum mihomo-linux-arm64.gz          # 与 SHA256SUMS 对照
    gunzip -f mihomo-linux-arm64.gz && chmod 755 mihomo-linux-arm64
    ./mihomo-linux-arm64 -v                              # 应打印 Mihomo Meta v1.19.34-snowlink.835da7b …，说明架构对
    /etc/init.d/openclash stop
    mkdir -p /etc/openclash/core
    [ -f /etc/openclash/core/clash_meta ] && [ ! -f /etc/openclash/core/clash_meta.orig ] && cp /etc/openclash/core/clash_meta /etc/openclash/core/clash_meta.orig
    mv /tmp/mihomo-linux-arm64 /etc/openclash/core/clash_meta
    chmod 755 /etc/openclash/core/clash_meta
    /etc/openclash/core/clash_meta -v

注意：
- OpenClash 把 Meta 内核固定叫 `/etc/openclash/core/clash_meta`（小闪存设备在 `/tmp/etc/openclash/core/`）。
- 在 OpenClash 里**关闭内核自动更新**，不要点“更新内核”，否则会换回官方内核。
- 回滚：`cp /etc/openclash/core/clash_meta.orig /etc/openclash/core/clash_meta`。

## 3. 用节点

1. 把 `snowlink-example.yaml` 复制一份，填入你的链接（`snowlink-server uri` 的输出）。
2. LuCI → 服务 → OpenClash → 配置订阅 → 配置文件管理 → 上传配置文件，选择该 YAML，并设为当前配置。
3. 启动或重启：`/etc/init.d/openclash restart`（日志：`tail -f /tmp/openclash.log`）。
4. OpenClash 会给所有出站应用全局 `routing-mark`/`interface-name`，内核已把它们设到 snowlink 自己的 socket 上（SO_MARK / SO_BINDTODEVICE），所以透明代理模式下不会自己绕回自己。

## 没做的
- LuCI “添加服务器”表单与订阅里的 `snowlink://` 解析（需要改 UCI、Ruby、JS 三层）。
- 入站。
