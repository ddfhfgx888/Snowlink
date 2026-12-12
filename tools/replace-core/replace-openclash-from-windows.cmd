@echo off
chcp 65001 >nul
setlocal
set "SL_SELF=%~f0"
set "SL_ARG1=%~1"
set "SL_ARG2=%~2"
set "PS_BIN=powershell.exe"
where pwsh.exe >nul 2>nul && set "PS_BIN=pwsh.exe"
"%PS_BIN%" -NoProfile -ExecutionPolicy Bypass -Command "$raw=[System.IO.File]::ReadAllText($env:SL_SELF,[System.Text.Encoding]::UTF8);$m='#'+'__SNOWLINK_PS_START__';$i=$raw.IndexOf($m);if($i -lt 0){throw 'Script marker missing'};& ([ScriptBlock]::Create($raw.Substring($i+$m.Length)))"
set "EC=%ERRORLEVEL%"
if not "%EC%"=="0" (
  if /i not "%SL_ARG1%"=="status" if /i not "%SL_ARG1%"=="check" pause
)
exit /b %EC%
#__SNOWLINK_PS_START__
$ErrorActionPreference = "Stop"
[Console]::InputEncoding  = [System.Text.Encoding]::UTF8
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$OutputEncoding           = [System.Text.Encoding]::UTF8
try { [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12 } catch {}

# ==============================================================================
#  Snowlink - 在 Windows 上给 OpenWrt 的 OpenClash 一键替换内核
#  直接双击运行；也可把本地下载的 mihomo-linux-* 文件拖到本脚本图标上直接替换
#  命令行支持: status | check | replace | restore | <本地内核文件路径>
# ==============================================================================

# -------------------- 可按需修改的默认配置 --------------------
# 也可用环境变量 SNOWLINK_ROUTER / SNOWLINK_ROUTER_PORT 临时指定路由器。
$RouterHost   = "192.168.1.1"
$RouterPort   = 22
$RouterUser   = "root"
$RouterPass   = ""   # 留空则运行时询问（不保存）
$GithubRepo   = "ddfhfgx888/Snowlink"
$MirrorPrefix = ""   # 可选 GitHub 加速前缀，例如 "https://gh-proxy.com/"（留空表示直连）
# -------------------------------------------------------------
if ($env:SNOWLINK_ROUTER)      { $RouterHost = $env:SNOWLINK_ROUTER }
if ($env:SNOWLINK_ROUTER_PORT) { $RouterPort = [int]$env:SNOWLINK_ROUTER_PORT }

# v0.2.1 修复了“客户端运行久了下载变慢”。下面是带这个问题的内核（版本串 snowlink.<提交>）。
$FixedSince = [version]"0.2.1"
$SlowRevs   = @('835da7b', 'd20640f', '90eaed5', 'f53c97b', 'df7e4d8')

$WorkDir = Join-Path $env:TEMP ("snowlink-openclash-" + [Guid]::NewGuid().ToString("N").Substring(0, 8))
New-Item -ItemType Directory -Path $WorkDir -Force | Out-Null

function Write-Banner {
    Write-Host ""
    Write-Host "============================================================" -ForegroundColor Cyan
    Write-Host "   Snowlink · OpenWrt OpenClash 一键替换内核脚本" -ForegroundColor Cyan
    Write-Host "   目标路由器: $($RouterUser)@$($RouterHost):$($RouterPort)   仓库: $GithubRepo" -ForegroundColor DarkCyan
    Write-Host "============================================================" -ForegroundColor Cyan
}

function Write-Info([string]$msg) { Write-Host "[INFO] $msg" -ForegroundColor Cyan }
function Write-Ok([string]$msg)   { Write-Host "[ OK ] $msg" -ForegroundColor Green }
function Write-Warn([string]$msg) { Write-Host "[WARN] $msg" -ForegroundColor Yellow }
function Write-Err([string]$msg)  { Write-Host "[FAIL] $msg" -ForegroundColor Red }

function Assert-Tool([string]$name) {
    $cmd = Get-Command $name -ErrorAction SilentlyContinue
    if (-not $cmd) {
        throw "未找到必需的系统命令: $name（请确认已启用 Windows OpenSSH 客户端）"
    }
    return $cmd.Source
}

$SshExe = Assert-Tool "ssh.exe"
$ScpExe = Assert-Tool "scp.exe"
$CurlExe = (Get-Command "curl.exe" -ErrorAction SilentlyContinue)
if ($CurlExe) { $CurlExe = $CurlExe.Source }

# 创建不落盘密码的 SSH_ASKPASS 辅助脚本
$AskPassCmd = Join-Path $WorkDir "askpass.cmd"
$KnownHosts = Join-Path $WorkDir "known_hosts"
[System.IO.File]::WriteAllText($AskPassCmd, "@echo off`r`nsetlocal EnableDelayedExpansion`r`necho(!SL_SSH_PASS!`r`n", [System.Text.Encoding]::ASCII)
New-Item -ItemType File -Path $KnownHosts -Force | Out-Null

$SshCommonArgs = @(
    "-o", "StrictHostKeyChecking=no",
    "-o", "UserKnownHostsFile=$KnownHosts",
    "-o", "PubkeyAuthentication=no",
    "-o", "PreferredAuthentications=password",
    "-o", "ConnectTimeout=10",
    "-o", "ServerAliveInterval=5",
    "-o", "ServerAliveCountMax=3",
    "-o", "LogLevel=ERROR"
)

function Set-AskPassEnv {
    $env:SL_SSH_PASS         = $RouterPass
    $env:SSH_ASKPASS         = $AskPassCmd
    $env:SSH_ASKPASS_REQUIRE = "force"
    $env:DISPLAY             = "dummy:0"
}

function Clear-AskPassEnv {
    Remove-Item Env:SL_SSH_PASS -ErrorAction SilentlyContinue
    Remove-Item Env:SSH_ASKPASS -ErrorAction SilentlyContinue
    Remove-Item Env:SSH_ASKPASS_REQUIRE -ErrorAction SilentlyContinue
    Remove-Item Env:DISPLAY -ErrorAction SilentlyContinue
}

function Invoke-RouterSh {
    param(
        [Parameter(Mandatory=$true)][string]$Script,
        [switch]$StreamOutput
    )
    $lfScript = $Script -replace "`r`n", "`n"
    $psi = New-Object System.Diagnostics.ProcessStartInfo
    $psi.FileName = $SshExe
    $argsList = @()
    $argsList += $SshCommonArgs
    $argsList += @("-p", "$RouterPort", "$RouterUser@$RouterHost", "sh -s")
    $quoted = $argsList | ForEach-Object {
        if ($_ -match '[\s"]') { '"' + ($_ -replace '"', '\"') + '"' } else { $_ }
    }
    $psi.Arguments = ($quoted -join " ")
    $psi.UseShellExecute = $false
    $psi.RedirectStandardInput = $true
    $psi.RedirectStandardOutput = $true
    $psi.RedirectStandardError = $true
    $psi.StandardOutputEncoding = [System.Text.Encoding]::UTF8
    $psi.StandardErrorEncoding  = [System.Text.Encoding]::UTF8

    Set-AskPassEnv
    try {
        $proc = [System.Diagnostics.Process]::Start($psi)
        $utf8NoBom = New-Object System.Text.UTF8Encoding($false)
        $sw = New-Object System.IO.StreamWriter($proc.StandardInput.BaseStream, $utf8NoBom)
        $sw.Write($lfScript)
        $sw.Flush()
        $sw.Close()

        $stdoutTask = $proc.StandardOutput.ReadToEndAsync()
        $stderrTask = $proc.StandardError.ReadToEndAsync()
        $proc.WaitForExit()
        $outText = $stdoutTask.GetAwaiter().GetResult()
        $errText = $stderrTask.GetAwaiter().GetResult()

        if ($StreamOutput) {
            if ($outText) { Write-Host $outText.TrimEnd() }
            if ($errText) { Write-Host $errText.TrimEnd() -ForegroundColor DarkYellow }
        }
        return [PSCustomObject]@{
            ExitCode = $proc.ExitCode
            StdOut   = $outText
            StdErr   = $errText
        }
    } finally {
        Clear-AskPassEnv
    }
}

function Copy-ToRouter {
    param(
        [Parameter(Mandatory=$true)][string]$LocalPath,
        [Parameter(Mandatory=$true)][string]$RemotePath
    )
    $argsList = @("-O")
    $argsList += $SshCommonArgs
    $argsList += @("-P", "$RouterPort", $LocalPath, "$RouterUser@$($RouterHost):$RemotePath")

    Set-AskPassEnv
    try {
        & $ScpExe @argsList
        if ($LASTEXITCODE -ne 0) {
            # 若 OpenWrt 的 dropbear/sftp 仅支持旧协议或仅支持 sftp，尝试去掉 -O 重试一次
            $fallbackArgs = @()
            $fallbackArgs += $SshCommonArgs
            $fallbackArgs += @("-P", "$RouterPort", $LocalPath, "$RouterUser@$($RouterHost):$RemotePath")
            & $ScpExe @fallbackArgs
            if ($LASTEXITCODE -ne 0) {
                throw "scp 上传失败（退出码: $LASTEXITCODE）"
            }
        }
    } finally {
        Clear-AskPassEnv
    }
}

function Build-Url([string]$url) {
    if ([string]::IsNullOrWhiteSpace($MirrorPrefix)) { return $url }
    $prefix = $MirrorPrefix.TrimEnd("/") + "/"
    return $prefix + $url
}

function Download-File {
    param(
        [Parameter(Mandatory=$true)][string]$Url,
        [Parameter(Mandatory=$true)][string]$OutFile,
        [switch]$Quiet
    )
    $realUrl = Build-Url $Url
    if ($CurlExe) {
        $curlArgs = @("-fL", "--retry", "2", "--connect-timeout", "15", "-o", $OutFile, $realUrl)
        if ($Quiet) { $curlArgs = @("-fsSL", "--retry", "2", "--connect-timeout", "15", "-o", $OutFile, $realUrl) }
        else { $curlArgs = @("-fL", "--progress-bar", "--retry", "2", "--connect-timeout", "15", "-o", $OutFile, $realUrl) }
        & $CurlExe @curlArgs
        if ($LASTEXITCODE -ne 0) {
            throw "下载失败 ($realUrl)，curl 退出码: $LASTEXITCODE"
        }
    } else {
        Invoke-WebRequest -Uri $realUrl -OutFile $OutFile -UseBasicParsing
    }
}

function Get-LatestReleaseInfo {
    $apiUrl = "https://api.github.com/repos/$GithubRepo/releases/latest"
    $tag = "latest"
    $baseUrl = "https://github.com/$GithubRepo/releases/latest/download"
    try {
        $headers = @{ "User-Agent" = "Snowlink-OpenClash-Updater" }
        $resp = Invoke-RestMethod -Uri $apiUrl -Headers $headers -TimeoutSec 15
        if ($resp.tag_name) {
            $tag = [string]$resp.tag_name
            $baseUrl = "https://github.com/$GithubRepo/releases/download/$tag"
        }
    } catch {
        Write-Warn "GitHub API 查询版本号失败，改用 releases/latest/download 直链继续。"
    }
    return [PSCustomObject]@{
        Tag     = $tag
        BaseUrl = $baseUrl
    }
}

function Show-ReleaseWarning([string]$Tag) {
    if ($Tag -match '^v(\d+\.\d+\.\d+)' -and [version]$Matches[1] -lt $FixedSince) {
        Write-Warn "GitHub 最新版 $Tag 还没有包含下载变慢的修复（需要 v$FixedSince 或更新）。可先用选项 [2] 安装本地内核。"
    }
}

function Parse-Sha256Sums([string]$SumsPath, [string]$AssetName) {
    foreach ($line in (Get-Content -LiteralPath $SumsPath -Encoding UTF8)) {
        if ($line -match '^\s*([0-9a-fA-F]{64})\s+\*?(.+?)\s*$') {
            $hash = $Matches[1].ToLowerInvariant()
            $name = Split-Path -Leaf $Matches[2]
            if ($name -eq $AssetName) { return $hash }
        }
    }
    return $null
}

function Get-RouterInfo {
    $sh = @'
set -u
UNAME_M=$(uname -m 2>/dev/null || echo unknown)
DIST_DESC=$(. /etc/openwrt_release 2>/dev/null && printf '%s' "${DISTRIB_DESCRIPTION:-unknown}" || echo unknown)
DIST_ARCH=$(. /etc/openwrt_release 2>/dev/null && printf '%s' "${DISTRIB_ARCH:-unknown}" || echo unknown)

case "$UNAME_M" in
  x86_64|amd64)  SL_ARCH="amd64" ;;
  aarch64|arm64) SL_ARCH="arm64" ;;
  armv7*|armhf)  SL_ARCH="armv7" ;;
  mipsel|mipsle) SL_ARCH="mipsle" ;;
  mips)
    if printf '%s' "$DIST_ARCH" | grep -q '^mipsel'; then SL_ARCH="mipsle"; else SL_ARCH="mips"; fi ;;
  *) SL_ARCH="unsupported" ;;
