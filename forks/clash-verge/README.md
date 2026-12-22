# Clash Verge Snowlink（Clash Verge Rev + snowlink）

定制版 Clash Verge Rev：自带 snowlink mihomo 内核，能直接导入 `snowlink://` 链接。
GPL-3.0，基于上游 `clash-verge-rev`（提交见 `../PINS.txt`），改动全部在 `patches/` 里。非官方版本，和上游无关。

## 和官方版的区别

- **内核**：自带的 `verge-mihomo` 就是 snowlink mihomo（`v1.19.35-snowlink.<提交>`），设置里只有这一个内核。上游从 2.6 起不再内置 Mihomo Alpha，改为切换时现场下载官方版，那样会丢掉 snowlink，所以本版去掉了这个选项。
- **导入 `snowlink://`**：
  - 在「订阅」页的导入框里粘贴一条或多条 `snowlink://` 链接（空格隔开）→ 导入，生成一个本地配置；
  - 或者直接点击/打开 `snowlink://` 链接（安装时注册了 `snowlink:` 协议），自动建一个单节点配置；
  - 订阅链接照常用，客户端 UA 是 `clash-verge/...`，服务端可以按 UA 返回 Clash YAML。
  - 生成的配置里节点写成 `type: snowlink` + `uri: "snowlink://..."`，由内核自己解析，参数和服务端 `snowlink-server uri` 打印的完全一致。
- **不会被换回官方内核**：应用自更新关闭（更新地址指向不存在的本地地址，也不生成更新包），「升级内核」直接报错，不下载上游 mihomo。
- **能和官方版装在一起**：程序名 `Clash Verge Snowlink`、可执行文件 `clash-verge-snowlink`、数据目录 `io.github.snowlink.clash-verge-snowlink`、
  卸载项都和官方版分开；安装/卸载时不再删除官方版的开机自启项、开始菜单和快捷方式。
  - 共用的部分：Windows 的「Clash Verge 服务」（服务模式/TUN 用的系统服务）只有一个，后装的那个会把自己的内核登记进去——
    装了本版以后，官方版的服务模式运行的也是 snowlink 内核（它兼容官方配置）；之后再装官方版，本版要在设置里重装一次服务。
  - `clash://` 链接归最后安装的那个客户端；两个客户端不要同时运行（端口和内核进程名相同）。
  - Linux 的 deb/rpm 和官方版冲突（同名 sidecar 文件），会替换官方版。

## 下载

`dist/<提交>/` 下：
- `Clash.Verge.Snowlink_<版本>_x64-setup.exe`（Windows 安装包）
- macOS：`.dmg`，**未签名**。第一次打开前在终端执行 `xattr -cr "/Applications/Clash Verge Snowlink.app"`，或右键 → 打开。

## 构建

```sh
sh forks/fetch.sh clash-verge
sh forks/clash-verge/build.sh x86_64-pc-windows-msvc dist/d20640f/kernels      # Windows（Git Bash）
sh forks/clash-verge/build.sh aarch64-apple-darwin  dist/d20640f/kernels       # 只能在 Mac 上
```

需要 Rust（rustup，会按 `rust-toolchain.toml` 装 1.100.1）、Node 26 + pnpm 12；Windows 还要 VS Build Tools（C++）。
GitHub Actions 的 `clash-verge` 任务在 Windows / macOS（arm64、x64）/ Ubuntu 上各构建一次。

## 只换官方版的内核

不想装定制版，可以用 `../../tools/replace-core/` 一键替换官方 Clash Verge Rev 的内核并导入链接。
