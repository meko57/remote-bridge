# VdsBridge: PC uygulamasi tek komutla kurulum.      ASCII-only on purpose (see docs/KURULUM.md).
#
#   PowerShell:  irm https://raw.githubusercontent.com/meko57/remote-bridge/main/scripts/get-vdsctl.ps1 | iex
#   Belirli surum:  $env:VDSBRIDGE_VERSION = 'v0.3.0'; irm <ayni adres> | iex
#
# Ne yapar: vdsctl.exe'yi GitHub surumunden gecici bir klasore indirir, SHA256SUMS.txt ile dogrular,
# grafik kurulum penceresini acar (yonetici gerekmez; sizin kullanici klasorunuze kurar) ve pencere
# kapaninca gecici klasoru siler. Kurma, eslestirme, Claude'a baglama adimlarinin hepsi o penceredeki
# dugmelerdir; bu betik hicbirini kendisi yapmaz.
# Her sey bu fonksiyonun icinde: indirme yarida kesilirse betik hic calismaz.

function Install-VdsBridgeCtl {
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
        $exe = Join-Path $tmp 'vdsctl.exe'
        Write-Host '[1/3] vdsctl.exe indiriliyor...'
        Invoke-WebRequest -Uri "$base/vdsctl.exe" -OutFile $exe -UseBasicParsing

        Write-Host '[2/3] SHA-256 dogrulaniyor...'
        $r = Invoke-WebRequest -Uri "$base/SHA256SUMS.txt" -UseBasicParsing
        $text = $r.Content
        if ($text -is [byte[]]) { $text = [Text.Encoding]::UTF8.GetString($text) }
        $want = $null
        foreach ($line in ($text -split "`n")) {
            if ($line.Trim() -match '^([0-9a-fA-F]{64})\s+\*?vdsctl\.exe$') { $want = $Matches[1].ToLower(); break }
        }
        $got = (Get-FileHash -Path $exe -Algorithm SHA256).Hash.ToLower()
        if (-not $want) { throw 'SHA256SUMS.txt icinde vdsctl.exe satiri yok; kurulum durduruldu.' }
        if ($want -ne $got) { throw "SHA-256 UYUSMUYOR (beklenen $want, indirilen $got); dosya calistirilmadi." }
        Write-Host "      dogrulandi: $got"

        Write-Host '[3/3] Kurulum penceresi aciliyor; kurulumu orada tamamlayin.'
        Write-Host '      (Pencereyi kapattiginizda ya da "Uygulamayi ac" dediginizde bu komut biter.)'
        $id = [Security.Principal.WindowsIdentity]::GetCurrent()
        if (([Security.Principal.WindowsPrincipal]$id).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
            Write-Host '      Not: PowerShell yonetici olarak acik. VdsBridge yonetici istemez; sorun yasarsaniz normal PowerShell kullanin.'
        }
        $p = Start-Process -FilePath $exe -ArgumentList 'setup' -PassThru
        $p.WaitForExit()
    }
    finally {
        Remove-Item -Path $tmp -Recurse -Force -ErrorAction SilentlyContinue
    }
}

Install-VdsBridgeCtl