esac

CORE="/etc/openclash/core/clash_meta"
[ -L "$CORE" ] && CORE=$(readlink -f "$CORE" 2>/dev/null || echo "$CORE")

if [ -f "$CORE" ]; then
  CORE_VER=$("$CORE" -v 2>/dev/null | head -n 1 || echo "(无法执行)")
  CORE_SHA=$(sha256sum "$CORE" 2>/dev/null | awk '{print tolower($1)}' || echo "")
  CORE_SIZE=$(wc -c < "$CORE" 2>/dev/null | tr -d ' ' || echo "0")
else
  CORE_VER="(未安装)"
  CORE_SHA=""
  CORE_SIZE="0"
fi

OC_ENABLE=$(uci -q get openclash.config.enable || echo "")
OC_TYPE=$(uci -q get openclash.config.core_type || echo "")
OC_SMART=$(uci -q get openclash.config.smart_enable || echo "")
OC_AUTOUPD=$(uci -q get openclash.config.auto_update || echo "")
OC_CFG=$(uci -q get openclash.config.config_path || echo "")
OC_PIDS=$(pidof clash 2>/dev/null || pidof clash_meta 2>/dev/null || true)

OVERLAY_FREE_KB=$(df -k /etc/openclash 2>/dev/null | awk 'NR==2 {print $4}' || echo "0")
TMP_FREE_KB=$(df -k /tmp 2>/dev/null | awk 'NR==2 {print $4}' || echo "0")

