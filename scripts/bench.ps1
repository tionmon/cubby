$ErrorActionPreference = "Stop"

$Root = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
$Bin = Join-Path $Root "dist\cubby_windows_amd64.exe"
$Port = 18089
$Tmp = Join-Path $env:TEMP ("cubby-bench-" + [guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Force -Path "$Tmp\files", "$Tmp\data" | Out-Null

$Proc = Start-Process -FilePath $Bin -ArgumentList @("serve", "$Tmp\files", "--listen", "127.0.0.1:$Port", "--data-dir", "$Tmp\data", "--memory-limit", "64MiB", "-a", "admin:benchpass@/:rw") -PassThru -NoNewWindow
try {
    Start-Sleep -Seconds 2
    $Proc.Refresh()
    Write-Host ("Idle WorkingSet64: {0:N2} MiB" -f ($Proc.WorkingSet64 / 1MB))

    go run -C $Root ./tools/loadgen -url "http://127.0.0.1:$Port" -user admin -pass benchpass -mount files -c 20 -size-mb 16 -zip-c 5 -enum-n 25

    $Proc.Refresh()
    Write-Host ("Post-load WorkingSet64: {0:N2} MiB (Peak: {1:N2} MiB)" -f ($Proc.WorkingSet64 / 1MB), ($Proc.PeakWorkingSet64 / 1MB))
} finally {
    Stop-Process -Id $Proc.Id -Force -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force $Tmp -ErrorAction SilentlyContinue
}
