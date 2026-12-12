# snowlink 一键换内核 + 导入

给不想换掉整个官方客户端的人：把官方客户端的内核换成 snowlink 内核（mihomo / snowbox / snowxray），
再把订阅链接或 `snowlink://` 分享链接导进去。原内核自动备份，一条命令还原。

核心路径都按各客户端上游源码核对过（2026-11）。「测试」一栏：✓ = 在本机用模拟的安装目录/替身程序跑过；✓✓ = 对着真实客户端代码跑通；— = 只写了，没跑过。

| 平台 | 客户端 | 换哪个内核 | 导入 | 测试 |
|---|---|---|---|---|
| Windows | Clash Verge Rev | `verge-mihomo.exe` + `verge-mihomo-alpha.exe` | 自动（`clash://` 深链） | ✓✓ |
| Windows | Mihomo Party / Clash Party | `resources\sidecar\mihomo(-alpha).exe` | 自动（`clash://`） | ✓（替换），导入 — |
| Windows | Clash Nyanpasu | 安装目录 `mihomo.exe` + `mihomo-alpha.exe` | 自动（`clash://`） | ✓（替换），导入 — |
| Windows | GUI.for.Clash | `<数据目录>\mihomo\mihomo(-alpha).exe` | 自动（命令行传 `clash://install-config`） | ✓（替身程序） |
| Windows | GUI.for.SingBox | `<数据目录>\sing-box\sing-box(-latest).exe` → snowbox | 自动（`sing-box://import-remote-profile`，snowlink 转成 sing-box `outbounds`） | ✓（替身程序；snowbox `check` 通过） |
| Windows | v2rayN（官方版） | `bin\sing_box\sing-box.exe`、`bin\xray\xray.exe`、`bin\mihomo\mihomo.exe` | 半自动，见下 | ✓ |
| Windows | Clash for Windows（已停更） | `clash-win64.exe` | 自动（`clash://`） | — |
| macOS | Clash Verge Rev、Mihomo/Clash Party、Clash Nyanpasu | `.app` 里的 sidecar | 自动（`clash://`） | ✓（Linux 上模拟） |
| macOS | GUI.for.Clash / GUI.for.SingBox | `~/Library/Application Support/GUI.for.*/…` | 手动（脚本给出文件） | ✓（模拟） |
| macOS | ClashX Meta | 只能换「Alpha 内核」槽位（内置内核有 md5 校验） | 手动 | ✓（模拟）；**现有 d20640f 内核过不了它的版本号格式检查**，要等下一批内核（已改 `forks/build.sh`） |
| OpenWrt | OpenClash | `/etc/openclash/core/clash_meta` | 自动（UCI） | — |
| OpenWrt | nikki（luci-app-nikki） | `/usr/bin/mihomo` 指向的 `/usr/libexec/mihomo(-alpha)` | 自动（`/etc/nikki/profiles` 或新增订阅） | ✓（替身 uci） |
| OpenWrt/Linux | ShellCrash | 把内核放到 `/tmp/CrashCore`，再由 `crash` 菜单加载 | 手动（给出文件/步骤） | ✓（替换） |
| Linux | Clash Verge Rev / Clash Nyanpasu 桌面版 | `/usr/bin/verge-mihomo*` / `/usr/bin/mihomo*` | 自动（`xdg-open clash://`，需要 python3） | — |
| Linux | GUI.for.Clash / GUI.for.SingBox | `~/.local/share/GUI.for.*/…` | 手动 | ✓（替换） |
| Linux | mihomo / sing-box / xray 服务 | `command -v` 找到的那个 | 只生成配置文件 | ✓ |

**换了内核也没用、所以不支持的：**
- FlClash、Throne / NekoBox、Hiddify、Karing：内核不是独立的 mihomo/sing-box 程序，而是各自包装过的内核或动态库，换不了（FlClash 有单独的定制版在做）。
- homeproxy、passwall、v2rayA、Qv2ray：配置是客户端按自己支持的节点类型生成的，没有 snowlink 类型，换了内核也用不上 snowlink 节点。

## 最简单的用法

把发布包里的 `kernels/` 文件夹和 `SHA256SUMS` 放在脚本旁边（或者直接在仓库里运行，脚本会自己找 `dist/<最新>/kernels`）。

- **Windows**：双击 `replace-core-oneclick.cmd` → 同意管理员提示 → 换完后粘贴订阅链接或 `snowlink://` 链接回车。
- **macOS**：双击 `replace-core-macos.command`（第一次可能要右键 → 打开）。
- **OpenWrt**：`sh replace-core-linux.sh --import 'snowlink://...'`
- **OpenWrt 的 OpenClash，从 Windows 电脑操作**：双击 `replace-openclash-from-windows.cmd`，选 1 在线更新，或把下载好的 `mihomo-linux-*` 拖到图标上。
  默认连接 `root@192.168.1.1:22`，运行时询问 SSH 密码。地址不同时改脚本开头的 `$RouterHost`，或设置环境变量 `SNOWLINK_ROUTER`、`SNOWLINK_ROUTER_PORT`。
  需要 Windows 自带的 OpenSSH 客户端。也支持命令行参数 `status`、`check`、`replace`、`restore`。