BACKUPS=""
for f in /etc/openclash/core/clash_meta.snowlink-orig /etc/openclash/core/clash_meta.orig /etc/openclash/core/clash_meta.bak.*; do
  [ -f "$f" ] && BACKUPS="${BACKUPS}${f}|"
done

printf 'DIST_DESC=%s\n' "$DIST_DESC"
printf 'UNAME_M=%s\n' "$UNAME_M"
printf 'DIST_ARCH=%s\n' "$DIST_ARCH"
printf 'SL_ARCH=%s\n' "$SL_ARCH"
printf 'CORE=%s\n' "$CORE"
printf 'CORE_VER=%s\n' "$CORE_VER"
printf 'CORE_SHA=%s\n' "$CORE_SHA"
printf 'CORE_SIZE=%s\n' "$CORE_SIZE"
printf 'OC_ENABLE=%s\n' "$OC_ENABLE"
printf 'OC_TYPE=%s\n' "$OC_TYPE"
printf 'OC_SMART=%s\n' "$OC_SMART"
printf 'OC_AUTOUPD=%s\n' "$OC_AUTOUPD"
printf 'OC_CFG=%s\n' "$OC_CFG"
printf 'OC_PIDS=%s\n' "$OC_PIDS"
printf 'OVERLAY_FREE_KB=%s\n' "$OVERLAY_FREE_KB"
printf 'TMP_FREE_KB=%s\n' "$TMP_FREE_KB"
printf 'BACKUPS=%s\n' "$BACKUPS"
'@
    $res = Invoke-RouterSh -Script $sh
    if ($res.ExitCode -ne 0) {
        throw "无法连接路由器 $RouterUser@$($RouterHost):$RouterPort`n$($res.StdErr)"
    }
    $map = @{}
    foreach ($line in ($res.StdOut -split "`r?`n")) {
        $idx = $line.IndexOf("=")
        if ($idx -gt 0) {
            $k = $line.Substring(0, $idx).Trim()
            $v = $line.Substring($idx + 1).Trim()
            $map[$k] = $v
        }
    }
    $backups = @()
    if ($map["BACKUPS"]) {
        $backups = ($map["BACKUPS"] -split '\|') | Where-Object { -not [string]::IsNullOrWhiteSpace($_) }
    }
    return [PSCustomObject]@{
        DistDesc      = $map["DIST_DESC"]
        UnameM        = $map["UNAME_M"]
        DistArch      = $map["DIST_ARCH"]
        SlArch        = $map["SL_ARCH"]
        CorePath      = $map["CORE"]
        CoreVer       = $map["CORE_VER"]
        CoreSha       = $map["CORE_SHA"]
        CoreSizeMB    = [Math]::Round(([double]($map["CORE_SIZE"] -as [long])) / 1MB, 2)
        OcEnable      = $map["OC_ENABLE"]
        OcType        = $map["OC_TYPE"]
        OcSmart       = $map["OC_SMART"]
        OcAutoUpdate  = $map["OC_AUTOUPD"]
        OcConfig      = $map["OC_CFG"]
        OcPids        = $map["OC_PIDS"]
        OverlayFreeMB = [Math]::Round(([double]($map["OVERLAY_FREE_KB"] -as [long])) / 1024, 1)
        TmpFreeMB     = [Math]::Round(([double]($map["TMP_FREE_KB"] -as [long])) / 1024, 1)
        Backups       = $backups
    }
}

