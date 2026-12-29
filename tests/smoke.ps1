# VdsBridge duman testi: DERLENMIS exe'lerle (dist\) ucten uca, bu PC'de, yonetici gerekmeden.
#   .\tests\smoke.ps1              hepsi (masaustu testi dahil)
#   .\tests\smoke.ps1 -NoDesktop   masaustu (fare/klavye) testini atla
#   .\tests\smoke.ps1 -Dist dist\deneme    baska klasordeki derlemeyi sina
# Ajan 'vdsagent run' ile 127.0.0.1 uzerinde, gecici bir durum klasoruyle calisir; hicbir servis kurulmaz,
# kullanicinin gercek VdsBridge/Claude yapilandirmasina dokunulmaz. Masaustu testi yalnizca kendi
# actigi tkinter penceresini hedefler.
# Uygulamanin kendisi (pencereli vdsctl.exe) MCP ve app_smoke.py ile sinanir; komut satiri adimlari
# yalniz testler icin derlenen dev\vdsctl-dev.exe ile yurutulur.
param([switch]$NoDesktop, [switch]$KeepTemp, [string]$Dist = '')
$ErrorActionPreference = 'Stop'
$repo = Split-Path -Parent $PSScriptRoot
if (-not $Dist) { $Dist = Join-Path $repo 'dist' }
$Dist = (Resolve-Path $Dist).Path
$agentExe = Join-Path $Dist 'vdsagent.exe'
$appExe = Join-Path $Dist 'vdsctl.exe'
$ctlExe = Join-Path $Dist 'dev\vdsctl-dev.exe'
foreach ($f in $agentExe, $appExe, $ctlExe) { if (-not (Test-Path $f)) { throw "yok: $f (once .\scripts\build.ps1)" } }
$py = (Get-Command python -ErrorAction Stop).Source
[Console]::OutputEncoding = [Text.Encoding]::UTF8

$root = Join-Path $env:TEMP ("vdsbridge-smoke-" + [guid]::NewGuid().ToString('N').Substring(0, 8))
$outDir = Join-Path $repo 'tests\out'
New-Item -ItemType Directory -Force $root, "$root\agent", "$root\client", "$root\work", $outDir | Out-Null
$env:VDSBRIDGE_HOME = "$root\agent"
$env:VDSBRIDGE_CLIENT_HOME = "$root\client"
$env:VDS_AUTO_WAKE = '0'
$env:VDS_GATE = '0'   # uygulama kilidi bu testlerde kapali; kilidin kendisi asagida ayrica sinanir

$script:fails = New-Object System.Collections.Generic.List[string]
$script:passes = 0
function Check($name, [bool]$ok, $detail = '') {
    if ($ok) { $script:passes++; Write-Host "  ok   $name" }
    else { $script:fails.Add($name); Write-Host "  FAIL $name  -> $detail" -ForegroundColor Red }
}
function Run-Native([string]$exe, [string[]]$a) {
    # stdout+stderr birlikte, cikis koduyla
    $psi = New-Object Diagnostics.ProcessStartInfo
    $psi.FileName = $exe
    $psi.Arguments = ($a | ForEach-Object { if ($_ -match '[\s"]') { '"' + ($_ -replace '"', '\"') + '"' } else { $_ } }) -join ' '
    $psi.RedirectStandardOutput = $true; $psi.RedirectStandardError = $true; $psi.UseShellExecute = $false
    $psi.StandardOutputEncoding = [Text.Encoding]::UTF8; $psi.StandardErrorEncoding = [Text.Encoding]::UTF8
    $p = [Diagnostics.Process]::Start($psi)
    $so = $p.StandardOutput.ReadToEndAsync(); $se = $p.StandardError.ReadToEndAsync()
    $p.WaitForExit()
    [pscustomobject]@{ Code = $p.ExitCode; Out = $so.Result; Err = $se.Result }
}
function Ctl { Run-Native $ctlExe $args }
function Agt { Run-Native $agentExe $args }

