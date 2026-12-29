# Tests the one-command install scripts (scripts\get-vdsagent.ps1, get-vdsctl.ps1) against a
# local web server that imitates the GitHub release downloads. ASCII-only on purpose.
# The scripts are patched in a temp copy so that nothing is installed and no UAC prompt appears:
# the final "setup" step is replaced by "version". Run after .\scripts\build.ps1.
param([string]$Dist = (Join-Path $PSScriptRoot '..\dist'))
$ErrorActionPreference = 'Stop'
$pass = 0; $fail = 0
function Check($ok, $name, $detail = '') {
    if ($ok) { $script:pass++; Write-Host "[PASS] $name" } else { $script:fail++; Write-Host "[FAIL] $name $detail" }
}

$Dist = (Resolve-Path $Dist).Path
$root = Join-Path $env:TEMP ('vb-oneliner-' + [guid]::NewGuid().ToString('N'))
$web = Join-Path $root 'web\releases\latest\download'
New-Item -ItemType Directory -Force $web | Out-Null
foreach ($f in 'vdsagent.exe', 'vdsctl.exe', 'SHA256SUMS.txt') { Copy-Item (Join-Path $Dist $f) $web }
$port = 20000 + (Get-Random -Maximum 2000)
$srv = Start-Process python -ArgumentList '-I', '-X', 'utf8', '-m', 'http.server', "$port", '--bind', '127.0.0.1', '--directory', (Join-Path $root 'web') -PassThru -WindowStyle Hidden
try {
    $up = $false
    for ($i = 0; $i -lt 40 -and -not $up; $i++) {
        try { Invoke-WebRequest "http://127.0.0.1:$port/releases/latest/download/SHA256SUMS.txt" -UseBasicParsing | Out-Null; $up = $true } catch { Start-Sleep -Milliseconds 250 }
    }
    Check $up 'local release server is up'

    function Patched($name, $exeName) {
        $src = Get-Content -Raw (Join-Path $PSScriptRoot "..\scripts\$name")
        $src = $src.Replace('https://github.com/$repo/releases/latest/download', "http://127.0.0.1:$port/releases/latest/download")
        $src = $src.Replace("Start-Process -FilePath `$exe -ArgumentList 'setup' -Verb RunAs -Wait", '& $exe version')
        $src = $src.Replace('& $exe setup', '& $exe version')
        # the PC program is a windowed one: piping its output makes PowerShell wait for it
        $src = $src.Replace("`$p = Start-Process -FilePath `$exe -ArgumentList 'setup' -PassThru", '& $exe version | ForEach-Object { Write-Host $_ }')
        $src = $src.Replace('$p.WaitForExit()', '')
        $p = Join-Path $root $name
        Set-Content -Path $p -Value $src -Encoding Ascii
        return $p
    }
    function RunIex($path) {
        # exactly how users run it: the script text goes through Invoke-Expression
        $cmd = "iex (Get-Content -Raw '$path')"
        $ErrorActionPreference = 'Continue'   # a refused install writes to stderr on purpose
        $out = & powershell.exe -NoProfile -ExecutionPolicy Bypass -Command $cmd 2>&1 | Out-String
        return @{ Out = $out; Code = $LASTEXITCODE }
    }
    function TempLeft() { @(Get-ChildItem $env:TEMP -Directory -Filter 'vdsbridge-*' -ErrorAction SilentlyContinue).Count }

    foreach ($t in @(@('get-vdsagent.ps1', 'vdsagent'), @('get-vdsctl.ps1', 'vdsctl'))) {
        $name = $t[0]; $prog = $t[1]
        $before = TempLeft
        $r = RunIex (Patched $name "$prog.exe")
        Check ($r.Out -match 'dogrulandi: [0-9a-f]{64}') "$name downloads and verifies SHA-256" $r.Out
        Check ($r.Out -match "$prog 0\.\d+\.\d+") "$name runs the downloaded program" $r.Out
        Check ((TempLeft) -eq $before) "$name removes its temp folder"
    }

    # a tampered SUMS file (wrong hash) must stop the install before anything runs
    $sumsPath = Join-Path $web 'SHA256SUMS.txt'
    $good = Get-Content -Raw $sumsPath
    $bad = ($good -split "`n" | ForEach-Object { if ($_ -match 'vdsagent\.exe') { ('0' * 64) + '  vdsagent.exe' } else { $_ } }) -join "`n"
    [IO.File]::WriteAllText($sumsPath, $bad)
    $before = TempLeft
    $r = RunIex (Patched 'get-vdsagent.ps1' 'vdsagent.exe')
    Check ($r.Out -match 'UYUSMUYOR') 'a wrong SHA-256 is refused' $r.Out
    Check (-not ($r.Out -match 'vdsagent 0\.')) 'a refused file is never executed' $r.Out
    Check ((TempLeft) -eq $before) 'the refused download is deleted'

    # a SUMS file without the entry is refused as well
    [IO.File]::WriteAllText($sumsPath, ('0' * 64) + "  other.exe`n")
    $r = RunIex (Patched 'get-vdsagent.ps1' 'vdsagent.exe')
    Check ($r.Out -match 'satiri yok') 'a SUMS file without the entry is refused' $r.Out
    [IO.File]::WriteAllText($sumsPath, $good)

    # truncated script text (download cut off) must not execute anything
    $full = Get-Content -Raw (Patched 'get-vdsagent.ps1' 'vdsagent.exe')
    $cut = $full.Substring(0, [int]($full.Length * 0.8))
    $cutPath = Join-Path $root 'cut.ps1'
    Set-Content -Path $cutPath -Value $cut -Encoding Ascii
    $before = TempLeft
    $r = RunIex $cutPath
    Check (-not ($r.Out -match 'indiriliyor') -and (TempLeft) -eq $before) 'a truncated script does nothing'
}
finally {
    if ($srv -and -not $srv.HasExited) { Stop-Process -Id $srv.Id -Force -ErrorAction SilentlyContinue }
    Remove-Item $root -Recurse -Force -ErrorAction SilentlyContinue
}
Write-Host ''
Write-Host "ONELINER $pass passed, $fail failed"
exit ([int]($fail -gt 0))