# 已知带“跑久了下载变慢”问题的内核返回 $true
function Test-SlowCore([string]$ver) {
    return ($ver -match 'snowlink\.([0-9a-f]{7,})') -and ($SlowRevs -contains $Matches[1].Substring(0, 7))
}

function Show-RouterStatus([object]$info) {
    Write-Host ""
    Write-Host "---------------- OpenWrt OpenClash 当前状态 ----------------" -ForegroundColor White
    Write-Host ("  系统版本   : {0}" -f $info.DistDesc)
    Write-Host ("  CPU 架构   : {0} ({1})  -> 对应内核: mihomo-linux-{2}" -f $info.UnameM, $info.DistArch, $info.SlArch)
    Write-Host ("  可用空间   : /etc/openclash 所在分区 {0} MB  |  /tmp {1} MB" -f $info.OverlayFreeMB, $info.TmpFreeMB)
    Write-Host ("  内核路径   : {0} ({1} MB)" -f $info.CorePath, $info.CoreSizeMB)
    $verColor = if ($info.CoreVer -match "snowlink") { "Green" } else { "Yellow" }
    Write-Host ("  当前内核   : {0}" -f $info.CoreVer) -ForegroundColor $verColor
    if (Test-SlowCore $info.CoreVer) {
        Write-Host "  需要更新   : 此内核运行久了下载会变慢，v$FixedSince 已修复" -ForegroundColor Yellow
    }
    if ($info.CoreSha) {
        Write-Host ("  内核 SHA256: {0}" -f $info.CoreSha) -ForegroundColor DarkGray
    }
    $runState = if ($info.OcPids) { "运行中 (PID: $($info.OcPids))" } else { "未运行" }
    $runColor = if ($info.OcPids) { "Green" } else { "Yellow" }
    Write-Host ("  运行状态   : {0}" -f $runState) -ForegroundColor $runColor
    Write-Host ("  UCI 配置   : enable={0} | core_type={1} | smart_enable={2} | 订阅自动更新={3}" -f $info.OcEnable, $info.OcType, $info.OcSmart, $info.OcAutoUpdate)
    Write-Host ("  当前订阅   : {0}" -f $info.OcConfig)
    if ($info.Backups.Count -gt 0) {
        Write-Host ("  已有备份   : {0}" -f ($info.Backups -join ", ")) -ForegroundColor DarkCyan
    } else {
        Write-Host "  已有备份   : (尚无备份，首次替换时会自动保留原内核为 .snowlink-orig)" -ForegroundColor DarkGray
    }
    Write-Host "------------------------------------------------------------" -ForegroundColor White
}

function Invoke-CheckLatest {
    Write-Info "正在读取路由器状态..."
    $info = Get-RouterInfo
    Show-RouterStatus $info
    if ($info.SlArch -eq "unsupported") {
        throw "不支持的路由器架构: $($info.UnameM)"
    }
    $asset = "mihomo-linux-$($info.SlArch)"
    Write-Info "正在查询 GitHub 最新 Release ($GithubRepo)..."
    $rel = Get-LatestReleaseInfo
    $sumsFile = Join-Path $WorkDir "SHA256SUMS"
    Download-File -Url "$($rel.BaseUrl)/SHA256SUMS" -OutFile $sumsFile -Quiet
    $remoteSha = Parse-Sha256Sums -SumsPath $sumsFile -AssetName $asset
    if (-not $remoteSha) {
        throw "在 SHA256SUMS 中未找到 $asset"
    }
    Write-Host ""
    Show-ReleaseWarning $rel.Tag
    Write-Host ("  最新版本   : {0} ({1})" -f $rel.Tag, $asset) -ForegroundColor Cyan
    Write-Host ("  远端 SHA256: {0}" -f $remoteSha) -ForegroundColor DarkGray
    if ($info.CoreSha -eq $remoteSha) {
        Write-Ok "路由器当前内核已是最新版 ($($rel.Tag))，无需重复替换！"
    } else {
        Write-Warn "检测到新版本内核 ($($rel.Tag))！路由器当前内核与最新版不一致，建议执行一键替换。"
    }
}