## 导入是怎么做的

- **订阅链接**：打开 `clash://install-config?name=..&url=..`，客户端用自己的 UA 去拉订阅，服务端可以按 UA 返回 Clash YAML。
- **`snowlink://` 链接**（可以一次给多条，用空格隔开）：生成一个 YAML 配置，每个节点是
  `type: snowlink` + `uri: "snowlink://..."`（内核自己解析链接），加一个 `PROXY` 选择组、局域网直连、其余走代理。
  脚本在 `127.0.0.1` 随机端口上临时提供这个文件（只服务一次，路径带随机 token，2 分钟后关闭），再用同一个深链导入。
  文件同时存在 `文档\snowlink\<名字>.yaml`，深链失败时可以在客户端里「导入本地文件」。
- 客户端没在运行时，脚本会先启动它、等 10 秒再发深链（冷启动的 Clash Verge Rev 会丢掉启动时带的链接）。
- **官方 v2rayN 没法直接导入 `snowlink://`**——链接是 GUI 解析的，不是内核。脚本会：
  - `snowlink://`：生成同样的 YAML 并把路径复制到剪贴板，按提示「添加自定义配置服务器」，Core 类型选 mihomo（需要 mihomo 内核已被替换）；
  - 订阅：把链接复制到剪贴板，按提示加到订阅分组（只有服务端给 v2rayN 返回完整配置时才有用）；
  - 推荐直接用 snowlink 定制版 v2rayN（`v2rayn-win-x64-*.zip`）。
- OpenClash：`snowlink://` 写入 `/etc/openclash/config/<名字>.yaml` 并设为当前配置；订阅则新增一条 `config_subscribe` 并触发更新。

## 安全

- 只接受 `https://` 下载；替换前**必须**通过 SHA256 校验（`SHA256SUMS` 或 `-Sha256`），复制后再校验一次。
- 第一次替换时把原内核存成 `<内核>.snowlink-orig`，之后重复运行不会覆盖它（旧版脚本留下的 `.bak.<时间>` 里最早那个也会被当作原内核）。
  已经是同一个 snowlink 内核时直接跳过。
- `-Restore` / `--restore` 把 `.snowlink-orig` 复制回去，然后删除备份。

## 常用命令

```powershell
.\replace-core.ps1 -List                                  # 看找到了什么，不改动
.\replace-core.ps1                                        # 替换所有找到的内核（需要管理员：Program Files 下的客户端）
.\replace-core.ps1 -Client clash-verge -Import "snowlink://KEY@1.2.3.4:443?sni=a.com#home"
.\replace-core.ps1 -NoReplace -Import https://sub.example.com/s/TOKEN
.\replace-core.ps1 -Dir "D:\Portable\v2rayN" -CoreKind snowbox
.\replace-core.ps1 -KernelDir D:\dl\kernels               # 或 -CoreFile x.exe -Sha256 <hex> / -BaseUrl https://...
.\replace-core.ps1 -Restore
```

```sh
sh replace-core-macos.sh [--client clash-verge] [--import 'LINK'] [--restore] [--resign-app]
sh replace-core-linux.sh --mode openclash|clash-verge|mihomo|sing-box|xray [--target PATH] [--import 'LINK'] [--restore]
```

## 换完以后

- **Clash Verge Rev 服务模式 / TUN**：服务会校验内核摘要，换内核后要在 设置 → 服务模式 里**重装服务**，否则服务拒绝新内核。
- 不要在客户端里点「更新内核 / upgrade core」，否则会被换回官方内核（重新运行脚本即可）。OpenClash 会自动设 `smart_enable=0`、`core_type=Meta`。
- macOS：脚本会去掉隔离属性并对内核做 ad-hoc 签名；如果系统提示应用已损坏，加 `--resign-app` 重签整个 `.app`。

## 测试情况

- Windows（PowerShell 5.1 和 7）：在模拟的 v2rayN 目录上测过替换、重复运行跳过、旧 `.bak` 识别、还原；本地一次性服务（错误 token 返回 404）测过；生成的 YAML 用 snowlink mihomo `-t` 校验通过。
- Linux：在 Ubuntu（dash）上测过替换/还原/xray 模式/SHA256 不符时中止/导入生成 YAML（含中文、引号、重名节点）、python 一次性服务。
- macOS：只在 Linux 上用桩命令（uname/codesign/open）模拟跑过替换/跳过/还原/导入流程，**没在真 Mac 上跑过**。
- `replace-openclash-from-windows.cmd`：对着模拟路由器（Ubuntu + 替身 uci 和 init.d 脚本）测过查看状态、替换、新内核起不来时自动回滚、重复运行跳过；**没测过**还原菜单、手动输入密码，也没在真实路由器上跑过这一版。
- **没测过**：真实 Clash Verge Rev / Mihomo Party 通过深链导入（热启动路径）、Clash Verge Rev 服务模式重装、OpenClash 的 UCI 订阅流程、busybox ash、Mihomo/Clash Party 的实际安装路径。
