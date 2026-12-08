#Requires -Version 5.1
[CmdletBinding()]
param(
    [ValidateSet('all', 'antigravity', 'claude', 'codex')]
    [string]$Target = 'all',

    [string]$BinPath = '',

    [switch]$Hardened,

    [switch]$EnableHooks,

    [ValidateSet('cmd', 'powershell')]
    [string]$ClaudeHookShell = 'cmd',

    [switch]$SkipBuild,

    [switch]$SkipPath
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

function Test-IsAdministrator {
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = New-Object Security.Principal.WindowsPrincipal($identity)
    return $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

function Write-Utf8NoBom {
    param(
        [Parameter(Mandatory = $true)][string]$Path,
        [Parameter(Mandatory = $true)][string]$Content
    )
    $parent = Split-Path -Parent $Path
    if (-not [string]::IsNullOrWhiteSpace($parent) -and -not (Test-Path -LiteralPath $parent)) {
        New-Item -ItemType Directory -Path $parent -Force | Out-Null
    }
    $utf8NoBom = New-Object System.Text.UTF8Encoding($false)
    [System.IO.File]::WriteAllText($Path, $Content, $utf8NoBom)
}

function Escape-JsonString {
    param([Parameter(Mandatory = $true)][string]$Value)
    $sb = New-Object System.Text.StringBuilder
    foreach ($ch in $Value.ToCharArray()) {
        switch ([int][char]$ch) {
            0x22 { [void]$sb.Append('\"') }
            0x5C { [void]$sb.Append('\\') }
            0x08 { [void]$sb.Append('\b') }
            0x0C { [void]$sb.Append('\f') }
            0x0A { [void]$sb.Append('\n') }
            0x0D { [void]$sb.Append('\r') }
            0x09 { [void]$sb.Append('\t') }
            default {
                $code = [int][char]$ch
                if ($code -lt 0x20) {
                    [void]$sb.AppendFormat('\u{0:x4}', $code)
                } else {
                    [void]$sb.Append($ch)
                }
            }
        }
    }
    return $sb.ToString()
}

function Copy-FileToPath {
    param(
        [Parameter(Mandatory = $true)][string]$Source,
        [Parameter(Mandatory = $true)][string]$Destination
    )
    if (-not (Test-Path -LiteralPath $Source -PathType Leaf)) {
        throw "Required source file not found: $Source"
    }
    $destParent = Split-Path -Parent $Destination
    if (-not (Test-Path -LiteralPath $destParent)) {
        New-Item -ItemType Directory -Path $destParent -Force | Out-Null
    }
    Copy-Item -LiteralPath $Source -Destination $Destination -Force
}

function Sync-OwnedDirectory {
    param(
        [Parameter(Mandatory = $true)][string]$SourceDir,
        [Parameter(Mandatory = $true)][string]$DestDir
    )
    if (-not (Test-Path -LiteralPath $SourceDir -PathType Container)) {
        throw "Required source directory not found: $SourceDir"
    }
    if (Test-Path -LiteralPath $DestDir) {
        Remove-Item -LiteralPath $DestDir -Recurse -Force
    }
    $parent = Split-Path -Parent $DestDir
    if (-not (Test-Path -LiteralPath $parent)) {
        New-Item -ItemType Directory -Path $parent -Force | Out-Null
    }
    Copy-Item -LiteralPath $SourceDir -Destination $DestDir -Recurse -Force
}

function Merge-PathEntries {
    param(
        [AllowEmptyString()][AllowNull()][string]$RawPath,
        [Parameter(Mandatory = $true)][string]$Directory
    )
    $normalizedTarget = $Directory.Trim().TrimEnd('\')
    $expandedTarget = [Environment]::ExpandEnvironmentVariables($normalizedTarget).TrimEnd('\')
    $entries = @()
    if (-not [string]::IsNullOrWhiteSpace($RawPath)) {
        $entries = @($RawPath -split ';' | Where-Object { -not [string]::IsNullOrWhiteSpace($_) })
    }

    $exists = $false
    foreach ($entry in $entries) {
        $trimmed = $entry.Trim().TrimEnd('\')
        $expanded = [Environment]::ExpandEnvironmentVariables($trimmed).TrimEnd('\')
        if (
            $trimmed.Equals($normalizedTarget, [System.StringComparison]::OrdinalIgnoreCase) -or
            $expanded.Equals($expandedTarget, [System.StringComparison]::OrdinalIgnoreCase)
        ) {
            $exists = $true
            break
        }
    }

    if ($exists) {
        return [PSCustomObject]@{
            Changed = $false
            Value   = [string]$RawPath
        }
    }

    $newPath = if ($entries.Count -gt 0) { (@($entries) + @($normalizedTarget)) -join ';' } else { $normalizedTarget }
    return [PSCustomObject]@{
        Changed = $true
        Value   = $newPath
    }
}

function Publish-EnvironmentChange {
    try {
        if (-not ('TgAgentNativeMethods' -as [type])) {
            Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
public static class TgAgentNativeMethods {
    [DllImport("user32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
    public static extern IntPtr SendMessageTimeout(
        IntPtr hWnd, uint Msg, UIntPtr wParam, string lParam,
        uint fuFlags, uint uTimeout, out UIntPtr lpdwResult);
}
"@ -ErrorAction Stop
        }
        $result = [UIntPtr]::Zero
        [void][TgAgentNativeMethods]::SendMessageTimeout(
            [IntPtr]0xffff, 0x001A, [UIntPtr]::Zero, 'Environment', 0x0002, 2000, [ref]$result
        )
    } catch {
        # Best-effort broadcast; registry update still persists for new shells.
    }
}

function Add-DirectoryToPath {
    param(
        [Parameter(Mandatory = $true)][string]$Directory,
        [Parameter(Mandatory = $true)][System.EnvironmentVariableTarget]$Scope
    )
    $normalizedTarget = $Directory.Trim().TrimEnd('\')
    if ($Scope -eq [System.EnvironmentVariableTarget]::Machine) {
        $baseKey = [Microsoft.Win32.Registry]::LocalMachine
        $subKeyPath = 'SYSTEM\CurrentControlSet\Control\Session Manager\Environment'
    } else {
        $baseKey = [Microsoft.Win32.Registry]::CurrentUser
        $subKeyPath = 'Environment'
    }

    $envKey = $baseKey.OpenSubKey($subKeyPath, $true)
    if ($null -eq $envKey) {
        throw "Failed to open registry key '$subKeyPath' for $Scope PATH update."
    }
    try {
        $rawCurrent = [string]$envKey.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
        $merged = Merge-PathEntries -RawPath $rawCurrent -Directory $normalizedTarget
        if ($merged.Changed) {
            $envKey.SetValue('Path', $merged.Value, [Microsoft.Win32.RegistryValueKind]::ExpandString)
            Publish-EnvironmentChange
            Write-Host "[PATH] Added '$normalizedTarget' to $Scope PATH (preserved REG_EXPAND_SZ)."
        } else {
            Write-Host "[PATH] Already present in $Scope PATH: $normalizedTarget"
        }
    } finally {
        $envKey.Dispose()
    }

    $procEntries = @()
    if (-not [string]::IsNullOrWhiteSpace($env:PATH)) {
        $procEntries = @($env:PATH -split ';' | Where-Object { -not [string]::IsNullOrWhiteSpace($_) })
    }
    $inProc = $false
    foreach ($entry in $procEntries) {
        if ($entry.Trim().TrimEnd('\').Equals($normalizedTarget, [System.StringComparison]::OrdinalIgnoreCase)) {
            $inProc = $true
            break
        }
    }
    if (-not $inProc) {
        $env:PATH = if ($procEntries.Count -gt 0) { "$normalizedTarget;$env:PATH" } else { $normalizedTarget }
    }
}

function Sync-CommonPluginAssets {
    param(
        [Parameter(Mandatory = $true)][string]$RepoRoot,
        [Parameter(Mandatory = $true)][string]$PluginRoot
    )
    $skillNames = @('tg-cli', 'tg-write', 'tg-chat-rules')
    foreach ($skill in $skillNames) {
        Sync-OwnedDirectory -SourceDir (Join-Path $RepoRoot "skills\$skill") -DestDir (Join-Path $PluginRoot "skills\$skill")
    }
    Copy-FileToPath -Source (Join-Path $RepoRoot 'assets\logo.svg') -Destination (Join-Path $PluginRoot 'assets\logo.svg')
    Copy-FileToPath -Source (Join-Path $RepoRoot 'README.md') -Destination (Join-Path $PluginRoot 'README.md')
}

function Build-AgyHooksJson {
    param([Parameter(Mandatory = $true)][string]$ResolvedBin)
    $cmdRaw = "`"$ResolvedBin`" hook pre-tool-use"
    $cmdJson = Escape-JsonString -Value $cmdRaw
    return @"
{
  "tg-advisory-ux-guard": {
    "enabled": true,
    "PreToolUse": [
      {
        "matcher": "run_command|read_file|view_file|write_file|edit_file",
        "hooks": [
          {
            "type": "command",
            "command": "$cmdJson",
            "timeout": 5
          }
        ]
      }
    ]
  }
}
"@
}

function Build-ClaudeHooksJson {
    param(
        [Parameter(Mandatory = $true)][string]$ResolvedBin,
        [Parameter(Mandatory = $true)][string]$ShellMode
    )
    if ($ShellMode -eq 'powershell') {
        $cmdRaw = "& `"$ResolvedBin`" hook pre-tool-use"
    } else {
        $cmdRaw = "`"$ResolvedBin`" hook pre-tool-use"
    }
    $cmdJson = Escape-JsonString -Value $cmdRaw
    return @"
{
  "description": "Advisory UX guardrail warning against accidental agent edits to write-policy.json or session.dpapi (returns hookSpecificOutput.permissionDecisionReason on deny)",
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash|PowerShell|Write|Edit|MultiEdit|Read",
        "hooks": [
          {
            "type": "command",
            "command": "$cmdJson",
            "timeout": 5
          }
        ]
      }
    ]
  }
}
"@
}

function Build-CodexHooksSnippetJson {
    param([Parameter(Mandatory = $true)][string]$ResolvedBin)
    $cmdRaw = "`"$ResolvedBin`" hook pre-tool-use"
    $cmdJson = Escape-JsonString -Value $cmdRaw
    return @"
{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": ".*",
        "hooks": [
          {
            "type": "command",
            "command": "$cmdJson",
            "timeout": 5
          }
        ]
      }
    ]
  }
}
"@
}

# --- 1. Resolve Paths & Elevation Check ---
$repoRoot = Split-Path -Parent $PSScriptRoot
if ([string]::IsNullOrWhiteSpace($BinPath)) {
    if ($Hardened) {
        $BinPath = Join-Path $env:ProgramFiles 'tg-agent-cli\tg.exe'
    } else {
        $BinPath = Join-Path $env:LOCALAPPDATA 'tg-agent-cli\bin\tg.exe'
    }
}

$resolvedBin = [System.IO.Path]::GetFullPath($BinPath)
if ((Test-Path -LiteralPath $resolvedBin -PathType Container) -or (-not $resolvedBin.EndsWith('.exe', [System.StringComparison]::OrdinalIgnoreCase))) {
    $resolvedBin = Join-Path $resolvedBin 'tg.exe'
}
$binDir = Split-Path -Parent $resolvedBin

$programFilesRoots = @(@($env:ProgramFiles, $env:ProgramW6432) | Where-Object { -not [string]::IsNullOrWhiteSpace($_) })
$requiresAdmin = $Hardened.IsPresent
foreach ($pf in $programFilesRoots) {
    $pfNorm = $pf.TrimEnd('\') + '\'
    if ($resolvedBin.StartsWith($pfNorm, [System.StringComparison]::OrdinalIgnoreCase)) {
        $requiresAdmin = $true
    }
}

if ($requiresAdmin -and -not (Test-IsAdministrator)) {
    throw "Installing to '$resolvedBin' (-Hardened / Program Files) requires an elevated PowerShell console (Run as Administrator). Alternatively, omit -Hardened to install into '$env:LOCALAPPDATA\tg-agent-cli\bin\tg.exe'."
}

# --- 2. Build or Locate dist\tg.exe & Install Binary ---
$distBin = Join-Path $repoRoot 'dist\tg.exe'
$goModPath = Join-Path $repoRoot 'go.mod'
$cmdMainDir = Join-Path $repoRoot 'cmd\tg'

if (-not $SkipBuild) {
    if ((Test-Path -LiteralPath $goModPath -PathType Leaf) -and (Test-Path -LiteralPath $cmdMainDir -PathType Container)) {
        $goCmd = Get-Command go -ErrorAction SilentlyContinue
        if ($null -ne $goCmd) {
            Write-Host "[BUILD] Building static dist\tg.exe (CGO_ENABLED=0, GOTOOLCHAIN=auto)..."
            $distDir = Split-Path -Parent $distBin
            if (-not (Test-Path -LiteralPath $distDir)) {
                New-Item -ItemType Directory -Path $distDir -Force | Out-Null
            }
            $prevCgo = $env:CGO_ENABLED
            $prevToolchain = $env:GOTOOLCHAIN
            try {
                $env:CGO_ENABLED = '0'
                $env:GOTOOLCHAIN = 'auto'
                Push-Location -LiteralPath $repoRoot
                try {
                    & go build -trimpath -ldflags "-s -w" -o $distBin ./cmd/tg
                    if ($LASTEXITCODE -ne 0) {
                        throw "go build failed with exit code $LASTEXITCODE"
                    }
                } finally {
                    Pop-Location
                }
            } finally {
                $env:CGO_ENABLED = $prevCgo
                $env:GOTOOLCHAIN = $prevToolchain
            }
        } elseif (Test-Path -LiteralPath $distBin -PathType Leaf) {
            Write-Warning "Go toolchain not found on PATH; using existing prebuilt binary at '$distBin'."
        } else {
            throw "Go toolchain not found on PATH and prebuilt '$distBin' does not exist. Install Go 1.24+ or build dist\tg.exe first."
        }
    } elseif (-not (Test-Path -LiteralPath $distBin -PathType Leaf)) {
        throw "Neither Go source ($goModPath) nor prebuilt binary ($distBin) was found."
    }
}

if (Test-Path -LiteralPath $distBin -PathType Leaf) {
    $resolvedDist = [System.IO.Path]::GetFullPath($distBin)
    if (-not $resolvedDist.Equals($resolvedBin, [System.StringComparison]::OrdinalIgnoreCase)) {
        Copy-FileToPath -Source $resolvedDist -Destination $resolvedBin
        Write-Host "[BIN] Installed tg.exe -> $resolvedBin"
    } else {
        Write-Host "[BIN] Binary already at target path: $resolvedBin"
    }
} elseif ($SkipBuild -and (Test-Path -LiteralPath $resolvedBin -PathType Leaf)) {
    Write-Host "[BIN] Reusing existing binary at $resolvedBin (-SkipBuild)."
} else {
    throw "Binary '$distBin' not found. Build dist\tg.exe or re-run without -SkipBuild."
}

if (-not $SkipPath) {
    $pathScope = if ($requiresAdmin) { [System.EnvironmentVariableTarget]::Machine } else { [System.EnvironmentVariableTarget]::User }
    Add-DirectoryToPath -Directory $binDir -Scope $pathScope
}

# --- 3. Preserve Upgrade-Safe Personal chat-rules.md ---
$userDataDir = Join-Path $env:LOCALAPPDATA 'tg-agent-cli'
if (-not (Test-Path -LiteralPath $userDataDir)) {
    New-Item -ItemType Directory -Path $userDataDir -Force | Out-Null
}
$personalChatRules = Join-Path $userDataDir 'chat-rules.md'
if (Test-Path -LiteralPath $personalChatRules -PathType Leaf) {
    Write-Host "[DATA] Preserved existing personal rules untouched: $personalChatRules"
} else {
    Write-Host "[DATA] Optional personal override path ready (not overwritten on updates): $personalChatRules"
}

# --- 4. Install Multi-Agent Plugin Bundles ---
if ($Target -eq 'all' -or $Target -eq 'antigravity') {
    $agyPluginDir = Join-Path $env:USERPROFILE '.gemini\config\plugins\tg-agent-cli'
    Copy-FileToPath -Source (Join-Path $repoRoot '.antigravity-plugin\plugin.json') -Destination (Join-Path $agyPluginDir '.antigravity-plugin\plugin.json')
    Sync-CommonPluginAssets -RepoRoot $repoRoot -PluginRoot $agyPluginDir
    Write-Host "[AGY] Installed Antigravity plugin -> $agyPluginDir"

    if ($EnableHooks) {
        $agyHooksPath = Join-Path $agyPluginDir 'hooks.json'
        $agyHooksJson = Build-AgyHooksJson -ResolvedBin $resolvedBin
        Write-Utf8NoBom -Path $agyHooksPath -Content $agyHooksJson
        Write-Host "[AGY] Generated advisory UX hook -> $agyHooksPath"
    }
}

if ($Target -eq 'all' -or $Target -eq 'claude') {
    $claudePluginDir = Join-Path $env:USERPROFILE '.claude\plugins\tg-agent-cli'
    Copy-FileToPath -Source (Join-Path $repoRoot '.claude-plugin\plugin.json') -Destination (Join-Path $claudePluginDir '.claude-plugin\plugin.json')
    Sync-CommonPluginAssets -RepoRoot $repoRoot -PluginRoot $claudePluginDir
    Write-Host "[CLAUDE] Staged Claude Code plugin bundle -> $claudePluginDir"
    Write-Host "         Load with: claude --plugin-dir `"$claudePluginDir`""

    if ($EnableHooks) {
        $claudeHooksPath = Join-Path $claudePluginDir 'hooks\hooks.json'
        $claudeHooksJson = Build-ClaudeHooksJson -ResolvedBin $resolvedBin -ShellMode $ClaudeHookShell
        Write-Utf8NoBom -Path $claudeHooksPath -Content $claudeHooksJson
        Write-Host "[CLAUDE] Generated advisory UX hook ($ClaudeHookShell) -> $claudeHooksPath"
    }
}

if ($Target -eq 'all' -or $Target -eq 'codex') {
    $codexPluginDir = Join-Path $env:USERPROFILE '.codex\plugins\local\tg-agent-cli'
    Copy-FileToPath -Source (Join-Path $repoRoot '.codex-plugin\plugin.json') -Destination (Join-Path $codexPluginDir '.codex-plugin\plugin.json')
    Sync-CommonPluginAssets -RepoRoot $repoRoot -PluginRoot $codexPluginDir

    $codexSkillsRoot = Join-Path $env:USERPROFILE '.codex\skills'
    foreach ($skill in @('tg-cli', 'tg-write', 'tg-chat-rules')) {
        Sync-OwnedDirectory -SourceDir (Join-Path $repoRoot "skills\$skill") -DestDir (Join-Path $codexSkillsRoot $skill)
    }

    $codexAgentDest = Join-Path $env:USERPROFILE '.codex\agents\tg-write-reviewer.toml'
    Copy-FileToPath -Source (Join-Path $repoRoot '.codex\agents\tg-write-reviewer.toml') -Destination $codexAgentDest
    Write-Host "[CODEX] Installed Codex plugin bundle -> $codexPluginDir"
    Write-Host "[CODEX] Synced shared skills -> $codexSkillsRoot\{tg-cli,tg-write,tg-chat-rules}"
    Write-Host "[CODEX] Installed optional reviewer profile -> $codexAgentDest"

    if ($EnableHooks) {
        $codexSnippetPath = Join-Path $env:USERPROFILE '.codex\hooks.tg-agent-cli.snippet.json'
        $codexHooksJson = Build-CodexHooksSnippetJson -ResolvedBin $resolvedBin
        Write-Utf8NoBom -Path $codexSnippetPath -Content $codexHooksJson
        Write-Host "[CODEX] Generated advisory UX hook snippet -> $codexSnippetPath"
        Write-Host "        Enable [features] codex_hooks = true in ~\.codex\config.toml and merge into ~\.codex\hooks.json."
    }
}

# --- 5. Next Steps Summary ---
Write-Host ""
Write-Host "=== Installation Complete ==="
Write-Host "Binary: $resolvedBin"
if ($EnableHooks) {
    Write-Host "Note: Generated PreToolUse hooks are advisory UX guardrails only (not an OS security boundary)."
}
Write-Host "Next manual steps in your interactive terminal:"
if ($Hardened) {
    Write-Host "  1. & `"$resolvedBin`" policy init --hardened"
} else {
    Write-Host "  1. & `"$resolvedBin`" policy init --dev-unprotected   # or run --hardened via UAC"
}
Write-Host "  2. & `"$resolvedBin`" auth login --qr"
Write-Host "  3. & `"$resolvedBin`" policy allow me --max-len 4000 --max-per-hour 20 --note `"Saved Messages`""
Write-Host "  4. & `"$resolvedBin`" auth status --json"