function Invoke-DeployLocalCore {
    param(
        [Parameter(Mandatory=$true)][string]$LocalCoreFile,
        [string]$ExpectedSha = "",
        [object]$RouterInfo = $null
    )
    if (-not (Test-Path -LiteralPath $LocalCoreFile)) {
        throw "找不到本地文件: $LocalCoreFile"
    }

    if (-not $RouterInfo) {
        Write-Info "正在读取路由器状态..."
        $RouterInfo = Get-RouterInfo
        Show-RouterStatus $RouterInfo
    }

    # 若拖入的是 .gz 压缩包，先在本地解压
    $uploadFile = $LocalCoreFile
    if ($LocalCoreFile -match '\.gz$') {
        Write-Info "检测到 .gz 压缩包，正在本地解压..."
        $outBin = Join-Path $WorkDir "mihomo-unpacked"
        $inStream  = [System.IO.File]::OpenRead($LocalCoreFile)
        $gzip      = New-Object System.IO.Compression.GZipStream($inStream, [System.IO.Compression.CompressionMode]::Decompress)
        $outStream = [System.IO.File]::Create($outBin)
        try { $gzip.CopyTo($outStream) } finally {
            $outStream.Dispose(); $gzip.Dispose(); $inStream.Dispose()
        }
        $uploadFile = $outBin
    }

    # 本地计算 SHA256
    $localSha = (Get-FileHash -LiteralPath $uploadFile -Algorithm SHA256).Hash.ToLowerInvariant()
    $sizeMB = [Math]::Round((Get-Item -LiteralPath $uploadFile).Length / 1MB, 2)
    Write-Info "本地内核大小: $sizeMB MB  |  SHA256: $localSha"

    # 若调用方未提供 ExpectedSha，尝试读取同目录 SHA256SUMS
    if ([string]::IsNullOrWhiteSpace($ExpectedSha)) {
        $dir = Split-Path -Parent $LocalCoreFile
        $adjSums = Join-Path $dir "SHA256SUMS"
        if (Test-Path -LiteralPath $adjSums) {
            $origAssetName = (Split-Path -Leaf $LocalCoreFile) -replace '\.gz$', ''
            $ExpectedSha = Parse-Sha256Sums -SumsPath $adjSums -AssetName $origAssetName
            if ($ExpectedSha) {
                Write-Info "已发现同目录 SHA256SUMS，执行自动校验..."
            }
        }
    }
    if (-not [string]::IsNullOrWhiteSpace($ExpectedSha)) {
        if ($localSha -ne $ExpectedSha.ToLowerInvariant()) {
            throw "本地 SHA256 校验失败！期望: $ExpectedSha，实际: $localSha"
        }
        Write-Ok "本地 SHA256 校验通过！"
    }

    if ($RouterInfo.CoreSha -and ($RouterInfo.CoreSha -eq $localSha)) {
        Write-Ok "路由器当前内核的 SHA256 与目标内核完全一致，无需重复替换！"
        return
    }

    if ($RouterInfo.TmpFreeMB -lt ($sizeMB + 20)) {
        throw "路由器 /tmp 空间不足（剩余 $($RouterInfo.TmpFreeMB) MB，需要至少 $([Math]::Ceiling($sizeMB + 20)) MB）"
    }
    if ($RouterInfo.OverlayFreeMB -lt ($sizeMB + 30)) {
        Write-Warn "/etc/openclash 分区剩余 $($RouterInfo.OverlayFreeMB) MB，空间偏紧，请留意！"
    }

    # 第 1 步：上传到路由器 /tmp（此时 OpenClash 仍在正常运行，不中断网络）
    $remoteTmp = "/tmp/clash_meta.snowlink.new"
    Write-Info "正在通过局域网上传内核到路由器 $remoteTmp ..."
    Copy-ToRouter -LocalPath $uploadFile -RemotePath $remoteTmp
    Write-Ok "上传完成！"

    # 第 2 步：上传完成后，在【不停止 OpenClash】的情况下做远端校验 + 试运行 -v
    Write-Info "正在路由器端校验 SHA256 并测试新内核可执行性（OpenClash 暂未停止）..."
    $precheckSh = @"
set -eu
TMP="$remoteTmp"
EXPECT="$localSha"
ACTUAL=`$(sha256sum "`$TMP" | awk '{print tolower(`$1)}')
if [ "`$ACTUAL" != "`$EXPECT" ]; then
  rm -f "`$TMP"
  echo "REMOTE_SHA_MISMATCH: expected=`$EXPECT actual=`$ACTUAL" >&2
  exit 11
fi
chmod 755 "`$TMP"
if ! "`$TMP" -v >"`$TMP.ver" 2>/dev/null; then
  rm -f "`$TMP" "`$TMP.ver"
  echo "REMOTE_EXEC_FAILED: binary cannot execute on `$(uname -m)" >&2
  exit 12
fi
VER=`$(head -n 1 "`$TMP.ver" || true)
rm -f "`$TMP.ver"
if [ -z "`$VER" ]; then
  rm -f "`$TMP"
  echo "REMOTE_EXEC_FAILED: empty -v output on `$(uname -m)" >&2
  exit 12
fi
printf 'PRECHECK_VER=%s\n' "`$VER"
"@
    $preRes = Invoke-RouterSh -Script $precheckSh
    if ($preRes.ExitCode -ne 0) {
        throw "远端预检失败，OpenClash 未被改动！错误信息：`n$($preRes.StdErr)"
    }
    $newVer = ""
    foreach ($l in ($preRes.StdOut -split "`r?`n")) {
        if ($l.StartsWith("PRECHECK_VER=")) { $newVer = $l.Substring("PRECHECK_VER=".Length).Trim() }
    }
    Write-Ok "远端 SHA256 校验通过！新内核版本: $newVer"
    if ($newVer -notmatch "snowlink") {
        Write-Warn "注意：该内核版本串中未包含 'snowlink'，请确认它确实是 Snowlink 定制内核！"
    }
    if (Test-SlowCore $newVer) {
        Write-Warn "这个内核还带着“运行久了下载变慢”的问题，建议改用 v$FixedSince 或更新的内核。"
    }

    # 第 3 步：自动备份 + 停止 OpenClash + 原子替换 + 固化 UCI + 重启（失败自动回滚）
    Write-Info "正在备份旧内核、切换新内核并重启 OpenClash（会短暂断网，最多等 90 秒确认启动）..."
    $swapSh = @"
set -eu
TMP="$remoteTmp"
EXPECT="$localSha"
CORE="/etc/openclash/core/clash_meta"
[ -L "`$CORE" ] && CORE=`$(readlink -f "`$CORE")
DIR=`$(dirname "`$CORE")
mkdir -p "`$DIR"

BACKUP_USED=""
OLD_ENABLE=""
ROLLBACK_NEEDED=0

cleanup_on_err() {
  if [ "`$ROLLBACK_NEEDED" -eq 1 ] && [ -n "`$BACKUP_USED" ] && [ -f "`$BACKUP_USED" ]; then
    echo "[remote] 替换异常，正在自动回滚旧内核..." >&2
    /etc/init.d/openclash stop >/dev/null 2>&1 || true
    cp "`$BACKUP_USED" "`$CORE.rb.tmp" && chmod 755 "`$CORE.rb.tmp" && mv "`$CORE.rb.tmp" "`$CORE" || true
    # OpenClash 启动失败时会把自己关掉，回滚时恢复原来的开关
    [ -n "`$OLD_ENABLE" ] && uci -q set openclash.config.enable="`$OLD_ENABLE" && uci -q commit openclash || true
    /etc/init.d/openclash start >/dev/null 2>&1 || true
  fi
  rm -f "`$TMP" "`$CORE.stage" "`$CORE.part"
}
trap cleanup_on_err EXIT

if [ -f "`$CORE" ]; then
  CUR_SHA=`$(sha256sum "`$CORE" | awk '{print tolower(`$1)}')
  if [ ! -f "`$CORE.snowlink-orig" ]; then
    cp "`$CORE" "`$CORE.part"
    chmod 755 "`$CORE.part"
    mv "`$CORE.part" "`$CORE.snowlink-orig"
    BACKUP_USED="`$CORE.snowlink-orig"
    echo "[remote] 已保存原始内核备份: `$CORE.snowlink-orig"
  else
    ORIG_SHA=`$(sha256sum "`$CORE.snowlink-orig" | awk '{print tolower(`$1)}')
    if [ "`$CUR_SHA" = "`$ORIG_SHA" ]; then
      BACKUP_USED="`$CORE.snowlink-orig"
      echo "[remote] 原始备份已存在且一致，跳过重复备份。"
    else
      TS=`$(date +%Y%m%d-%H%M%S)
      BAK="`$CORE.bak.`$TS"
      cp "`$CORE" "`$CORE.part"
      chmod 755 "`$CORE.part"
      mv "`$CORE.part" "`$BAK"
      BACKUP_USED="`$BAK"
      echo "[remote] 已保存本次替换前备份: `$BAK"
      # 仅保留最近 2 个时间戳备份，避免占满 flash
      ls -1t "`$CORE".bak.* 2>/dev/null | awk 'NR>2' | while IFS= read -r old; do rm -f "`$old"; done
    fi
  fi
fi

# OpenClash 通过 /etc/openclash/clash 这个软链接启动内核，进程名是 clash
core_pids() { pidof clash 2>/dev/null || pidof clash_meta 2>/dev/null || true; }
WAS_RUNNING=`$(core_pids)
OLD_ENABLE=`$(uci -q get openclash.config.enable || true)

ROLLBACK_NEEDED=1
/etc/init.d/openclash stop >/dev/null 2>&1 || true
sleep 2

cp "`$TMP" "`$CORE.stage"
chmod 755 "`$CORE.stage"
mv "`$CORE.stage" "`$CORE"

# 若 /tmp/etc/openclash/core/clash_meta 也单独存在，一并更新
if [ -f /tmp/etc/openclash/core/clash_meta ] && [ "`$(readlink -f /tmp/etc/openclash/core/clash_meta)" != "`$CORE" ]; then
  cp "`$TMP" /tmp/etc/openclash/core/clash_meta.stage
  chmod 755 /tmp/etc/openclash/core/clash_meta.stage
  mv /tmp/etc/openclash/core/clash_meta.stage /tmp/etc/openclash/core/clash_meta
fi

FINAL_SHA=`$(sha256sum "`$CORE" | awk '{print tolower(`$1)}')
if [ "`$FINAL_SHA" != "`$EXPECT" ]; then
  echo "FINAL_SHA_MISMATCH" >&2
  exit 13
fi
rm -f "`$TMP"

if command -v uci >/dev/null 2>&1; then
  uci set openclash.config.core_type='Meta'
  uci set openclash.config.smart_enable='0'
  uci commit openclash
  echo "[remote] 已设置 UCI: core_type=Meta, smart_enable=0"
fi

/etc/init.d/openclash start >/dev/null 2>&1 || /etc/init.d/openclash restart >/dev/null 2>&1 || true
echo "[remote] 当前生效内核: `$("`$CORE" -v 2>&1 | head -n 1)"

if [ -z "`$WAS_RUNNING" ]; then
  ROLLBACK_NEEDED=0
  echo "[remote] 替换前 OpenClash 没有运行，已放好新内核，请在 LuCI 里启动。"
  exit 0
fi
# 连续 5 秒都在运行才算成功；最多等 90 秒（OpenClash 启动时要先处理配置）
up=0; n=0
while [ "`$n" -lt 90 ]; do
  if [ -n "`$(core_pids)" ]; then up=`$((up + 1)); else up=0; fi
  [ "`$up" -ge 5 ] && break
  sleep 1; n=`$((n + 1))
done
if [ "`$up" -lt 5 ]; then
  echo "[remote] 新内核没有正常运行，OpenClash 日志最后几行：" >&2
  tail -n 8 /tmp/openclash.log >&2 2>/dev/null || true
  exit 14
fi
ROLLBACK_NEEDED=0
echo "[remote] OpenClash 运行正常 (PID: `$(core_pids))"
"@
    $swapRes = Invoke-RouterSh -Script $swapSh -StreamOutput
    if ($swapRes.ExitCode -ne 0) {
        throw "替换过程出现错误（已尝试自动回滚），退出码: $($swapRes.ExitCode)"
    }
    Write-Host ""
    Write-Ok "全部完成！OpenClash 已切换为: $newVer"
    Write-Warn "提醒：请勿在 LuCI 界面点击「更新内核」，否则会被官方原版内核覆盖。"
}

