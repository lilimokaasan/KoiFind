param(
    [string]$Version = "v1.0.0",
    [switch]$DebugBuild,
    [switch]$SkipTests
)

$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $MyInvocation.MyCommand.Path

Write-Host "==> 1. Building KoiFind UI (ui/)..." -ForegroundColor Magenta
Push-Location (Join-Path $root "ui")
try {
    if (-not (Test-Path "node_modules")) {
        npm install
        if ($LASTEXITCODE -ne 0) { throw "npm install failed" }
    }
    npx tsc --noEmit
    if ($LASTEXITCODE -ne 0) { throw "TypeScript check failed" }
    npm run build
    if ($LASTEXITCODE -ne 0) { throw "Vite build failed" }
} finally {
    Pop-Location
}

$distKeep = Join-Path $root "cmd\koifind\dist\.gitkeep"
if (-not (Test-Path $distKeep)) {
    New-Item -ItemType File -Force -Path $distKeep | Out-Null
}

if (-not $SkipTests) {
    Write-Host "==> 2. Running Go unit & integration tests..." -ForegroundColor Magenta
    Push-Location $root
    try {
        go test ./...
        if ($LASTEXITCODE -ne 0) { throw "go test failed" }
    } finally {
        Pop-Location
    }
}

Write-Host "==> 3. Compiling self-contained KoiFind.exe ($Version, CGO_ENABLED=0)..." -ForegroundColor Magenta
Push-Location $root
try {
    $env:CGO_ENABLED = "0"
    $ldflags = "-s -w -H=windowsgui -X koifind/internal/updater.Version=$Version"
    if ($DebugBuild) {
        $ldflags = "-s -w -X koifind/internal/updater.Version=$Version"
    }
    go build -p 2 -trimpath -ldflags $ldflags -o (Join-Path $root "KoiFind.exe") ./cmd/koifind
    if ($LASTEXITCODE -ne 0) { throw "go build failed" }
} finally {
    Pop-Location
}

$exePath = Join-Path $root "KoiFind.exe"
$exe = Get-Item $exePath
$hash = (Get-FileHash -Path $exePath -Algorithm SHA256).Hash.ToLowerInvariant()
$shaPath = Join-Path $root "KoiFind.exe.sha256"
Set-Content -Path $shaPath -Value "$hash  KoiFind.exe" -NoNewline -Encoding ASCII
Add-Content -Path $shaPath -Value "" -Encoding ASCII

Write-Host ("==> Built {0} ({1:N2} MB)" -f $exe.FullName, ($exe.Length / 1MB)) -ForegroundColor Green
Write-Host ("==> SHA-256: {0} -> {1}" -f $hash, $shaPath) -ForegroundColor Green
