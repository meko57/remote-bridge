<#
  vdsctl MCP sunucusunu bir ajana tanıtır. Varsayılan olarak yalnızca ne yapılacağını YAZAR, hiçbir şeyi değiştirmez.

    .\scripts\register-agents.ps1                              Claude Code için komutu yazar
    .\scripts\register-agents.ps1 -Agent claude-desktop        Claude Desktop için JSON parçasını yazar
    .\scripts\register-agents.ps1 -Agent claude-code -Apply    'claude mcp add' komutunu çalıştırır
    .\scripts\register-agents.ps1 -InstallSkill                skill/vds-bridge klasörünü ~\.claude\skills altına kopyalar
  Diğer ajanlar (codex, gemini, cursor, vscode) için yapılandırma parçası yazılır; dosyayı siz düzenlersiniz.
#>
param(
    [ValidateSet('claude-code', 'claude-desktop', 'codex', 'gemini', 'cursor', 'vscode', 'json')]
    [string]$Agent = 'claude-code',
    [switch]$Apply,
    [switch]$InstallSkill,
    [string[]]$LocalRoot = @(),
    [string]$Exe = ''
)
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
if (-not $Exe) { $Exe = Join-Path $root 'dist\vdsctl.exe' }
if (-not (Test-Path $Exe)) { throw "vdsctl.exe bulunamadı: $Exe  (önce .\scripts\build.ps1)" }
$Exe = (Resolve-Path $Exe).Path

$cfgArgs = @()
foreach ($r in $LocalRoot) { $cfgArgs += @('--local-root', $r) }

if ($InstallSkill) {
    $src = Join-Path $root 'skill\vds-bridge'
    $dst = Join-Path $HOME '.claude\skills\vds-bridge'
    if (Test-Path $dst) {
        $ans = Read-Host "$dst zaten var, üzerine yazılsın mı? (e/H)"
        if ($ans -notmatch '^[eEyY]') { Write-Host 'skill atlandı'; $InstallSkill = $false }
    }
    if ($InstallSkill) {
        New-Item -ItemType Directory -Force (Split-Path $dst) | Out-Null
        Copy-Item $src $dst -Recurse -Force
        Write-Host "skill kopyalandı: $dst"
    }
}

if ($Apply) {
    if ($Agent -ne 'claude-code') { throw "-Apply yalnızca claude-code için var; diğer ajanlarda yapılandırma dosyasını kendiniz düzenleyin." }
    if (-not (Get-Command claude -ErrorAction SilentlyContinue)) { throw "'claude' komutu bulunamadı (Claude Code CLI kurulu değil mi?)." }
    $a = @('mcp', 'add', '--scope', 'user', 'vdsbridge')
    if ($LocalRoot.Count) { $a += @('--env', ('VDS_LOCAL_ROOTS=' + ($LocalRoot -join ';'))) }
    $a += @('--', $Exe, 'mcp')
    Write-Host ('claude ' + ($a -join ' '))
    & claude @a
    exit $LASTEXITCODE
}

& $Exe mcp-config $Agent @(if ($LocalRoot.Count) { $LocalRoot | ForEach-Object { '--local-root'; $_ } })