function Invoke-OnlineReplace {
    Write-Info "正在读取路由器状态与架构..."
    $info = Get-RouterInfo
    Show-RouterStatus $info
    if ($info.SlArch -eq "unsupported") {
        throw "不支持的路由器架构: $($info.UnameM)"
    }
    $asset = "mihomo-linux-$($info.SlArch)"
    Write-Info "正在查询 GitHub 最新 Release ($GithubRepo)..."
    $rel = Get-LatestReleaseInfo
    Write-Info "目标版本: $($rel.Tag)  |  目标文件: $asset"
    Show-ReleaseWarning $rel.Tag

    $sumsFile = Join-Path $WorkDir "SHA256SUMS"
    Write-Info "正在下载 SHA256SUMS..."
    Download-File -Url "$($rel.BaseUrl)/SHA256SUMS" -OutFile $sumsFile -Quiet
    $expectedSha = Parse-Sha256Sums -SumsPath $sumsFile -AssetName $asset
    if (-not $expectedSha) {
        throw "在 SHA256SUMS 中未找到 $asset"
    }

    if ($info.CoreSha -and ($info.CoreSha -eq $expectedSha)) {
        Write-Ok "路由器当前内核已是最新版 ($($rel.Tag))，SHA256 完全一致，无需重复下载和重启！"
        return
    }

    $localBin = Join-Path $WorkDir $asset
    Write-Info "正在本机下载 $asset（下载期间路由器网络不受影响）..."
    Download-File -Url "$($rel.BaseUrl)/$asset" -OutFile $localBin
    Invoke-DeployLocalCore -LocalCoreFile $localBin -ExpectedSha $expectedSha -RouterInfo $info
}

