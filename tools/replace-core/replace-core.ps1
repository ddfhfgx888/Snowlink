<#
.SYNOPSIS
    snowlink: one-click core replacement, rollback and link import for stock Windows clients.
.DESCRIPTION
    Finds installed v2rayN, Clash Verge Rev, Mihomo Party / Clash Party and Clash for Windows,
    replaces their cores with the snowlink builds (mihomo / snowbox / snowxray) after a
    mandatory SHA256 check, keeps the stock core as <core>.snowlink-orig for one-command
    rollback, and can import a subscription URL or snowlink:// links into the client.

    Kernel source, in order: -CoreFile, -KernelDir, -BaseUrl (https only), otherwise a
    kernels folder found next to this script (release zip / repo dist layout).

    Import:
      * Clash Verge Rev / Mihomo Party: a subscription URL is opened as
        clash://install-config?name=..&url=..; snowlink:// links become a YAML profile
        (proxies with `type: snowlink` + `uri:`), served once from 127.0.0.1 and imported
        through the same deep link. The YAML is also saved under Documents\snowlink.
      * Stock v2rayN cannot parse snowlink:// (the GUI parses links, not the core). The
        script prints the steps for a custom-config node (mihomo core) or points to the
        snowlink v2rayN build.
.EXAMPLE
    .\replace-core.ps1                                   # replace every detected core (kernels next to script)
    .\replace-core.ps1 -OneClick                         # elevate, replace, then ask for a link to import
    .\replace-core.ps1 -Client clash-verge -Import "snowlink://KEY@1.2.3.4:443?sni=a.com#home"
    .\replace-core.ps1 -NoReplace -Import https://sub.example.com/s/TOKEN
    .\replace-core.ps1 -KernelDir D:\dl\d20640f\kernels -Client v2rayN -CoreKind snowbox
    .\replace-core.ps1 -Restore                          # put every stock core back
    .\replace-core.ps1 -List                             # show what was found, change nothing
