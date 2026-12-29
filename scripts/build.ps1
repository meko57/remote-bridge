<#
  VdsBridge derleme betiği.
    .\scripts\build.ps1                    dist\vdsagent.exe, dist\vdsctl.exe ve dist\SHA256SUMS.txt
    .\scripts\build.ps1 -Test              önce go vet ve go test çalıştırır
    .\scripts\build.ps1 -Version 0.3.0     sürüm dizesini exe'lere yazar (varsayılan: proto.Version)
    .\scripts\build.ps1 -Out dist\deneme   başka klasöre derler (dist\vdsctl.exe açıkken işe yarar)
  Önce proje içi taşınabilir Go'yu (.tools\go) kullanır, yoksa PATH'teki go'yu.
  Kurulum için ayrı paket yoktur: vdsagent.exe konsol sihirbazını, vdsctl.exe grafik kurucusunu içerir.
#>
param([switch]$Test, [string]$Version = '', [string]$Out = '')
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
if (Test-Path (Join-Path $root '.tools\go\bin\go.exe')) {
    . (Join-Path $PSScriptRoot 'env.ps1')
} elseif (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    throw "Go bulunamadı. '.tools\go' yok ve PATH'te go yok. https://go.dev/dl adresinden Go 1.22+ kurun."
}
Set-Location $root

$saved = @{ GOOS = $env:GOOS; GOARCH = $env:GOARCH; CGO_ENABLED = $env:CGO_ENABLED }
try {
    $env:GOOS = 'windows'; $env:GOARCH = 'amd64'; $env:CGO_ENABLED = '0'

    if ($Test) {
        go vet ./...
        if ($LASTEXITCODE) { throw 'go vet başarısız' }
        go vet -tags devcli ./cmd/vdsctl
        if ($LASTEXITCODE) { throw 'go vet (devcli) başarısız' }
        go test ./... -count=1
        if ($LASTEXITCODE) { throw 'go test başarısız' }
    }

    $ld = '-s -w'
    if ($Version) { $ld += " -X vdsbridge/internal/proto.Version=$Version" }
    $dist = Join-Path $root 'dist'
    if ($Out) { $dist = if ([IO.Path]::IsPathRooted($Out)) { $Out } else { Join-Path $root $Out } }
    New-Item -ItemType Directory -Force $dist | Out-Null
    # vdsagent (VDS) konsol programıdır; vdsctl (PC) pencereli programdır: hiç konsol açmaz
    Write-Host 'derleniyor: vdsagent.exe'
    go build -trimpath -ldflags $ld -o (Join-Path $dist 'vdsagent.exe') ./cmd/vdsagent
    if ($LASTEXITCODE) { throw 'vdsagent derlenemedi' }
    Write-Host 'derleniyor: vdsctl.exe (uygulama)'
    go build -trimpath -ldflags "$ld -H=windowsgui" -o (Join-Path $dist 'vdsctl.exe') ./cmd/vdsctl
    if ($LASTEXITCODE) { throw 'vdsctl derlenemedi' }
    # yalnızca testler ve sorun giderme için konsol aracı; yayınlanmaz
    Write-Host 'derleniyor: dev\vdsctl-dev.exe (test aracı, yayınlanmaz)'
    go build -trimpath -tags devcli -ldflags $ld -o (Join-Path $dist 'dev\vdsctl-dev.exe') ./cmd/vdsctl
    if ($LASTEXITCODE) { throw 'vdsctl-dev derlenemedi' }

    # eski sürümlerden kalan paketler
    foreach ($old in 'vdsagent-setup.zip', 'vdsagent-setup') {
        $p = Join-Path $dist $old
        if (Test-Path $p) { Remove-Item $p -Recurse -Force }
    }

    # SHA256SUMS.txt: "özet<iki boşluk>dosya", sha256sum ile aynı biçim (kurulum betikleri bunu okur)
    $lines = @()
    Write-Host ''
    foreach ($f in 'vdsagent.exe', 'vdsctl.exe') {
        $p = Join-Path $dist $f
        $h = (Get-FileHash $p -Algorithm SHA256).Hash.ToLower()
        $lines += "$h  $f"
        '{0,-14} {1,10:N0} bayt  sha256 {2}' -f $f, (Get-Item $p).Length, $h
    }
    [IO.File]::WriteAllText((Join-Path $dist 'SHA256SUMS.txt'), (($lines -join "`n") + "`n"), (New-Object Text.UTF8Encoding($false)))
} finally {
    foreach ($k in $saved.Keys) {
        if ($null -eq $saved[$k]) { Remove-Item "Env:$k" -ErrorAction SilentlyContinue } else { Set-Item "Env:$k" $saved[$k] }
    }
}
