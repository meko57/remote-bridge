# Projeye ait taşınabilir Go araç zincirini bu oturum için etkinleştirir.
# Sistem PATH'ine veya kayıt defterine dokunmaz.  Kullanım:  . .\scripts\env.ps1
$root = Split-Path -Parent $PSScriptRoot
$env:GOROOT    = Join-Path $root '.tools\go'
$env:GOPATH    = Join-Path $root '.tools\gopath'
$env:GOCACHE   = Join-Path $root '.tools\gocache'
$env:GOTOOLCHAIN = 'local'
$env:GOFLAGS   = '-mod=mod'
$env:PATH      = "$env:GOROOT\bin;$env:PATH"
Set-Location $root