#>
[CmdletBinding()]
param(
    [ValidateSet("auto", "v2rayN", "clash-verge", "mihomo-party", "clash-nyanpasu", "gui-for-clash", "gui-for-singbox", "cfw")]
    [string]$Client = "auto",

    [ValidateSet("auto", "mihomo", "snowbox", "xray")]
    [string]$CoreKind = "auto",

    [string]$Dir = "",
    [string]$CoreFile = "",
    [string]$KernelDir = "",
    [string]$BaseUrl = "",
    [string]$Sha256 = "",
    [string]$Sha256SumsFile = "",
    [string]$Import = "",
    [string]$Name = "",
    [switch]$Restore,
    [switch]$List,
    [switch]$NoReplace,
    [switch]$NoImport,
    [switch]$Interactive,
    [switch]$OneClick,
    [switch]$PauseAtEnd,
    [switch]$SkipStopProcess
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"
$ScriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path

function Say([string]$Msg, [string]$Color = "Gray") { Write-Host "[snowlink] $Msg" -ForegroundColor $Color }

function Test-IsAdmin {
    $id = [Security.Principal.WindowsIdentity]::GetCurrent()
    return (New-Object Security.Principal.WindowsPrincipal($id)).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

function Get-HostArch {
    $a = $env:PROCESSOR_ARCHITEW6432
    if (-not $a) { $a = $env:PROCESSOR_ARCHITECTURE }
    if ($a -eq "ARM64") { return "arm64" }
    return "amd64"
}

function Assert-HttpsUrl([string]$Url) {
    if ($Url -notmatch '^https://') { throw "Refusing non-HTTPS URL: $Url (only https:// is permitted)" }
}

function Get-Sha([string]$Path) { return (Get-FileHash -Algorithm SHA256 -LiteralPath $Path).Hash.ToLowerInvariant() }

function Find-InSums([string]$SumsPath, [string]$AssetName) {
    foreach ($line in (Get-Content -LiteralPath $SumsPath)) {
        $t = $line.Trim()
        if ($t -match '^([0-9a-fA-F]{64})\s+\*?(.+)$') {
            if ([System.IO.Path]::GetFileName($Matches[2].Trim()) -eq $AssetName) { return $Matches[1].ToLowerInvariant() }
        }
    }
    return ""
}

function Get-AssetName([string]$Kind) {
    $prefix = switch ($Kind) { "mihomo" { "mihomo" } "snowbox" { "snowbox" } "xray" { "snowxray" } }
    return "$prefix-windows-$(Get-HostArch).exe"
}

function Get-KindFromFileName([string]$Leaf) {
    $l = $Leaf.ToLowerInvariant()
    if ($l.StartsWith("snowxray") -or $l.StartsWith("xray")) { return "xray" }
    if ($l.StartsWith("snowbox") -or $l.StartsWith("sing-box")) { return "snowbox" }
    if ($l.StartsWith("mihomo") -or $l.Contains("mihomo") -or $l.StartsWith("clash")) { return "mihomo" }
    return ""
}

# ---------------------------------------------------------------- discovery
# Rel = core path relative to the install dir; Procs = processes to stop before replacing.
$Layouts = @(
    @{ Client="v2rayN";       Kind="snowbox"; Rel="bin\sing_box\sing-box.exe";          Procs=@("v2rayN","sing-box") },
    @{ Client="v2rayN";       Kind="xray";    Rel="bin\xray\xray.exe";                  Procs=@("v2rayN","xray") },
    @{ Client="v2rayN";       Kind="mihomo";  Rel="bin\mihomo\mihomo.exe";              Procs=@("v2rayN","mihomo") },
    @{ Client="clash-verge";  Kind="mihomo";  Rel="verge-mihomo.exe";                   Procs=@("clash-verge","verge-mihomo","verge-mihomo-alpha") },
    @{ Client="clash-verge";  Kind="mihomo";  Rel="verge-mihomo-alpha.exe";             Procs=@("clash-verge","verge-mihomo","verge-mihomo-alpha") },
    @{ Client="mihomo-party"; Kind="mihomo";  Rel="resources\sidecar\mihomo.exe";       Procs=@("Mihomo Party","mihomo-party","Clash Party","clash-party","mihomo","mihomo-alpha") },
    @{ Client="mihomo-party"; Kind="mihomo";  Rel="resources\sidecar\mihomo-alpha.exe"; Procs=@("Mihomo Party","mihomo-party","Clash Party","clash-party","mihomo","mihomo-alpha") },
    @{ Client="clash-nyanpasu"; Kind="mihomo"; Rel="mihomo.exe";                        Procs=@("Clash Nyanpasu","clash-nyanpasu","mihomo","mihomo-alpha") },
    @{ Client="clash-nyanpasu"; Kind="mihomo"; Rel="mihomo-alpha.exe";                  Procs=@("Clash Nyanpasu","clash-nyanpasu","mihomo","mihomo-alpha") },
    # GUI.for.* keep their cores in the data dir: <exe dir>\data when present, else %LOCALAPPDATA%\GUI.for.*.
    @{ Client="gui-for-clash";   Kind="mihomo";  Rel="mihomo\mihomo.exe";               Procs=@("GUI.for.Clash","mihomo","mihomo-alpha") },
    @{ Client="gui-for-clash";   Kind="mihomo";  Rel="mihomo\mihomo-alpha.exe";         Procs=@("GUI.for.Clash","mihomo","mihomo-alpha") },
    @{ Client="gui-for-singbox"; Kind="snowbox"; Rel="sing-box\sing-box.exe";           Procs=@("GUI.for.SingBox","sing-box","sing-box-latest") },
    @{ Client="gui-for-singbox"; Kind="snowbox"; Rel="sing-box\sing-box-latest.exe";    Procs=@("GUI.for.SingBox","sing-box","sing-box-latest") },
    @{ Client="cfw";          Kind="mihomo";  Rel="resources\static\files\win\x64\clash-win64.exe"; Procs=@("Clash for Windows","clash-win64") }
)

function Get-InstallDirs {
    $dirs = @{}   # client -> list of dirs
    foreach ($c in @("v2rayN","clash-verge","mihomo-party","clash-nyanpasu","gui-for-clash","gui-for-singbox","cfw")) { $dirs[$c] = New-Object System.Collections.Generic.List[string] }
    function AddDir($c, $d) { if ($d -and (Test-Path -LiteralPath $d -PathType Container) -and -not $dirs[$c].Contains($d)) { $dirs[$c].Add($d) } }

    if ($Dir -ne "") {
        foreach ($c in @($dirs.Keys)) { AddDir $c $Dir; AddDir $c (Join-Path $Dir "data") }
        return $dirs
    }

    # 1. registry uninstall entries (installers)
    $patterns = @{ "clash-verge"='^Clash Verge'; "mihomo-party"='^(Mihomo|Clash) Party'; "clash-nyanpasu"='^Clash Nyanpasu'; "cfw"='^Clash for Windows'; "v2rayN"='^v2rayN' }
    $keys = @("HKLM:\Software\Microsoft\Windows\CurrentVersion\Uninstall\*",
              "HKLM:\Software\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall\*",
              "HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\*")
    foreach ($k in $keys) {
        foreach ($e in @(Get-ItemProperty -Path $k -ErrorAction SilentlyContinue)) {
            $dn = $e.PSObject.Properties["DisplayName"]
            if (-not $dn -or -not $dn.Value) { continue }
            foreach ($c in $patterns.Keys) {
                if ($dn.Value -notmatch $patterns[$c]) { continue }
                $loc = $e.PSObject.Properties["InstallLocation"]
                if ($loc -and $loc.Value) { AddDir $c ($loc.Value.Trim('"').TrimEnd('\')) }
                $icon = $e.PSObject.Properties["DisplayIcon"]
                if ($icon -and $icon.Value) { AddDir $c (Split-Path -Parent (($icon.Value -split ',')[0].Trim('"'))) }
            }
        }
    }
    # 2. running processes (portable v2rayN lives anywhere)
    $procMap = @{ "v2rayN"="v2rayN"; "clash-verge"="clash-verge"; "Mihomo Party"="mihomo-party"; "mihomo-party"="mihomo-party"; "Clash Party"="mihomo-party"; "clash-party"="mihomo-party"; "Clash for Windows"="cfw"; "Clash Nyanpasu"="clash-nyanpasu"; "clash-nyanpasu"="clash-nyanpasu" }
    foreach ($p in $procMap.Keys) {
        foreach ($proc in @(Get-Process -Name $p -ErrorAction SilentlyContinue)) {
            try { if ($proc.Path) { AddDir $procMap[$p] (Split-Path -Parent $proc.Path) } } catch { }
        }
    }
    # 3. usual locations
    foreach ($d in @("$env:USERPROFILE\Desktop\v2rayN", "$env:USERPROFILE\Downloads\v2rayN", "$env:LOCALAPPDATA\v2rayN", "C:\v2rayN", "D:\v2rayN",
                     "$env:USERPROFILE\Desktop\v2rayN-windows-64", "$env:USERPROFILE\Desktop\v2rayN-windows-64-desktop")) { AddDir "v2rayN" $d }
    foreach ($d in @("$env:ProgramFiles\Clash Verge", "$env:LOCALAPPDATA\Programs\Clash Verge", "$env:LOCALAPPDATA\Clash Verge")) { AddDir "clash-verge" $d }
    foreach ($d in @("$env:ProgramFiles\Mihomo Party", "$env:LOCALAPPDATA\Programs\Mihomo Party", "$env:LOCALAPPDATA\Programs\mihomo-party",
                     "$env:ProgramFiles\Clash Party", "$env:LOCALAPPDATA\Programs\Clash Party", "$env:LOCALAPPDATA\Programs\clash-party")) { AddDir "mihomo-party" $d }
    foreach ($d in @("$env:ProgramFiles\Clash for Windows", "$env:LOCALAPPDATA\Programs\Clash for Windows")) { AddDir "cfw" $d }
    foreach ($d in @("$env:ProgramFiles\Clash Nyanpasu", "$env:LOCALAPPDATA\Programs\Clash Nyanpasu")) { AddDir "clash-nyanpasu" $d }
    foreach ($g in @(@{ C="gui-for-clash"; N="GUI.for.Clash" }, @{ C="gui-for-singbox"; N="GUI.for.SingBox" })) {
        foreach ($proc in @(Get-Process -Name $g.N -ErrorAction SilentlyContinue)) {
            try { if ($proc.Path) { AddDir $g.C (Join-Path (Split-Path -Parent $proc.Path) "data") } } catch { }
        }
        AddDir $g.C (Join-Path $env:LOCALAPPDATA $g.N)
    }
    return $dirs
}

function Find-Targets {
    $dirs = Get-InstallDirs
    $found = New-Object System.Collections.Generic.List[object]
    $seen = @{}
    foreach ($l in $Layouts) {
        if ($Client -ne "auto" -and $l.Client -ne $Client) { continue }
        if ($CoreKind -ne "auto" -and $l.Kind -ne $CoreKind) { continue }
        foreach ($d in $dirs[$l.Client]) {
            $p = Join-Path $d $l.Rel
            if (-not (Test-Path -LiteralPath $p -PathType Leaf)) { continue }
            $key = (Resolve-Path -LiteralPath $p).Path.ToLowerInvariant()
            if ($seen.ContainsKey($key)) { continue }
            $seen[$key] = $true
            $found.Add([PSCustomObject]@{ Client=$l.Client; Kind=$l.Kind; Path=(Resolve-Path -LiteralPath $p).Path; Procs=$l.Procs; InstallDir=$d })
        }
    }
    return ,$found
}

# ---------------------------------------------------------------- kernel source
function Find-KernelDir {
    if ($KernelDir -ne "") {
        if (-not (Test-Path -LiteralPath $KernelDir -PathType Container)) { throw "KernelDir not found: $KernelDir" }
        return (Resolve-Path -LiteralPath $KernelDir).Path
    }
    $cands = @($ScriptDir, (Join-Path $ScriptDir "kernels"), (Join-Path $ScriptDir "..\kernels"), (Join-Path $ScriptDir "..\cores"))
    $dist = Join-Path $ScriptDir "..\..\dist"
    if (Test-Path -LiteralPath $dist) {
        $cands += @(Get-ChildItem -LiteralPath $dist -Directory | Sort-Object LastWriteTime -Descending | ForEach-Object { Join-Path $_.FullName "kernels" })
    }
    foreach ($c in $cands) {
        if ((Test-Path -LiteralPath $c -PathType Container) -and @(Get-ChildItem -LiteralPath $c -Filter "*-windows-*.exe" -ErrorAction SilentlyContinue).Count -gt 0) {
            return (Resolve-Path -LiteralPath $c).Path
        }
    }
    return ""
}

function Find-SumsFor([string]$Folder) {
    if ($Sha256SumsFile -ne "") { return (Resolve-Path -LiteralPath $Sha256SumsFile).Path }
    foreach ($c in @((Join-Path $Folder "SHA256SUMS"), (Join-Path $Folder "..\SHA256SUMS"))) {
        if (Test-Path -LiteralPath $c -PathType Leaf) { return (Resolve-Path -LiteralPath $c).Path }
    }
    return ""
}

$script:KernelCache = @{}   # kind -> verified local path
$script:TempDir = Join-Path ([System.IO.Path]::GetTempPath()) ("snowlink-core-" + [guid]::NewGuid().ToString("N"))

function Get-VerifiedKernel([string]$Kind, [object[]]$AllTargets) {
    if ($script:KernelCache.ContainsKey($Kind)) { return $script:KernelCache[$Kind] }
    $asset = Get-AssetName $Kind
    $src = ""; $expected = ""

    if ($CoreFile -ne "") {
        if (-not (Test-Path -LiteralPath $CoreFile -PathType Leaf)) { throw "CoreFile not found: $CoreFile" }
        $src = (Resolve-Path -LiteralPath $CoreFile).Path
        $fileKind = Get-KindFromFileName (Split-Path -Leaf $src)
        $kinds = @($AllTargets | ForEach-Object { $_.Kind } | Sort-Object -Unique)
        if ($fileKind -eq "" -and $kinds.Count -gt 1) {
            throw "Cannot tell which core '$src' is and several core kinds were found ($($kinds -join ', ')). Add -CoreKind."
        }
        if ($fileKind -ne "" -and $fileKind -ne $Kind) { return $null }   # this file is for another core kind
        $expected = $Sha256.ToLowerInvariant()
        if ($expected -eq "") {
            $sums = Find-SumsFor (Split-Path -Parent $src)
            if ($sums -ne "") { $expected = Find-InSums $sums (Split-Path -Leaf $src) }
        }
        if ($expected -eq "") { throw "SHA256 is required for $src. Pass -Sha256 <hex> or -Sha256SumsFile <path>." }
    } elseif ($BaseUrl -ne "") {
        Assert-HttpsUrl $BaseUrl
        New-Item -ItemType Directory -Force -Path $script:TempDir | Out-Null
        $base = $BaseUrl.TrimEnd("/")
        $sumsPath = Join-Path $script:TempDir "SHA256SUMS"
        if (-not (Test-Path -LiteralPath $sumsPath)) {
            Say "Downloading $base/SHA256SUMS"
            Invoke-WebRequest -Uri "$base/SHA256SUMS" -OutFile $sumsPath -UseBasicParsing
        }
        $expected = Find-InSums $sumsPath $asset
        if ($expected -eq "") { throw "$asset is not listed in $base/SHA256SUMS" }
        $src = Join-Path $script:TempDir $asset
        $ok = $false
        foreach ($u in @("$base/$asset", "$base/kernels/$asset")) {
            try { Say "Downloading $u"; Invoke-WebRequest -Uri $u -OutFile $src -UseBasicParsing; $ok = $true; break } catch { Say "  not found: $u" "DarkYellow" }
        }
        if (-not $ok) { throw "Could not download $asset from $base" }
    } else {
        $kd = Find-KernelDir
        if ($kd -eq "") { throw "No kernels found. Put the kernels folder next to this script, or pass -KernelDir / -CoreFile / -BaseUrl." }
        $src = Join-Path $kd $asset
        if (-not (Test-Path -LiteralPath $src -PathType Leaf)) { throw "$asset not found in $kd" }
        $sums = Find-SumsFor $kd
        if ($sums -eq "") { throw "SHA256SUMS not found next to $kd (or pass -Sha256SumsFile)" }
        $expected = Find-InSums $sums $asset
        if ($expected -eq "") { throw "$asset is not listed in $sums" }
    }

    $actual = Get-Sha $src
    if ($actual -ne $expected) { throw "SHA256 mismatch for $src! expected $expected, got $actual" }
    Say "SHA256 OK  $asset  $actual" "Cyan"
    $script:KernelCache[$Kind] = [PSCustomObject]@{ Path=$src; Sha=$actual }
    return $script:KernelCache[$Kind]
}

# ---------------------------------------------------------------- replace / restore
function Stop-ClientProcesses([string[]]$Names) {
    if ($SkipStopProcess) { return }
    foreach ($n in $Names) {
        $procs = @(Get-Process -Name $n -ErrorAction SilentlyContinue)
        if ($procs.Count -gt 0) {
            Say "Stopping $n"
            $procs | Stop-Process -Force -ErrorAction SilentlyContinue
        }
    }
    Start-Sleep -Milliseconds 800
}

function Copy-WithRetry([string]$From, [string]$To) {
    for ($i = 1; $i -le 6; $i++) {
        try {
            $tmp = "$To.snowlink.tmp"
            Copy-Item -LiteralPath $From -Destination $tmp -Force
            Move-Item -LiteralPath $tmp -Destination $To -Force
            return
        } catch {
            Remove-Item -LiteralPath "$To.snowlink.tmp" -Force -ErrorAction SilentlyContinue
            if ($_.Exception -is [System.UnauthorizedAccessException] -and -not (Test-IsAdmin)) {
                throw "Access denied writing $To. Run PowerShell as Administrator (or use replace-core-oneclick.cmd)."
            }
            if ($i -eq 6) { throw "Could not write $To (file in use?): $($_.Exception.Message)" }
            Start-Sleep -Seconds 1
        }
    }
}

function Get-OrigPath([string]$Path) { return "$Path.snowlink-orig" }

function Invoke-Replace([object[]]$Targets) {
    $changed = New-Object System.Collections.Generic.List[object]
    foreach ($t in $Targets) {
        $k = Get-VerifiedKernel $t.Kind $Targets
        if ($null -eq $k) { Say "Skip $($t.Path): -CoreFile is for another core kind" "DarkYellow"; continue }
        $cur = Get-Sha $t.Path
        if ($cur -eq $k.Sha) { Say "Already snowlink: $($t.Path)" "Green"; continue }

        Stop-ClientProcesses $t.Procs
        $orig = Get-OrigPath $t.Path
        if (-not (Test-Path -LiteralPath $orig)) {
            # Older versions of this tool left <core>.bak.<timestamp>; the oldest one is the stock core.
            $legacy = @(Get-ChildItem -LiteralPath (Split-Path -Parent $t.Path) -Filter "$(Split-Path -Leaf $t.Path).bak.*" -ErrorAction SilentlyContinue | Sort-Object Name)
            if ($legacy.Count -gt 0) { Copy-Item -LiteralPath $legacy[0].FullName -Destination $orig -Force }
            else { Copy-Item -LiteralPath $t.Path -Destination $orig -Force }
            Say "Stock core saved as $orig"
        }
        Copy-WithRetry $k.Path $t.Path
        if ((Get-Sha $t.Path) -ne $k.Sha) { throw "Post-copy SHA256 check failed for $($t.Path)" }
        Say "Replaced [$($t.Client)/$($t.Kind)] $($t.Path)" "Green"
        $changed.Add($t)
    }
    return ,$changed
}

function Invoke-Restore([object[]]$Targets) {
    foreach ($t in $Targets) {
        $orig = Get-OrigPath $t.Path
        $src = ""
        if (Test-Path -LiteralPath $orig) { $src = $orig }
        else {
            $legacy = @(Get-ChildItem -LiteralPath (Split-Path -Parent $t.Path) -Filter "$(Split-Path -Leaf $t.Path).bak.*" -ErrorAction SilentlyContinue | Sort-Object Name)
            if ($legacy.Count -gt 0) { $src = $legacy[0].FullName }
        }
        if ($src -eq "") { Say "No backup for $($t.Path) (never replaced?)" "DarkYellow"; continue }
        Stop-ClientProcesses $t.Procs
        Copy-WithRetry $src $t.Path
        Remove-Item -LiteralPath $orig -Force -ErrorAction SilentlyContinue
        Get-ChildItem -LiteralPath (Split-Path -Parent $t.Path) -Filter "$(Split-Path -Leaf $t.Path).bak.*" -ErrorAction SilentlyContinue | Remove-Item -Force -ErrorAction SilentlyContinue
        Say "Restored stock core: $($t.Path)" "Green"
    }
}

function Write-AfterReplaceNotes([object[]]$Changed) {
    $clients = @($Changed | ForEach-Object { $_.Client } | Sort-Object -Unique)
    if ($clients -contains "clash-verge") {
        Say "Clash Verge Rev: if you use Service Mode / TUN, open Settings > Service Mode and reinstall the service," "Yellow"
        Say "  otherwise the service rejects the new core (digest mismatch). Do not use 'upgrade core' or it is replaced again." "Yellow"
    }
    if ($clients -contains "v2rayN") {
        Say "v2rayN: do not run 'Check update > core' or the stock core comes back (re-run this script if it does)." "Yellow"
    }
    if ($clients -contains "mihomo-party") {
        Say "Mihomo/Clash Party: turn off core auto-update; if the core runs with elevated permission, re-grant it in Settings." "Yellow"
    }
}

# ---------------------------------------------------------------- import
function ConvertTo-YamlString([string]$s) { return '"' + ($s -replace '\\', '\\' -replace '"', '\"') + '"' }

function Get-LinkName([string]$Link) {
    $i = $Link.IndexOf('#')
    if ($i -ge 0 -and $i -lt $Link.Length - 1) { return [uri]::UnescapeDataString($Link.Substring($i + 1)).Trim() }
    if ($Link -match '@\[?([^\]/?#]+?)\]?(:\d+)?([/?#]|$)') { return "snowlink $($Matches[1])" }
    return "snowlink"
}

function New-SnowlinkYaml([string[]]$Links) {
    $names = New-Object System.Collections.Generic.List[string]
    $sb = New-Object System.Text.StringBuilder
    [void]$sb.AppendLine("# Generated by snowlink replace-core. Needs the snowlink mihomo core (type: snowlink).")
    [void]$sb.AppendLine("proxies:")
    foreach ($l in $Links) {
        $n = Get-LinkName $l
        $base = $n; $j = 2
        while ($names.Contains($n)) { $n = "$base $j"; $j++ }
        $names.Add($n)
        [void]$sb.AppendLine("  - name: $(ConvertTo-YamlString $n)")
        [void]$sb.AppendLine("    type: snowlink")
        [void]$sb.AppendLine("    uri: $(ConvertTo-YamlString $l)")
    }
    [void]$sb.AppendLine("proxy-groups:")
    [void]$sb.AppendLine("  - name: PROXY")
    [void]$sb.AppendLine("    type: select")
    [void]$sb.AppendLine("    proxies: [" + (($names | ForEach-Object { ConvertTo-YamlString $_ }) -join ", ") + ", DIRECT]")
    [void]$sb.AppendLine("rules:")
    foreach ($c in @("127.0.0.0/8","10.0.0.0/8","172.16.0.0/12","192.168.0.0/16","100.64.0.0/10","169.254.0.0/16")) { [void]$sb.AppendLine("  - IP-CIDR,$c,DIRECT,no-resolve") }
    foreach ($c in @("::1/128","fc00::/7","fe80::/10")) { [void]$sb.AppendLine("  - IP-CIDR6,$c,DIRECT,no-resolve") }
    [void]$sb.AppendLine("  - MATCH,PROXY")
    return @{ Text=$sb.ToString(); Names=$names }
}

function Test-ClashSchemeRegistered {
    foreach ($k in @("HKCU:\Software\Classes\clash\shell\open\command", "HKLM:\Software\Classes\clash\shell\open\command")) {
        if (Test-Path $k) { return $true }
    }
    return $false
}

function Get-ClashHandlerExe {
    foreach ($k in @("HKCU:\Software\Classes\clash\shell\open\command", "HKLM:\Software\Classes\clash\shell\open\command")) {
        $v = (Get-ItemProperty -Path $k -ErrorAction SilentlyContinue)
        if ($v -and $v.PSObject.Properties["(default)"]) {
            $cmd = [string]$v."(default)"
            if ($cmd -match '^\s*"([^"]+)"' -or $cmd -match '^\s*(.+?\.exe)') { return $Matches[1] }
        }
    }
    return ""
}

function Open-ClashDeepLink([string]$Url, [string]$ProfileName) {
    # A cold-started Clash Verge Rev drops the deep link it was launched with, so start the
    # handler first and give it time to come up.
    $exe = Get-ClashHandlerExe
    if ($exe -ne "" -and (Test-Path -LiteralPath $exe)) {
        $running = @(Get-Process -ErrorAction SilentlyContinue | Where-Object { try { $_.Path -eq $exe } catch { $false } })
        if ($running.Count -eq 0) {
            Say "Starting $(Split-Path -Leaf $exe) first..."
            Start-Process -FilePath $exe
            Start-Sleep -Seconds 10
        }
    }
    # name must come before url: Clash Verge Rev takes everything after "url=" as the URL.
    $link = "clash://install-config?name=$([uri]::EscapeDataString($ProfileName))&url=$([uri]::EscapeDataString($Url))"
    Say "Opening $($link.Substring(0, [Math]::Min(60, $link.Length)))..."
    try { Start-Process $link } catch { throw "No app handles clash:// links: $($_.Exception.Message)" }
}

function Serve-Once([string]$Body, [string]$FileName, [scriptblock]$Open, [int]$TimeoutSec = 120) {
    $listener = New-Object System.Net.Sockets.TcpListener([System.Net.IPAddress]::Loopback, 0)
    $listener.Start()
    try {
        $port = ($listener.LocalEndpoint).Port
        $token = [guid]::NewGuid().ToString("N")
        $path = "/$token/$([uri]::EscapeDataString($FileName))"
        & $Open "http://127.0.0.1:$port$path"
        $bytes = [System.Text.Encoding]::UTF8.GetBytes($Body)
        $deadline = (Get-Date).AddSeconds($TimeoutSec)
        while ((Get-Date) -lt $deadline) {
            if (-not $listener.Pending()) { Start-Sleep -Milliseconds 200; continue }
            $c = $listener.AcceptTcpClient()
            try {
                $c.ReceiveTimeout = 5000
                $s = $c.GetStream()
                $reader = New-Object System.IO.StreamReader($s, [System.Text.Encoding]::ASCII, $false, 4096, $true)
                $req = $reader.ReadLine()
                while ($true) { $h = $reader.ReadLine(); if ($null -eq $h -or $h -eq "") { break } }
                $ok = $req -match "^(GET|HEAD) (\S+)" -and $Matches[2] -eq $path
                if ($ok) {
                    $hdr = "HTTP/1.1 200 OK`r`nContent-Type: application/octet-stream`r`nContent-Disposition: attachment; filename*=UTF-8''$([uri]::EscapeDataString($FileName))`r`nContent-Length: $($bytes.Length)`r`nConnection: close`r`n`r`n"
                } else {
                    $hdr = "HTTP/1.1 404 Not Found`r`nContent-Length: 0`r`nConnection: close`r`n`r`n"
                }
                $hb = [System.Text.Encoding]::ASCII.GetBytes($hdr)
                $s.Write($hb, 0, $hb.Length)
                if ($ok -and $req.StartsWith("GET")) { $s.Write($bytes, 0, $bytes.Length); $s.Flush(); return $true }
                $s.Flush()
            } finally { $c.Close() }
        }
        return $false
    } finally { $listener.Stop() }
}

function Get-GuiForExe([object]$Target, [string]$ExeName) {
    $p = @(Get-Process -Name ([IO.Path]::GetFileNameWithoutExtension($ExeName)) -ErrorAction SilentlyContinue | Select-Object -First 1)
    if ($p.Count -gt 0) { try { if ($p[0].Path) { return @{ Exe = $p[0].Path; Running = $true } } } catch { } }
    # Portable layout: <app dir>\data is the data dir.
    if ((Split-Path -Leaf $Target.InstallDir) -eq "data") {
        $exe = Join-Path (Split-Path -Parent $Target.InstallDir) $ExeName
        if (Test-Path -LiteralPath $exe) { return @{ Exe = $exe; Running = $false } }
    }
    return $null
}

# GUI.for.* parse import links from their command line; a second launch forwards them to the running window.
function Open-GuiForLink([object]$Target, [string]$ExeName, [string]$Link) {
    $g = Get-GuiForExe $Target $ExeName
    if ($null -eq $g) { return $false }
    if (-not $g.Running) { Start-Process -FilePath $g.Exe; Start-Sleep -Seconds 8 }
    Start-Process -FilePath $g.Exe -ArgumentList "`"$Link`""
    return $true
}

function New-SnowboxOutbounds([string[]]$Links) {
    $names = New-Object System.Collections.Generic.List[string]
    $obs = foreach ($l in $Links) {
        $n = Get-LinkName $l; $base = $n; $j = 2
        while ($names.Contains($n)) { $n = "$base $j"; $j++ }
        $names.Add($n)
        [ordered]@{ type = "snowlink"; tag = $n; uri = $l }
    }
    return (@{ outbounds = @($obs) } | ConvertTo-Json -Depth 5)
}

function Invoke-Import([string]$Raw, [object[]]$Targets) {
    $items = @($Raw -split '\s+' | Where-Object { $_ -ne "" })
    if ($items.Count -eq 0) { return }
    $snow = @($items | Where-Object { $_ -match '^snowlink://' })
    $subs = @($items | Where-Object { $_ -match '^https?://' })
    if ($snow.Count -eq 0 -and $subs.Count -eq 0) { throw "Import expects a subscription URL (https://...) or snowlink:// links." }
    if ($snow.Count -gt 0 -and $subs.Count -gt 0) { throw "Import either one subscription URL or snowlink:// links, not both at once." }
    if ($subs.Count -gt 1) { throw "Import one subscription URL at a time." }

    $clients = @($Targets | ForEach-Object { $_.Client } | Sort-Object -Unique)
    $hasClash = ($clients -contains "clash-verge") -or ($clients -contains "mihomo-party") -or ($clients -contains "clash-nyanpasu") -or ($clients -contains "cfw") -or (($Client -eq "auto" -or $Client -eq "clash-verge" -or $Client -eq "mihomo-party" -or $Client -eq "clash-nyanpasu") -and (Test-ClashSchemeRegistered))
    $hasV2 = $clients -contains "v2rayN"
    $gfc = @($Targets | Where-Object { $_.Client -eq "gui-for-clash" } | Select-Object -First 1)
    $gfs = @($Targets | Where-Object { $_.Client -eq "gui-for-singbox" } | Select-Object -First 1)

    $outDir = Join-Path ([Environment]::GetFolderPath("MyDocuments")) "snowlink"
    $yamlPath = ""
    $profileName = $Name
    if ($snow.Count -gt 0) {
        $y = New-SnowlinkYaml $snow
        if ($profileName -eq "") { $profileName = if ($snow.Count -eq 1) { $y.Names[0] } else { "snowlink" } }
        $safe = ($profileName -replace '[\\/:*?"<>|\s]+', '_').Trim('_')
        if ($safe -eq "") { $safe = "snowlink" }
        New-Item -ItemType Directory -Force -Path $outDir | Out-Null
        $yamlPath = Join-Path $outDir "$safe.yaml"
        [System.IO.File]::WriteAllText($yamlPath, $y.Text, (New-Object System.Text.UTF8Encoding($false)))
        Say "Profile written: $yamlPath ($($snow.Count) node(s))" "Cyan"
        $pn = $profileName
        if ($hasClash) {
            if (Serve-Once $y.Text "$safe.yaml" { param($u) Open-ClashDeepLink $u $pn }) {
                Say "Profile handed to the Clash client. Select it on the Profiles page if it is not active." "Green"
            } else {
                Say "The client did not fetch the profile in time. Import it by hand: Profiles > New/Import > Local file: $yamlPath" "Yellow"
            }
        }
        if ($gfc.Count -gt 0) {
            $t = $gfc[0]
            $ok = try { Serve-Once $y.Text "$safe.yaml" { param($u) if (-not (Open-GuiForLink $t "GUI.for.Clash.exe" "clash://install-config?name=$([uri]::EscapeDataString($pn))&url=$([uri]::EscapeDataString($u))")) { throw "GUI.for.Clash.exe not found" } } } catch { Say "  $($_.Exception.Message)" "Yellow"; $false }
            if ($ok) { Say "GUI.for.Clash: added as subscription '$pn' (served once from 127.0.0.1; it will not refresh)." "Green" }
            else { Say "GUI.for.Clash: start the app and import $yamlPath as a local/manual subscription." "Yellow" }
        }
        if ($gfs.Count -gt 0) {
            $t = $gfs[0]
            $json = New-SnowboxOutbounds $snow
            $jsonPath = Join-Path $outDir "$safe.sing-box.json"
            [System.IO.File]::WriteAllText($jsonPath, $json, (New-Object System.Text.UTF8Encoding($false)))
            $ok = try { Serve-Once $json "$safe.json" { param($u) if (-not (Open-GuiForLink $t "GUI.for.SingBox.exe" "sing-box://import-remote-profile?url=$([uri]::EscapeDataString($u))&name=$([uri]::EscapeDataString($pn))")) { throw "GUI.for.SingBox.exe not found" } } } catch { Say "  $($_.Exception.Message)" "Yellow"; $false }
            if ($ok) { Say "GUI.for.SingBox: added as subscription '$pn' (sing-box outbounds with type snowlink)." "Green" }
            else { Say "GUI.for.SingBox: start the app and import $jsonPath as a manual subscription." "Yellow" }
        }
    } else {
        $url = $subs[0]
        if ($profileName -eq "") { try { $profileName = ([uri]$url).Host } catch { $profileName = "snowlink" } }
        if ($hasClash) {
            Open-ClashDeepLink $url $profileName
            Say "Subscription sent to the Clash client (it downloads it with its own UA, so the server can return Clash YAML)." "Green"
        }
        if ($gfc.Count -gt 0) {
            if (Open-GuiForLink $gfc[0] "GUI.for.Clash.exe" "clash://install-config?name=$([uri]::EscapeDataString($profileName))&url=$([uri]::EscapeDataString($url))") { Say "Subscription sent to GUI.for.Clash." "Green" }
            else { Say "GUI.for.Clash: start the app, then Subscriptions > Add: $url" "Yellow" }
        }
        if ($gfs.Count -gt 0) {
            if (Open-GuiForLink $gfs[0] "GUI.for.SingBox.exe" "sing-box://import-remote-profile?url=$([uri]::EscapeDataString($url))&name=$([uri]::EscapeDataString($profileName))") { Say "Subscription sent to GUI.for.SingBox (needs the server to answer with sing-box JSON)." "Green" }
            else { Say "GUI.for.SingBox: start the app, then Subscriptions > Add: $url" "Yellow" }
        }
    }

    if ($hasV2) {
        Write-Host ""
        Say "v2rayN (stock) cannot read snowlink:// links itself, even with the new core." "Yellow"
        if ($yamlPath -ne "") {
            try { Set-Clipboard -Value $yamlPath } catch { }
            Say "  Option A: Servers > Add custom configuration server > Browse: $yamlPath (path copied)," "Yellow"
            Say "            Core type: mihomo. Needs the mihomo core replaced (-CoreKind mihomo, done if it was found)." "Yellow"
        } else {
            try { Set-Clipboard -Value $subs[0] } catch { }
            Say "  Option A: Subscription group > Subscription group settings > Add, paste the URL (copied)." "Yellow"
            Say "            Works only if the server returns full configs for v2rayN, not bare snowlink:// lines." "Yellow"
        }
        Say "  Option B (recommended): use the snowlink v2rayN build (v2rayn-win-x64-*.zip), which imports snowlink:// directly." "Yellow"
    }
    if (-not $hasClash -and -not $hasV2 -and $gfc.Count -eq 0 -and $gfs.Count -eq 0) {
        Say "No client to import into was found." "Yellow"
        if ($yamlPath -ne "") { Say "  The profile is at $yamlPath; load it in any client that runs the snowlink mihomo core." "Yellow" }
    }
}

# ---------------------------------------------------------------- main
try {
    if ($OneClick) {
        if (-not (Test-IsAdmin)) {
            Say "Step 1/2: replacing cores (accept the administrator prompt)..." "Cyan"
            $psExe = (Get-Process -Id $PID).Path
            $args1 = @("-NoProfile", "-ExecutionPolicy", "Bypass", "-File", "`"$($MyInvocation.MyCommand.Path)`"", "-NoImport", "-PauseAtEnd")
            if ($Client -ne "auto") { $args1 += @("-Client", $Client) }
            if ($Dir -ne "") { $args1 += @("-Dir", "`"$Dir`"") }
            if ($KernelDir -ne "") { $args1 += @("-KernelDir", "`"$KernelDir`"") }
            $p = Start-Process -FilePath $psExe -Verb RunAs -ArgumentList ($args1 -join " ") -Wait -PassThru
            if ($p.ExitCode -ne 0) { Say "Core replacement exited with code $($p.ExitCode)." "Red" }
            $NoReplace = $true
        }
        $Interactive = $true
    }

    $targets = Find-Targets
    if ($List) {
        if ($targets.Count -eq 0) { Say "No supported client found. Use -Dir <install dir> for a portable install." "Yellow" }
        foreach ($t in $targets) {
            $state = if (Test-Path -LiteralPath (Get-OrigPath $t.Path)) { "snowlink (stock saved)" } else { "stock" }
            Say ("{0,-13} {1,-8} {2}  [{3}]" -f $t.Client, $t.Kind, $t.Path, $state)
        }
        exit 0
    }

    if ($Restore) {
        if ($targets.Count -eq 0) { throw "No supported client found. Use -Dir <install dir>." }
        Invoke-Restore $targets
        exit 0
    }

    if (-not $NoReplace) {
        if ($targets.Count -eq 0) { throw "No supported client found. Install one, or pass -Dir <install dir> for a portable install." }
        Say "Found $($targets.Count) core(s):"
        foreach ($t in $targets) { Say ("  {0,-13} {1,-8} {2}" -f $t.Client, $t.Kind, $t.Path) }
        $changed = Invoke-Replace $targets
        Write-AfterReplaceNotes $changed
    }

    if (-not $NoImport) {
        $raw = $Import
        if ($raw -eq "" -and $Interactive) {
            Write-Host ""
            $raw = Read-Host "[snowlink] Paste a subscription URL or snowlink:// link to import (Enter to skip)"
        }
        if ($raw -ne "") { Invoke-Import $raw $targets }
    }
    Say "Done." "Green"
} catch {
    Say "ERROR: $($_.Exception.Message)" "Red"
    if ($PauseAtEnd -or $Interactive) { Read-Host "Press Enter to close" | Out-Null }
    exit 1
} finally {
    Remove-Item -Recurse -Force -LiteralPath $script:TempDir -ErrorAction SilentlyContinue
}
if ($PauseAtEnd -or $Interactive) { Read-Host "Press Enter to close" | Out-Null }