function Invoke-RestoreCore {
    Write-Info "正在读取路由器备份列表..."
    $info = Get-RouterInfo
    Show-RouterStatus $info
    if ($info.Backups.Count -eq 0) {
        Write-Warn "路由器上未找到任何可还原的备份文件（/etc/openclash/core/clash_meta.snowlink-orig 或 .bak.*）。"
        return
    }
    Write-Host ""
    Write-Host "可还原的备份列表：" -ForegroundColor Cyan
    for ($i = 0; $i -lt $info.Backups.Count; $i++) {
        Write-Host ("  [{0}] {1}" -f ($i + 1), $info.Backups[$i])
    }
    $pick = Read-Host "请输入要还原的编号（直接回车默认选 [1]，输入 0 取消）"
    if ($pick -eq "0") { Write-Info "已取消。"; return }
    if ([string]::IsNullOrWhiteSpace($pick)) { $idx = 0 }
    elseif ($pick -match '^\d+$' -and [int]$pick -ge 1 -and [int]$pick -le $info.Backups.Count) { $idx = [int]$pick - 1 }
    else { throw "无效编号: $pick" }

    $chosen = $info.Backups[$idx]
    Write-Info "正在还原备份: $chosen ..."
    $restoreSh = @"
set -eu
SRC="$chosen"
CORE="/etc/openclash/core/clash_meta"
[ -L "`$CORE" ] && CORE=`$(readlink -f "`$CORE")
[ -f "`$SRC" ] || { echo "Backup missing: `$SRC" >&2; exit 1; }
chmod 755 "`$SRC"
if ! "`$SRC" -v >/tmp/clash_meta.restore.ver 2>/dev/null; then
  rm -f /tmp/clash_meta.restore.ver
  echo "Backup binary failed -v check" >&2
  exit 2
fi
VER=`$(head -n 1 /tmp/clash_meta.restore.ver || true)
rm -f /tmp/clash_meta.restore.ver
[ -n "`$VER" ] || { echo "Backup binary produced empty -v output" >&2; exit 2; }
/etc/init.d/openclash stop >/dev/null 2>&1 || true
sleep 2
cp "`$SRC" "`$CORE.stage"
chmod 755 "`$CORE.stage"
mv "`$CORE.stage" "`$CORE"
if [ -f /tmp/etc/openclash/core/clash_meta ] && [ "`$(readlink -f /tmp/etc/openclash/core/clash_meta)" != "`$CORE" ]; then
  cp "`$SRC" /tmp/etc/openclash/core/clash_meta.stage
  chmod 755 /tmp/etc/openclash/core/clash_meta.stage
  mv /tmp/etc/openclash/core/clash_meta.stage /tmp/etc/openclash/core/clash_meta
fi
/etc/init.d/openclash start >/dev/null 2>&1 || /etc/init.d/openclash restart >/dev/null 2>&1 || true
sleep 4
echo "[remote] 已还原内核: `$("`$CORE" -v 2>&1 | head -n 1)"
PIDS=`$(pidof clash 2>/dev/null || pidof clash_meta 2>/dev/null || true)
[ -n "`$PIDS" ] && echo "[remote] OpenClash 运行正常 (PID: `$PIDS)" || echo "[remote] OpenClash 正在启动中，请稍候检查。"
"@
    $res = Invoke-RouterSh -Script $restoreSh -StreamOutput
    if ($res.ExitCode -ne 0) {
        throw "还原失败，退出码: $($res.ExitCode)"
    }
    Write-Ok "内核已还原并重启 OpenClash！"
}

