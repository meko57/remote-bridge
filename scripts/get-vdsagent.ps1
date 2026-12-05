# VdsBridge: VDS (ajan) tek komutla kurulum.      ASCII-only on purpose (see docs/KURULUM.md).
#
#   PowerShell:  irm https://raw.githubusercontent.com/meko57/remote-bridge/main/scripts/get-vdsagent.ps1 | iex
#   Belirli surum:  $env:VDSBRIDGE_VERSION = 'v0.2.0'; irm <ayni adres> | iex
#
# Ne yapar: vdsagent.exe'yi GitHub surumunden gecici bir klasore indirir, SHA256SUMS.txt ile
# dogrular, kurulum sihirbazini baslatir (yonetici onayi ister), isi bitince gecici klasoru siler.
# Servisi, guvenlik duvari kuralini ve eslestirme dizesini sihirbaz uretir; bu betik baska bir sey yapmaz.
# Her sey bu fonksiyonun icinde: indirme yarida kesilirse betik hic calismaz.

function Install-VdsBridgeAgent {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue'
    $repo = 'meko57/remote-bridge'
    $ver = $env:VDSBRIDGE_VERSION
    if ($ver) { $base = "https://github.com/$repo/releases/download/$ver" }
    else { $base = "https://github.com/$repo/releases/latest/download" }
    try { [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12 } catch { }

    $tmp = Join-Path ([IO.Path]::GetTempPath()) ('vdsbridge-' + [guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $tmp | Out-Null
    try {
        $exe = Join-Path $tmp 'vdsagent.exe'
        Write-Host '[1/3] vdsagent.exe indiriliyor...'
        Invoke-WebRequest -Uri "$base/vdsagent.exe" -OutFile $exe -UseBasicParsing

        Write-Host '[2/3] SHA-256 dogrulaniyor...'
        $r = Invoke-WebRequest -Uri "$base/SHA256SUMS.txt" -UseBasicParsing
        $text = $r.Content
        if ($text -is [byte[]]) { $text = [Text.Encoding]::UTF8.GetString($text) }
        $want = $null
        foreach ($line in ($text -split "`n")) {
            if ($line.Trim() -match '^([0-9a-fA-F]{64})\s+\*?vdsagent\.exe$') { $want = $Matches[1].ToLower(); break }
        }
        $got = (Get-FileHash -Path $exe -Algorithm SHA256).Hash.ToLower()
        if (-not $want) { throw 'SHA256SUMS.txt icinde vdsagent.exe satiri yok; kurulum durduruldu.' }
        if ($want -ne $got) { throw "SHA-256 UYUSMUYOR (beklenen $want, indirilen $got); dosya calistirilmadi." }
        Write-Host "      dogrulandi: $got"

        Write-Host '[3/3] Kurulum sihirbazi basliyor...'
        $id = [Security.Principal.WindowsIdentity]::GetCurrent()
        $admin = ([Security.Principal.WindowsPrincipal]$id).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
        if ($admin) {
            & $exe setup
        } else {
            Write-Host '      Windows yonetici onayi (UAC) isteyecek; sihirbaz yeni bir pencerede acilir.'
            Start-Process -FilePath $exe -ArgumentList 'setup' -Verb RunAs -Wait
        }
    }
    finally {
        Remove-Item -Path $tmp -Recurse -Force -ErrorAction SilentlyContinue
    }
}

Install-VdsBridgeAgent