$agentProc = $null
$exit = 1
try {
    # ---- ajani baslat
    $port = $null
    foreach ($p in (Get-Random -Count 40 -InputObject (47900..47999))) {
        try { $l = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, $p); $l.Start(); $l.Stop(); $port = $p; break } catch { }
    }
    if (-not $port) { throw 'bos port bulunamadi' }
    Write-Host "== ajan: 127.0.0.1:$port (durum klasoru $root\agent)"
    $agentProc = Start-Process -FilePath $agentExe -ArgumentList @('run', '--listen', "127.0.0.1:$port") -PassThru -WindowStyle Hidden `
        -RedirectStandardOutput "$root\agent-out.txt" -RedirectStandardError "$root\agent-err.txt"
    $up = $false
    for ($i = 0; $i -lt 50 -and -not $up; $i++) {
        Start-Sleep -Milliseconds 200
        try { $c = [Net.Sockets.TcpClient]::new('127.0.0.1', $port); $c.Close(); $up = $true } catch { }
        if ($agentProc.HasExited) { throw ("ajan cikti: " + (Get-Content "$root\agent-err.txt" -Raw)) }
    }
    Check 'ajan dinlemeye basladi' $up

    # ---- eslestirme
    Write-Host "== eslestirme"
    $r = Agt pair --host 127.0.0.1 --port $port
    $str = [regex]::Match($r.Out, 'vdsb1\.[A-Za-z0-9_\-]+').Value
    Check 'vdsagent pair dizeyi uretti' ($r.Code -eq 0 -and $str.Length -gt 40) $r.Err
    $r = Ctl pair $str --name smoke --default
    Check 'vdsctl pair basarili' ($r.Code -eq 0) ($r.Out + $r.Err)
    $r = Ctl pair $str --name smoke2
    Check 'ayni dize ikinci kez kullanilamaz (tek kullanimlik)' ($r.Code -ne 0) ($r.Out + $r.Err)
    $r = Ctl pair 'vdsb1.bozuk' --name x
    Check 'bozuk eslestirme dizesi reddedilir' ($r.Code -ne 0)
    $r = Ctl list
    Check 'vdsctl list eslesmeyi gosterir' ($r.Out -match 'smoke') $r.Out
    $r = Agt clients
    Check 'vdsagent clients istemciyi gosterir' ($r.Code -eq 0 -and $r.Out.Length -gt 40) $r.Out
    # istemci ozel anahtari: hicbir dosyada acik PEM yok; .key dosyasi DPAPI blob'u (01 00 00 00 D0 8C 9D DF ile baslar)
    $plain = @(); $dpapi = $false
    foreach ($f in (Get-ChildItem "$root\client" -Recurse -File)) {
        $b = [IO.File]::ReadAllBytes($f.FullName)
        if ([Text.Encoding]::ASCII.GetString($b) -match 'PRIVATE KEY') { $plain += $f.Name }
        if ($f.Extension -eq '.key' -and $b.Length -gt 8 -and $b[0] -eq 1 -and $b[1] -eq 0 -and $b[2] -eq 0 -and $b[3] -eq 0 -and $b[4] -eq 0xD0 -and $b[5] -eq 0x8C -and $b[6] -eq 0x9D -and $b[7] -eq 0xDF) { $dpapi = $true }
    }
    Check 'istemci ozel anahtari: duz PEM yok, .key dosyasi DPAPI blob' ($plain.Count -eq 0 -and $dpapi) ("duz=" + ($plain -join ',') + " dpapi=$dpapi")

    # ---- CLI
    Write-Host "== vdsctl komutlari"
    $r = Ctl ping
    Check 'ping' ($r.Code -eq 0) ($r.Out + $r.Err)
    $r = Ctl status
    Check 'status' ($r.Code -eq 0 -and $r.Out.Length -gt 50) ($r.Out + $r.Err)
    $tr = -join ([char]0xE7, [char]0x11F, [char]0x131, [char]0x15F, [char]0x20AC)   # cgis + euro
    $r = Ctl exec "Write-Output 'x${tr}x'; exit 3"
    Check 'exec: cikis kodu 3 ve Turkce cikti bozulmaz' ($r.Code -eq 3 -and $r.Out -match "x${tr}x") ("kod=$($r.Code) cikti=$($r.Out)")
    $r = Ctl exec --timeout 2 'Start-Sleep 20'
    Check 'exec: zaman asimi -> cikis kodu 124' ($r.Code -eq 124) ("kod=$($r.Code) $($r.Out)$($r.Err)")
    $r = Ctl exec --shell cmd 'echo %OS%'
    Check 'exec --shell cmd' ($r.Out -match 'Windows_NT') $r.Out
    $r = Ctl exec --bg 'Start-Sleep 1; "bitti"'
    Check 'exec --bg is baslatir' ($r.Code -eq 0 -and $r.Out -match '[a-z]-[0-9a-f]{6,}|job') $r.Out

    $src = "$root\work\kaynak"
    New-Item -ItemType Directory -Force "$src\alt" | Out-Null
    $bytes = New-Object byte[] (2MB + 5); (New-Object Random 42).NextBytes($bytes)
    [IO.File]::WriteAllBytes("$src\buyuk.bin", $bytes)
    [IO.File]::WriteAllText("$src\alt\not ${tr}.txt", "icerik ${tr}", [Text.UTF8Encoding]::new($false))
    $dst = "$root\work\uzak\klasor"
    $r = Ctl put $src $dst
    Check 'put (klasor)' ($r.Code -eq 0) ($r.Out + $r.Err)
    Check 'put: uzak dosya ayni SHA-256' ((Get-FileHash "$dst\buyuk.bin").Hash -eq (Get-FileHash "$src\buyuk.bin").Hash)
    $r = Ctl put $src $dst
    Check 'put: var olan dosyalar --overwrite olmadan ezilmez' ($r.Code -ne 0) ($r.Out + $r.Err)
    $r = Ctl put $src $dst --overwrite
    Check 'put --overwrite' ($r.Code -eq 0) ($r.Out + $r.Err)
    $back = "$root\work\geri"
    $r = Ctl get $dst $back
    Check 'get (klasor)' ($r.Code -eq 0 -and (Test-Path "$back\buyuk.bin")) ($r.Out + $r.Err)
    Check 'get: ayni SHA-256 ve Turkce dosya adi' (((Get-FileHash "$back\buyuk.bin").Hash -eq (Get-FileHash "$src\buyuk.bin").Hash) -and (Test-Path "$back\alt\not ${tr}.txt"))
    $r = Ctl get "$dst\buyuk.bin" "$root\work\tek.bin"
    Check 'get (tek dosya)' ($r.Code -eq 0 -and ((Get-FileHash "$root\work\tek.bin").Hash -eq (Get-FileHash "$src\buyuk.bin").Hash)) ($r.Out + $r.Err)
    $r = Ctl ls $dst
    Check 'ls' ($r.Out -match 'buyuk\.bin') $r.Out
    $r = Ctl shot -o "$root\work\kucuk.png" --max-edge 128
    $hdr = if (Test-Path "$root\work\kucuk.png") { [IO.File]::ReadAllBytes("$root\work\kucuk.png")[0..3] } else { @() }
    Check 'shot: gecerli PNG uretir (128 px kucuk resim, acilmaz)' ($r.Code -eq 0 -and $hdr[1] -eq 0x50 -and $hdr[2] -eq 0x4E -and $hdr[3] -eq 0x47) ($r.Out + $r.Err)
    Remove-Item "$root\work\kucuk.png" -ErrorAction SilentlyContinue

    # ---- denetim gunlugu
    $audit = "$root\agent\logs\audit.log"
    $lines = if (Test-Path $audit) { @(Get-Content $audit -Encoding UTF8) } else { @() }
    $okJson = $true; foreach ($l in $lines) { try { $null = $l | ConvertFrom-Json } catch { $okJson = $false } }
    Check 'denetim gunlugu: kayitlar var ve her satir gecerli JSON' ($lines.Count -ge 5 -and $okJson) "satir=$($lines.Count)"
    $cliLines = @($lines | Where-Object { $_ -match '"source":"cli"' })
    Check 'denetim gunlugu: kayitlar kaynagi (source=cli) tasir' ($cliLines.Count -ge 5) "cli satiri=$($cliLines.Count)"

    # ---- TLS olumsuz testler
    Write-Host "== TLS olumsuz testler"
    & $py -I -X utf8 (Join-Path $PSScriptRoot 'tls_negative.py') 127.0.0.1 $port
    Check 'sertifikasiz / TLS1.2 / duz HTTP reddedilir' ($LASTEXITCODE -eq 0)

    # ---- MCP uyumlulugu
    Write-Host "== MCP uyumlulugu (bagimsiz stdlib istemcisi, pencereli vdsctl.exe ile)"
    & $py -I -X utf8 (Join-Path $PSScriptRoot 'mcp_conformance.py') $appExe "$root\work\mcp"
    Check 'mcp_conformance.py' ($LASTEXITCODE -eq 0)

    # ---- durdurma anahtari (VDS tarafindan: vdsagent pause / resume)
    Write-Host "== durdurma anahtari"
    $r = Agt pause --reason "duman testi"
    Check 'vdsagent pause' ($r.Code -eq 0) ($r.Out + $r.Err)
    Start-Sleep -Milliseconds 1500
    $r = Ctl exec 'Write-Output x'
    Check 'duraklatilmisken exec reddedilir' ($r.Code -ne 0) ($r.Out + $r.Err)
    $r = Ctl ping
    Check 'duraklatilmisken ping calisir' ($r.Code -eq 0) ($r.Out + $r.Err)
    $r = Ctl status
    Check 'duraklatilmisken status DURDURULDU gosterir' ($r.Code -eq 0 -and $r.Out -match 'DURDURULDU') ($r.Out + $r.Err)
    $r = Agt resume
    Check 'vdsagent resume' ($r.Code -eq 0) ($r.Out + $r.Err)
    Start-Sleep -Milliseconds 1500
    $r = Ctl exec 'Write-Output y'
    Check 'devam ettikten sonra exec calisir' ($r.Code -eq 0 -and $r.Out -match 'y') ($r.Out + $r.Err)

    # ---- uygulama kilidi: VdsBridge uygulamasi kapaliyken VDS'e hicbir sey gitmez, aciksa gider
    Write-Host "== uygulama kilidi"
    $env:VDS_GATE = ''
    $r = Ctl ping
    Check 'kilit acik, uygulama kapali: ping reddedilir' ($r.Code -ne 0 -and (($r.Out + $r.Err) -match 'kapal')) ($r.Out + $r.Err)
    $r = Ctl exec 'Write-Output z'
    Check 'kilit acik, uygulama kapali: exec reddedilir' ($r.Code -ne 0 -and $r.Out -notmatch 'z') ($r.Out + $r.Err)
    $env:VDSBRIDGE_URL_FILE = "$root\app-url.txt"   # uygulama pencere acmaz, adresini buraya yazar
    $appProc = Start-Process -FilePath $appExe -PassThru
    Remove-Item Env:VDSBRIDGE_URL_FILE
    $open = $false
    for ($i = 0; $i -lt 50 -and -not $open; $i++) {
        Start-Sleep -Milliseconds 200
        $open = ((Ctl ping).Code -eq 0)
    }
    Check 'uygulama acikken ping calisir' $open
    $appProc.Kill(); $appProc.WaitForExit()
    Start-Sleep -Milliseconds 300
    $r = Ctl ping
    Check 'uygulama kapaninca kilit yeniden kapanir' ($r.Code -ne 0) ($r.Out + $r.Err)
    $env:VDS_GATE = '0'

    # ---- canli izleme penceresinin sunucusu (pencere acilmaz, ekran goruntusu istenmez)
    Write-Host "== vdsctl view (yerel sunucu, Durdur dugmesi)"
    & $py -I -X utf8 (Join-Path $PSScriptRoot 'viewer_smoke.py') $ctlExe
    Check 'viewer_smoke.py' ($LASTEXITCODE -eq 0)

    # ---- masaustu
    if ($NoDesktop) { Write-Host "== masaustu testi atlandi (-NoDesktop)" }
    else {
        Write-Host "== masaustu testi (yalnizca kendi tkinter penceresi)"
        & $py -I -X utf8 (Join-Path $PSScriptRoot 'desktop_window_test.py') $ctlExe $outDir
        $dc = $LASTEXITCODE
        if ($dc -eq 3) { Write-Host '  atlandi: test penceresi on plana alinamadi' -ForegroundColor Yellow }
        else { Check 'desktop_window_test.py' ($dc -eq 0) "cikis=$dc" }
    }

    # ---- iptal
    Write-Host "== iptal (revoke)"
    $r = Agt clients
    $name = ($r.Out -split "`r?`n" | Where-Object { $_.Trim() -and $_ -notmatch '^AD\s' } | Select-Object -First 1) -split '\s+' | Select-Object -First 1
    $r = Agt revoke $name
    Check "vdsagent revoke $name" ($r.Code -eq 0) ($r.Out + $r.Err)
    $r = Ctl ping
    Check 'iptal sonrasi istemci baglanamaz' ($r.Code -ne 0) ($r.Out + $r.Err)

    # ---- uygulamanin kurulum/ayar sayfasi: eslestirme, kurulum, kurulu kopyaya gecis
    Write-Host "== uygulama (kurulum penceresinin sunucusu, pencere acilmaz)"
    $r = Agt pair --host 127.0.0.1 --port $port
    $appCode = [regex]::Match($r.Out, 'vdsb1\.[A-Za-z0-9_\-]+').Value
    & $py -I -X utf8 (Join-Path $PSScriptRoot 'app_smoke.py') $appExe $appCode
    Check 'app_smoke.py' ($LASTEXITCODE -eq 0)
}
catch {
    Write-Host "HATA: $_" -ForegroundColor Red
    Write-Host $_.InvocationInfo.PositionMessage -ForegroundColor Red
    $script:fails.Add("betik hatasi: $_")
}
finally {
    if ($agentProc -and -not $agentProc.HasExited) { Stop-Process -Id $agentProc.Id -Force -ErrorAction SilentlyContinue }
    Start-Sleep -Milliseconds 300
    if ($script:fails.Count -gt 0 -and (Test-Path "$root\agent-err.txt")) { Write-Host "-- ajan stderr (son satirlar):"; Get-Content "$root\agent-err.txt" -Tail 15 -Encoding UTF8 }
    if (-not $KeepTemp) { Remove-Item $root -Recurse -Force -ErrorAction SilentlyContinue }
    else { Write-Host "gecici klasor korundu: $root" }
}
Write-Host ""
Write-Host "== tek komut betikleri (tests\oneliner.ps1)"
& powershell.exe -NoProfile -ExecutionPolicy Bypass -File (Join-Path $PSScriptRoot 'oneliner.ps1') -Dist $Dist
if ($LASTEXITCODE -ne 0) { $script:fails.Add("oneliner.ps1") }
Write-Host ""
Write-Host ("SMOKE: {0} gecti, {1} basarisiz" -f $script:passes, $script:fails.Count)
if ($script:fails.Count) { $script:fails | ForEach-Object { Write-Host "  - $_" -ForegroundColor Red }; exit 1 }
exit 0
