# Real-link test of "TCP long flow + UDP short burst" for snowlink (local network -> remote VPS).
# Run in this folder on the client machine. Needs: a unified snowlink link in $env:SNOWLINK_URI,
# and snowlink-bench source running on the VPS at 127.0.0.1:9000 (see README.md).
# Output: burst-real.jsonl (one JSON line per run). No key is written to any file.
param([string]$Target = "127.0.0.1:9000", [int]$Rounds = 3)
$ErrorActionPreference = "Stop"
if (-not $env:SNOWLINK_URI) { throw "set `$env:SNOWLINK_URI to the unified snowlink:// link first" }
$out = Join-Path $PSScriptRoot "burst-real.jsonl"; "" | Set-Content $out
$modes = @("off", "force", "auto", "split")
for ($r = 1; $r -le $Rounds; $r++) {
  $order = if ($r % 2 -eq 0) { $modes[($modes.Length-1)..0] } else { $modes }
  foreach ($m in $order) {
    foreach ($w in @("burst", "mixed")) {
      $a = if ($m -eq "split") { @("-udpmode","auto","-split") } else { @("-udpmode",$m) }
      $log = Join-Path $PSScriptRoot "socks-$r-$m-$w.log"
      $p = Start-Process -FilePath (Join-Path $PSScriptRoot "snowlink-socks.exe") `
           -ArgumentList (@("-v","-listen","127.0.0.1:18080","-uri",$env:SNOWLINK_URI) + $a) `
           -RedirectStandardError $log -PassThru -WindowStyle Hidden
      Start-Sleep -Seconds 12   # let auto mode finish its first UDP probe
      $line = & (Join-Path $PSScriptRoot "snowlink-bench.exe") socks -s 127.0.0.1:18080 -t $Target -w $w -label $m
      Stop-Process -Id $p.Id -Force
      $line = $line -replace '^\{', "{`"round`":$r,"
      Add-Content $out $line; Write-Host $line
      # UDP state seen by the client during this run (no key in these lines)
      Select-String -Path $log -Pattern "udp .* (probe|limited|active|policing|black hole)" | ForEach-Object { Add-Content (Join-Path $PSScriptRoot "udp-states.txt") "$r $m $w $($_.Line)" }
    }
  }
}
Write-Host "done -> $out"