# ================================= 主流程 =================================
try {
    Write-Banner
    if ([string]::IsNullOrEmpty($RouterPass)) {
        $sec = Read-Host "请输入路由器 $RouterUser@$RouterHost 的 SSH 密码" -AsSecureString
        $RouterPass = (New-Object System.Net.NetworkCredential("", $sec)).Password
    }
    $arg1 = $env:SL_ARG1

    # 1) 命令行模式或拖放本地文件模式
    if (-not [string]::IsNullOrWhiteSpace($arg1)) {
        switch -Regex ($arg1.ToLowerInvariant()) {
            '^status$'  { $info = Get-RouterInfo; Show-RouterStatus $info; exit 0 }
            '^check$'   { Invoke-CheckLatest; exit 0 }
            '^replace$' { Invoke-OnlineReplace; exit 0 }
            '^restore$' { Invoke-RestoreCore; exit 0 }
            default {
                if (Test-Path -LiteralPath $arg1) {
                    Write-Info "检测到拖入的本地内核文件: $arg1"
                    Invoke-DeployLocalCore -LocalCoreFile $arg1
                    Write-Host ""
                    Read-Host "按回车键退出" | Out-Null
                    exit 0
                } else {
                    throw "未知参数或文件不存在: $arg1"
                }
            }
        }
    }

    # 2) 双击交互菜单模式
    while ($true) {
        Write-Host ""
        Write-Host "请选择操作：" -ForegroundColor White
        Write-Host "  [1] 一键下载最新 Snowlink 内核并替换 OpenClash（推荐，双端校验 + 自动备份）" -ForegroundColor Green
        Write-Host "  [2] 使用本地已下载的内核文件替换（支持直接输入路径或把文件拖进窗口）"
        Write-Host "  [3] 查看 OpenWrt OpenClash 当前内核版本与运行状态（只读）"
        Write-Host "  [4] 检查 GitHub 最新版本并对比路由器当前内核（只读）"
        Write-Host "  [5] 一键还原备份的旧内核并重启 OpenClash" -ForegroundColor Yellow
        Write-Host "  [0] 退出"
        Write-Host ""
        $choice = (Read-Host "请输入选项 [1/2/3/4/5/0]").Trim()
        try {
            switch ($choice) {
                "1" { Invoke-OnlineReplace }
                "2" {
                    $p = (Read-Host "请输入本地 mihomo-linux-* 文件路径（可直接把文件拖到这里）").Trim().Trim('"')
                    if ([string]::IsNullOrWhiteSpace($p)) { Write-Warn "未输入路径，已取消。" }
                    else { Invoke-DeployLocalCore -LocalCoreFile $p }
                }
                "3" { $info = Get-RouterInfo; Show-RouterStatus $info }
                "4" { Invoke-CheckLatest }
                "5" { Invoke-RestoreCore }
                "0" { Write-Info "再见！"; break }
                default { Write-Warn "无效选项: $choice" }
            }
            if ($choice -eq "0") { break }
        } catch {
            Write-Err $_.Exception.Message
        }
    }
} catch {
    Write-Err $_.Exception.Message
    exit 1
} finally {
    Clear-AskPassEnv
    Remove-Item -LiteralPath $WorkDir -Recurse -Force -ErrorAction SilentlyContinue
}
