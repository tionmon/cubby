$ErrorActionPreference = "Stop"

$Root = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
$Version = if ($env:VERSION) { $env:VERSION } else { "0.1.0" }
$Commit = try { (git -C $Root rev-parse --short HEAD 2>$null) } catch { "dev" }
if (-not $Commit) { $Commit = "dev" }
$BuildTime = (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ")
$LdFlags = "-s -w -X main.version=$Version -X main.commit=$Commit -X main.buildTime=$BuildTime"

Write-Host "==> Building frontend (Vite + Brotli/Gzip + size budget check)"
pnpm -C "$Root\web" build

$DistDir = Join-Path $Root "dist"
New-Item -ItemType Directory -Force -Path $DistDir | Out-Null

$Targets = @(
    @{ GOOS = "windows"; GOARCH = "amd64"; Ext = ".exe" },
    @{ GOOS = "linux";   GOARCH = "amd64"; Ext = "" },
    @{ GOOS = "linux";   GOARCH = "arm64"; Ext = "" }
)

foreach ($t in $Targets) {
    $Out = Join-Path $DistDir "cubby_$($t.GOOS)_$($t.GOARCH)$($t.Ext)"
    Write-Host "==> Building $($t.GOOS)/$($t.GOARCH) -> $Out"
    $env:CGO_ENABLED = "0"
    $env:GOOS = $t.GOOS
    $env:GOARCH = $t.GOARCH
    Push-Location $Root
    try {
        go build -trimpath -ldflags $LdFlags -o $Out ./cmd/cubby
    } finally {
        Pop-Location
    }
    Get-Item $Out | Select-Object Name, Length
}
Write-Host "==> Done!"
