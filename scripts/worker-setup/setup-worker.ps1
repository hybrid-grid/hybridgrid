<#
.SYNOPSIS
  One-command Hybrid-Grid worker bootstrap for Windows 10/11.

.DESCRIPTION
  Installs a PINNED MinGW-w64 GCC (WinLibs), obtains hg-worker.exe, opens the
  worker ports in Windows Firewall, starts the worker with an explicit
  coordinator / worker id / advertise address, optionally registers it to start
  at logon, and verifies the whole chain (gcc, compile, /health, registration).

  Windows PowerShell 5.1 compatible. Safe to re-run (idempotent; re-running also
  upgrades the worker binary). See scripts\worker-setup\README.md.

.EXAMPLE
  .\setup-worker.ps1 -Coordinator 192.168.1.10:9000

.EXAMPLE
  .\setup-worker.ps1 -ToolchainOnly          # client machine: same gcc, no worker

.EXAMPLE
  .\setup-worker.ps1 -Coordinator 192.168.1.10:9000 -WhatIf   # dry run

.EXAMPLE
  .\setup-worker.ps1 -Uninstall
#>
[CmdletBinding()]
param(
    # Coordinator gRPC address host:port (env HG_COORDINATOR). Required unless -ToolchainOnly/-Uninstall.
    [string]$Coordinator = '',
    # Unique worker identity (default worker-<hostname>).
    [string]$WorkerId = '',
    # LAN address:port the coordinator dials back (default: outbound IP toward the coordinator + -Port).
    [string]$AdvertiseAddress = '',
    [int]$Port = 50052,
    [int]$HttpPort = 9090,
    # Max parallel compile tasks (0 = number of CPUs).
    [int]$MaxParallel = 0,
    # Coordinator auth token (env HG_TOKEN). Stored in an ACL-restricted file, never printed.
    [string]$Token = '',
    # Default: %LOCALAPPDATA%\HybridGrid
    [string]$InstallDir = '',
    # Pinned GCC version. Default: $DefaultGccVersion below.
    [string]$GccVersion = '',
    # Use this hg-worker.exe instead of looking next to the script / downloading a release.
    [string]$BinaryPath = '',
    # Release version to download when no local binary is found ('latest' or e.g. 0.5.0).
    [string]$WorkerVersion = 'latest',
    # Build hg-worker from the source checkout this script lives in (needs Go).
    [switch]$FromSource,
    # Do not touch Windows Firewall.
    [switch]$NoFirewall,
    # Open the firewall rules on ALL profiles (default: Private and Domain only).
    [switch]$AllProfiles,
    # Install and verify everything but do not start the worker.
    [switch]$NoStart,
    # Start the worker automatically at logon (Scheduled Task; HKCU Run key if that is denied).
    [switch]$InstallService,
    # Only install the pinned toolchain (for the CLIENT machine); no worker.
    [switch]$ToolchainOnly,
    # Also put the pinned gcc first on the USER PATH (implied by -ToolchainOnly; use -NoUserPath to skip).
    [switch]$AddToUserPath,
    [switch]$NoUserPath,
    # Stop the worker and remove firewall rules, scheduled task, PATH entry and the install dir.
    [switch]$Uninstall,
    # Print every action without doing it.
    [Alias('WhatIf')][switch]$DryRun,
    # Internal: elevated child that only edits firewall rules.
    [ValidateSet('', 'AddFirewall', 'RemoveFirewall')][string]$InternalStep = ''
)

# ---------------------------------------------------------------------------
# TOOLCHAIN PIN - the one place to change the GCC version for the whole cluster.
# Every worker AND every client must run the same gcc: the client preprocesses
# locally (its headers) and the worker compiles that output with ITS gcc.
# Update $DefaultGccVersion and the matching $Toolchains entry together (and the
# README), then re-run this script on every machine.
# ---------------------------------------------------------------------------
$DefaultGccVersion = '16.2.0'
$Toolchains = @{
    '16.2.0' = @{
        # WinLibs GCC 16.2.0 + mingw-w64 14.0.0, UCRT, POSIX threads, x86_64, SEH.
        # Same build as `winget install BrechtSanders.WinLibs.POSIX.UCRT` 16.2.0-14.0.0-r3.
        Tag    = '16.2.0posix-23.1.3-14.0.0-ucrt-r3'
        Asset  = 'winlibs-x86_64-posix-seh-gcc-16.2.0-mingw-w64ucrt-14.0.0-r3.zip'
        Sha256 = '3c69305081e4a647144339a936244fcf7d3d9e558319e1ad7be2cd2886d4b6a1'
        Id     = 'gcc-16.2.0-ucrt-r3'
    }
}
$WinLibsBaseUrl = 'https://github.com/brechtsanders/winlibs_mingw/releases/download'
$ReleaseRepo = 'hybrid-grid/hybridgrid'
$FirewallGroup = 'HybridGrid Worker'
$TaskName = 'HybridGrid Worker'
$RunKeyName = 'HybridGridWorker'

Set-StrictMode -Version 2.0
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'   # Invoke-WebRequest is 10x+ slower with the progress bar on 5.1
try { [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12 } catch { }

$script:Warnings = New-Object System.Collections.ArrayList
$script:Bound = $PSBoundParameters   # functions get their own $PSBoundParameters

# ----------------------------------------------------------------- output ---
function Write-Step([string]$Message) { Write-Host ''; Write-Host "==> $Message" -ForegroundColor Cyan }
function Write-Info([string]$Message) { Write-Host "    $Message" }
function Write-Ok([string]$Message) { Write-Host "    OK: $Message" -ForegroundColor Green }
function Write-Warn([string]$Message) {
    [void]$script:Warnings.Add($Message)
    Write-Host "    WARNING: $Message" -ForegroundColor Yellow
}
function Fail([string]$Message) { throw $Message }

function Invoke-Step {
    param([string]$Description, [scriptblock]$Action)
    if ($DryRun) { Write-Host "    [dry-run] $Description"; return }
    Write-Info $Description
    & $Action
}

# ---------------------------------------------------------------- helpers ---
function Test-IsAdmin {
    $id = [Security.Principal.WindowsIdentity]::GetCurrent()
    return ([Security.Principal.WindowsPrincipal]$id).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

function Get-FileSha256([string]$Path) {
    return (Get-FileHash -Algorithm SHA256 -LiteralPath $Path).Hash.ToLowerInvariant()
}

function Quote-Arg([string]$Arg) {
    if ($Arg -eq '') { return '""' }
    if ($Arg -notmatch '[\s"]') { return $Arg }
    return '"' + ($Arg -replace '(\\*)"', '$1$1\"' -replace '(\\+)$', '$1$1') + '"'
}

# Run a native program, capture stdout/stderr/exit code without PowerShell
# turning stderr text into terminating errors (Windows PowerShell 5.1 quirk).
function Invoke-Native {
    param([string]$File, [string[]]$Arguments = @(), [string]$WorkingDirectory = '', [int]$TimeoutSec = 300)
    $psi = New-Object System.Diagnostics.ProcessStartInfo
    $psi.FileName = $File
    $psi.Arguments = (($Arguments | ForEach-Object { Quote-Arg $_ }) -join ' ')
    $psi.UseShellExecute = $false
    $psi.RedirectStandardOutput = $true
    $psi.RedirectStandardError = $true
    $psi.CreateNoWindow = $true
    if ($WorkingDirectory) { $psi.WorkingDirectory = $WorkingDirectory }
    $p = New-Object System.Diagnostics.Process
    $p.StartInfo = $psi
    [void]$p.Start()
    $outTask = $p.StandardOutput.ReadToEndAsync()
    $errTask = $p.StandardError.ReadToEndAsync()
    if (-not $p.WaitForExit($TimeoutSec * 1000)) {
        try { $p.Kill() } catch { }
        Fail "'$File' did not finish within $TimeoutSec seconds."
    }
    $p.WaitForExit()
    return [pscustomobject]@{ ExitCode = $p.ExitCode; Out = $outTask.Result; Err = $errTask.Result }
}

function Test-TcpPort([string]$HostName, [int]$PortNumber, [int]$TimeoutMs = 4000) {
    $c = New-Object System.Net.Sockets.TcpClient
    try {
        $iar = $c.BeginConnect($HostName, $PortNumber, $null, $null)
        if (-not $iar.AsyncWaitHandle.WaitOne($TimeoutMs, $false)) { return $false }
        try { $c.EndConnect($iar) } catch { return $false }
        return $c.Connected
    } catch { return $false } finally { $c.Close() }
}

function Split-HostPort([string]$Value) {
    $m = [regex]::Match($Value.Trim(), '^(?<h>\[[^\]]+\]|[^:]+):(?<p>\d{1,5})$')
    if (-not $m.Success) { return $null }
    $p = [int]$m.Groups['p'].Value
    if ($p -lt 1 -or $p -gt 65535) { return $null }
    return [pscustomobject]@{ Host = $m.Groups['h'].Value.Trim('[', ']'); Port = $p }
}

function Get-OutboundIPv4([string]$TargetHost) {
    try {
        $ip = $null
        $addr = $null
        if ([System.Net.IPAddress]::TryParse($TargetHost, [ref]$addr)) { $ip = $addr } else {
            $ip = [System.Net.Dns]::GetHostAddresses($TargetHost) |
                Where-Object { $_.AddressFamily -eq 'InterNetwork' } | Select-Object -First 1
        }
        if (-not $ip -or $ip.AddressFamily -ne 'InterNetwork') { return $null }
        $s = New-Object System.Net.Sockets.Socket('InterNetwork', 'Dgram', 'Udp')
        try {
            $s.Connect($ip, 9)   # UDP connect sends nothing; it just selects the route
            return ([System.Net.IPEndPoint]$s.LocalEndPoint).Address.ToString()
        } finally { $s.Close() }
    } catch { return $null }
}

function Test-WorkerHealth([int]$HealthPort) {
    try {
        $r = Invoke-WebRequest -UseBasicParsing -Uri "http://127.0.0.1:$HealthPort/health" -TimeoutSec 3
        return ($r.StatusCode -eq 200)
    } catch { return $false }
}

function Write-TextFile([string]$Path, [string]$Text, [bool]$Oem = $false) {
    $dir = Split-Path -Parent $Path
    if (-not (Test-Path -LiteralPath $dir)) { [void](New-Item -ItemType Directory -Force -Path $dir) }
    $enc = New-Object System.Text.UTF8Encoding($false)
    if ($Oem) { $enc = [System.Text.Encoding]::GetEncoding([Globalization.CultureInfo]::CurrentCulture.TextInfo.OEMCodePage) }
    $normalized = ($Text -replace "`r?`n", "`r`n")
    [System.IO.File]::WriteAllText($Path, $normalized, $enc)
}

function Restrict-ToCurrentUser([string]$Path) {
    $who = "$env:USERDOMAIN\$env:USERNAME"
    $r = Invoke-Native -File 'icacls.exe' -Arguments @($Path, '/inheritance:r', '/grant:r', "${who}:(F)")
    if ($r.ExitCode -ne 0) { Write-Warn "could not restrict permissions on $Path ($($r.Err.Trim()))" }
}

# --------------------------------------------------------- firewall (admin) ---
function Set-WorkerFirewall([int]$GrpcPort, [int]$MetricsPort, [bool]$All) {
    $profile = 'Private,Domain'
    if ($All) { $profile = 'Any' }
    Remove-WorkerFirewall
    $rules = @(
        @{ Name = "HybridGrid Worker gRPC ($GrpcPort)"; Port = $GrpcPort },
        @{ Name = "HybridGrid Worker HTTP ($MetricsPort)"; Port = $MetricsPort }
    )
    foreach ($r in $rules) {
        [void](New-NetFirewallRule -DisplayName $r.Name -Group $FirewallGroup -Direction Inbound `
                -Protocol TCP -LocalPort $r.Port -Action Allow -Profile $profile)
    }
}

function Remove-WorkerFirewall {
    $existing = @(Get-NetFirewallRule -Group $FirewallGroup -ErrorAction SilentlyContinue)
    foreach ($rule in $existing) { Remove-NetFirewallRule -Name $rule.Name -ErrorAction SilentlyContinue }
}

function Invoke-ElevatedFirewall([string]$Step) {
    if (Test-IsAdmin) {
        if ($Step -eq 'AddFirewall') { Set-WorkerFirewall $Port $HttpPort $AllProfiles.IsPresent } else { Remove-WorkerFirewall }
        return $true
    }
    if (-not $PSCommandPath) { return $false }
    $argList = @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', (Quote-Arg $PSCommandPath),
        '-InternalStep', $Step, '-Port', "$Port", '-HttpPort', "$HttpPort")
    if ($AllProfiles) { $argList += '-AllProfiles' }
    Write-Info 'Windows Firewall needs administrator rights - a UAC prompt will appear.'
    try {
        $p = Start-Process -FilePath 'powershell.exe' -ArgumentList $argList -Verb RunAs -Wait -PassThru -WindowStyle Hidden
        return ($p.ExitCode -eq 0)
    } catch {
        return $false
    }
}

# ---------------------------------------------------------- toolchain (GCC) ---
function Get-GccVersionLine([string]$GccExe) {
    try {
        $r = Invoke-Native -File $GccExe -Arguments @('--version') -TimeoutSec 30
        if ($r.ExitCode -ne 0) { return $null }
        return ($r.Out -split "`r?`n")[0].Trim()
    } catch { return $null }
}

function Get-ForeignGcc {
    # gcc executables visible on the CURRENT PATH (before we prepend ours).
    $found = @()
    foreach ($c in @(Get-Command gcc -All -ErrorAction SilentlyContinue)) {
        if ($c.CommandType -ne 'Application') { continue }
        $line = Get-GccVersionLine $c.Source
        $found += [pscustomobject]@{ Path = $c.Source; Version = $line }
    }
    return $found
}

function Install-Toolchain {
    param($Pin, [string]$Version, [string]$Root)
    $installPath = Join-Path $Root "toolchain\$($Pin.Id)"
    $binDir = Join-Path $installPath 'mingw64\bin'
    $gccExe = Join-Path $binDir 'gcc.exe'
    if (Test-Path -LiteralPath $gccExe) {
        $line = Get-GccVersionLine $gccExe
        if ($line -and $line -match [regex]::Escape($Version)) {
            Write-Ok "pinned toolchain already installed: $line"
            return $binDir
        }
        Write-Warn "existing toolchain at $installPath is damaged or wrong; reinstalling."
    }
    $url = "$WinLibsBaseUrl/$($Pin.Tag)/$($Pin.Asset)"
    $zip = Join-Path $Root "downloads\$($Pin.Asset)"
    Write-Info "source : $url"
    Write-Info "sha256 : $($Pin.Sha256) (pinned in this script)"
    if ($DryRun) {
        Write-Host "    [dry-run] download + verify SHA-256 + extract to $installPath"
        return $binDir
    }
    [void](New-Item -ItemType Directory -Force -Path (Split-Path -Parent $zip))
    $have = $false
    if (Test-Path -LiteralPath $zip) {
        if ((Get-FileSha256 $zip) -eq $Pin.Sha256) { $have = $true; Write-Info 'using cached download (hash verified)' } else { Remove-Item -LiteralPath $zip -Force }
    }
    if (-not $have) {
        $part = "$zip.part"
        for ($i = 1; $i -le 3; $i++) {
            try {
                Write-Info "downloading (~270 MB), attempt $i of 3 ..."
                Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile $part
                break
            } catch {
                if ($i -eq 3) { Fail "download failed: $($_.Exception.Message)`n    Check internet/proxy access to github.com, or download the file manually from`n    $url`n    and place it at $zip, then re-run." }
                Start-Sleep -Seconds (3 * $i)
            }
        }
        $got = Get-FileSha256 $part
        if ($got -ne $Pin.Sha256) {
            Remove-Item -LiteralPath $part -Force
            Fail "SHA-256 mismatch for $($Pin.Asset).`n    expected $($Pin.Sha256)`n    got      $got`n    The download was discarded. Do NOT bypass this check; re-run, and if it persists investigate the network path."
        }
        Move-Item -LiteralPath $part -Destination $zip -Force
        Write-Ok 'SHA-256 verified'
    }
    $stage = Join-Path $Root ("toolchain\.extract-" + [guid]::NewGuid().ToString('N').Substring(0, 8))
    [void](New-Item -ItemType Directory -Force -Path $stage)
    try {
        Write-Info 'extracting (several minutes on slow disks / with antivirus) ...'
        try {
            Add-Type -AssemblyName System.IO.Compression.FileSystem
            [System.IO.Compression.ZipFile]::ExtractToDirectory($zip, $stage)
        } catch {
            Write-Warn ".NET extraction failed ($($_.Exception.Message)); retrying with tar.exe"
            Remove-Item -LiteralPath $stage -Recurse -Force -ErrorAction SilentlyContinue
            [void](New-Item -ItemType Directory -Force -Path $stage)
            $t = Invoke-Native -File 'tar.exe' -Arguments @('-xf', $zip, '-C', $stage) -TimeoutSec 1800
            if ($t.ExitCode -ne 0) { Fail "extraction failed: $($t.Err)" }
        }
        if (-not (Test-Path -LiteralPath (Join-Path $stage 'mingw64\bin\gcc.exe'))) { Fail "archive layout unexpected: mingw64\bin\gcc.exe missing" }
        if (Test-Path -LiteralPath $installPath) { Remove-Item -LiteralPath $installPath -Recurse -Force }
        Move-Item -LiteralPath $stage -Destination $installPath
    } finally {
        if (Test-Path -LiteralPath $stage) { Remove-Item -LiteralPath $stage -Recurse -Force -ErrorAction SilentlyContinue }
    }
    # Drop older pinned toolchains (the pin moved) to save ~1.5 GB each.
    Get-ChildItem -LiteralPath (Join-Path $Root 'toolchain') -Directory -ErrorAction SilentlyContinue |
        Where-Object { $_.Name -ne $Pin.Id -and $_.Name -like 'gcc-*' } |
        ForEach-Object { Write-Info "removing old toolchain $($_.Name)"; Remove-Item -LiteralPath $_.FullName -Recurse -Force -ErrorAction SilentlyContinue }
    return $binDir
}

function Test-Toolchain {
    param([string]$BinDir, [string]$Version)
    $gcc = Join-Path $BinDir 'gcc.exe'
    $gpp = Join-Path $BinDir 'g++.exe'
    $line = Get-GccVersionLine $gcc
    if (-not $line) { Fail "gcc --version failed in $BinDir" }
    if ($line -notmatch [regex]::Escape($Version)) { Fail "gcc reports '$line' but the pin is $Version." }
    Write-Ok "gcc --version: $line"

    $tmp = Join-Path ([IO.Path]::GetTempPath()) ('hg-setup-' + [guid]::NewGuid().ToString('N').Substring(0, 8))
    [void](New-Item -ItemType Directory -Force -Path $tmp)
    try {
        Write-TextFile (Join-Path $tmp 'hello.c') "#include <stdio.h>`nint main(void){ puts(`"hello from gcc`"); return 0; }`n"
        Write-TextFile (Join-Path $tmp 'hello.cpp') "#include <iostream>`nint main(){ std::cout << `"hello from g++`" << std::endl; return 0; }`n"
        # Regression test for the original incident: C23 'nullptr' needs a new gcc.
        Write-TextFile (Join-Path $tmp 'c23.c') "int main(void){ int *p = nullptr; return p != nullptr; }`n"
        $r = Invoke-Native -File $gcc -Arguments @('hello.c', '-o', 'hello_c.exe') -WorkingDirectory $tmp
        if ($r.ExitCode -ne 0) { Fail "gcc could not compile hello.c: $($r.Err)" }
        $r = Invoke-Native -File (Join-Path $tmp 'hello_c.exe') -WorkingDirectory $tmp
        if ($r.ExitCode -ne 0 -or $r.Out -notmatch 'hello from gcc') { Fail "compiled C program did not run correctly (exit $($r.ExitCode))" }
        $r = Invoke-Native -File $gpp -Arguments @('hello.cpp', '-o', 'hello_cpp.exe') -WorkingDirectory $tmp
        if ($r.ExitCode -ne 0) { Fail "g++ could not compile hello.cpp: $($r.Err)" }
        $r = Invoke-Native -File (Join-Path $tmp 'hello_cpp.exe') -WorkingDirectory $tmp
        if ($r.ExitCode -ne 0 -or $r.Out -notmatch 'hello from g\+\+') { Fail "compiled C++ program did not run correctly (exit $($r.ExitCode))" }
        $r = Invoke-Native -File $gcc -Arguments @('-std=c23', '-c', 'c23.c', '-o', 'c23.o') -WorkingDirectory $tmp
        if ($r.ExitCode -ne 0) { Fail "gcc cannot compile C23 (nullptr): $($r.Err)" }
        Write-Ok 'compiled and ran hello world (C and C++), and compiled a C23 nullptr unit'
    } finally {
        Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
    }
}

function Set-UserPathFirst([string]$BinDir) {
    $cur = [Environment]::GetEnvironmentVariable('Path', 'User')
    if (-not $cur) { $cur = '' }
    $parts = @($cur -split ';' | Where-Object { $_ -and ($_ -notmatch '\\HybridGrid\\toolchain\\') -and ($_ -ne $BinDir) })
    $new = (@($BinDir) + $parts) -join ';'
    if ($new -ne $cur) { [Environment]::SetEnvironmentVariable('Path', $new, 'User') }
}

function Remove-UserPathEntry {
    $cur = [Environment]::GetEnvironmentVariable('Path', 'User')
    if (-not $cur) { return }
    $parts = @($cur -split ';' | Where-Object { $_ -and ($_ -notmatch '\\HybridGrid\\toolchain\\') })
    $new = $parts -join ';'
    if ($new -ne $cur) { [Environment]::SetEnvironmentVariable('Path', $new, 'User') }
}

# ------------------------------------------------------- worker binary ---
function Get-WorkerBinarySource {
    param([string]$StageDir)
    # 1. explicit -BinaryPath, 2. hg-worker.exe next to this script,
    # 3. GitHub release asset, 4. build from source (only inside a checkout).
    if ($BinaryPath) {
        if (-not (Test-Path -LiteralPath $BinaryPath)) { Fail "-BinaryPath not found: $BinaryPath" }
        return [pscustomobject]@{ Kind = 'local (-BinaryPath)'; Worker = (Resolve-Path -LiteralPath $BinaryPath).Path; Hgbuild = $null }
    }
    $scriptDir = if ($PSScriptRoot) { $PSScriptRoot } else { (Get-Location).Path }
    if (-not $FromSource) {
        $next = Join-Path $scriptDir 'hg-worker.exe'
        if (Test-Path -LiteralPath $next) {
            $hb = Join-Path $scriptDir 'hgbuild.exe'
            return [pscustomobject]@{ Kind = 'local (next to script)'; Worker = $next; Hgbuild = $(if (Test-Path -LiteralPath $hb) { $hb } else { $null }) }
        }
        $rel = Get-ReleaseBinary $StageDir
        if ($rel) { return $rel }
    }
    $repo = $null
    $probe = $scriptDir
    for ($i = 0; $i -lt 4 -and $probe; $i++) {
        if ((Test-Path -LiteralPath (Join-Path $probe 'go.mod')) -and (Test-Path -LiteralPath (Join-Path $probe 'cmd\hg-worker'))) { $repo = $probe; break }
        $probe = Split-Path -Parent $probe
    }
    if ($repo -and (Get-Command go -ErrorAction SilentlyContinue)) {
        Write-Info "building hg-worker from source in $repo"
        if ($DryRun) { return [pscustomobject]@{ Kind = 'source build'; Worker = (Join-Path $StageDir 'hg-worker.exe'); Hgbuild = $null } }
        [void](New-Item -ItemType Directory -Force -Path $StageDir)
        $r = Invoke-Native -File 'go.exe' -Arguments @('build', '-o', (Join-Path $StageDir 'hg-worker.exe'), './cmd/hg-worker') -WorkingDirectory $repo -TimeoutSec 1800
        if ($r.ExitCode -ne 0) { Fail "go build failed: $($r.Err)" }
        $r = Invoke-Native -File 'go.exe' -Arguments @('build', '-o', (Join-Path $StageDir 'hgbuild.exe'), './cmd/hgbuild') -WorkingDirectory $repo -TimeoutSec 1800
        $hb = if ($r.ExitCode -eq 0) { Join-Path $StageDir 'hgbuild.exe' } else { $null }
        return [pscustomobject]@{ Kind = 'built from source'; Worker = (Join-Path $StageDir 'hg-worker.exe'); Hgbuild = $hb }
    }
    Fail ("no hg-worker.exe available. Do one of:`n" +
        "    - put hg-worker.exe next to this script (or pass -BinaryPath <file>),`n" +
        "    - allow access to https://github.com/$ReleaseRepo/releases (release download failed above),`n" +
        "    - install Go and run this script from a source checkout.")
}

function Get-ReleaseBinary {
    param([string]$StageDir)
    try {
        $ver = $WorkerVersion
        if ($ver -eq 'latest') {
            # The /releases/latest redirect is not subject to the anonymous API rate
            # limit (shared NATs and CI runners hit it easily); the API is the fallback.
            $ver = ''
            try {
                [void](Invoke-WebRequest -UseBasicParsing -Uri "https://github.com/$ReleaseRepo/releases/latest" -MaximumRedirection 0 -ErrorAction Stop)
            } catch {
                try {
                    $loc = "$($_.Exception.Response.Headers['Location'])"
                    if ($loc -match '/releases/tag/(?<t>[^/?#]+)$') { $ver = $Matches['t'] }
                } catch { }
            }
            if (-not $ver) {
                $hdr = @{ 'User-Agent' = 'hybridgrid-worker-setup' }
                $rel = Invoke-RestMethod -UseBasicParsing -Headers $hdr -Uri "https://api.github.com/repos/$ReleaseRepo/releases/latest"
                $ver = $rel.tag_name
            }
        }
        $ver = $ver.TrimStart('v')
        $asset = "hybridgrid_${ver}_windows_amd64.zip"
        $base = "https://github.com/$ReleaseRepo/releases/download/v$ver"
        Write-Info "release: $base/$asset"
        if ($DryRun) { return [pscustomobject]@{ Kind = "release v$ver"; Worker = (Join-Path $StageDir 'hg-worker.exe'); Hgbuild = $null } }
        [void](New-Item -ItemType Directory -Force -Path $StageDir)
        $sums = (Invoke-WebRequest -UseBasicParsing -Uri "$base/checksums.txt").Content
        if ($sums -is [byte[]]) { $sums = [Text.Encoding]::ASCII.GetString($sums) }
        $m = [regex]::Match($sums, "(?m)^([0-9a-fA-F]{64})\s+\*?$([regex]::Escape($asset))\s*$")
        if (-not $m.Success) { Fail "checksums.txt of v$ver does not list $asset" }
        $want = $m.Groups[1].Value.ToLowerInvariant()
        $zip = Join-Path $StageDir $asset
        Invoke-WebRequest -UseBasicParsing -Uri "$base/$asset" -OutFile $zip
        if ((Get-FileSha256 $zip) -ne $want) { Fail "SHA-256 mismatch for $asset (expected $want)" }
        Write-Ok "release archive SHA-256 verified against checksums.txt"
        Add-Type -AssemblyName System.IO.Compression.FileSystem
        $out = Join-Path $StageDir 'x'
        [System.IO.Compression.ZipFile]::ExtractToDirectory($zip, $out)
        $w = Get-ChildItem -LiteralPath $out -Recurse -Filter 'hg-worker.exe' | Select-Object -First 1
        if (-not $w) { Fail "hg-worker.exe not found inside $asset" }
        $h = Get-ChildItem -LiteralPath $out -Recurse -Filter 'hgbuild.exe' | Select-Object -First 1
        return [pscustomobject]@{ Kind = "release v$ver"; Worker = $w.FullName; Hgbuild = $(if ($h) { $h.FullName } else { $null }) }
    } catch {
        Write-Warn "could not use a GitHub release: $($_.Exception.Message)"
        return $null
    }
}

function Stop-Worker([string]$WorkerExe) {
    $stopped = $false
    foreach ($p in @(Get-Process -Name 'hg-worker' -ErrorAction SilentlyContinue)) {
        $path = $null
        try { $path = $p.Path } catch { }
        if ($path -and ($path -ieq $WorkerExe)) {
            Write-Info "stopping running worker (pid $($p.Id))"
            try { Stop-Process -Id $p.Id -Force -ErrorAction Stop; [void]$p.WaitForExit(10000); $stopped = $true } catch { Write-Warn "could not stop pid $($p.Id): $($_.Exception.Message)" }
        }
    }
    return $stopped
}

# ============================================================== main ===
function Main {
    # Elevated child: only firewall work.
    if ($InternalStep) {
        if ($InternalStep -eq 'AddFirewall') { Set-WorkerFirewall $Port $HttpPort $AllProfiles.IsPresent } else { Remove-WorkerFirewall }
        return
    }

    if (-not $InstallDir) { $InstallDir = Join-Path $env:LOCALAPPDATA 'HybridGrid' }
    $InstallDir = [IO.Path]::GetFullPath($InstallDir)
    $binRoot = Join-Path $InstallDir 'bin'
    $workerExe = Join-Path $binRoot 'hg-worker.exe'
    $hgbuildExe = Join-Path $binRoot 'hgbuild.exe'
    $logsDir = Join-Path $InstallDir 'logs'
    $logFile = Join-Path $logsDir 'worker.log'
    $cmdFile = Join-Path $InstallDir 'start-worker.cmd'
    $tokenFile = Join-Path $InstallDir 'worker.token'
    $stateFile = Join-Path $InstallDir 'install.json'

    Write-Host "Hybrid-Grid worker setup (Windows)" -ForegroundColor White
    if ($DryRun) { Write-Host '*** DRY RUN: nothing will be changed ***' -ForegroundColor Yellow }

    # ------------------------------------------------------------- uninstall
    if ($Uninstall) {
        Write-Step 'Uninstalling'
        $state = $null
        if (Test-Path -LiteralPath $stateFile) { try { $state = Get-Content -Raw -LiteralPath $stateFile | ConvertFrom-Json } catch { } }
        if (-not $DryRun) {
            [void](Stop-Worker $workerExe)
        } else { Write-Host "    [dry-run] stop worker $workerExe" }
        Invoke-Step "remove Scheduled Task '$TaskName'" { Unregister-ScheduledTask -TaskName $TaskName -Confirm:$false -ErrorAction SilentlyContinue }
        Invoke-Step "remove HKCU Run entry '$RunKeyName'" { Remove-ItemProperty -Path 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run' -Name $RunKeyName -ErrorAction SilentlyContinue }
        Invoke-Step 'remove toolchain from the user PATH' { Remove-UserPathEntry }
        if ($DryRun) {
            Write-Host "    [dry-run] remove firewall rules (group '$FirewallGroup')"
        } elseif (@(Get-NetFirewallRule -Group $FirewallGroup -ErrorAction SilentlyContinue).Count -gt 0) {
            if (Invoke-ElevatedFirewall 'RemoveFirewall') { Write-Ok 'firewall rules removed' } else { Write-Warn "could not remove firewall rules; run in an ADMIN PowerShell: Get-NetFirewallRule -Group '$FirewallGroup' | Remove-NetFirewallRule" }
        }
        if (Test-Path -LiteralPath $InstallDir) {
            if ((Test-Path -LiteralPath $stateFile) -or (@(Get-ChildItem -LiteralPath $InstallDir -Force -ErrorAction SilentlyContinue).Count -eq 0)) {
                Invoke-Step "delete $InstallDir" { Remove-Item -LiteralPath $InstallDir -Recurse -Force }
            } else {
                Write-Warn "$InstallDir does not look like a Hybrid-Grid install (no install.json); not deleting it."
            }
        }
        Write-Host ''
        Write-Host 'Uninstall complete. Distro/winget packages were never installed, so nothing else to remove.' -ForegroundColor Green
        return
    }

    # -------------------------------------------------- saved state / defaults
    $saved = $null
    if (Test-Path -LiteralPath $stateFile) { try { $saved = Get-Content -Raw -LiteralPath $stateFile | ConvertFrom-Json } catch { $saved = $null } }
    function Get-Saved([string]$Name, $Default) {
        if ($saved -and ($saved.PSObject.Properties.Name -contains $Name) -and $null -ne $saved.$Name -and "$($saved.$Name)" -ne '') { return $saved.$Name }
        return $Default
    }
    if (-not $Coordinator) { $Coordinator = $env:HG_COORDINATOR }
    if (-not $Token) { $Token = $env:HG_TOKEN }
    if (-not $GccVersion) { $GccVersion = $env:HG_GCC_VERSION }
    if (-not $GccVersion) { $GccVersion = $DefaultGccVersion }
    if (-not $ToolchainOnly) {
        if (-not $Coordinator) { $Coordinator = [string](Get-Saved 'Coordinator' '') }
        if (-not $WorkerId) { $WorkerId = [string](Get-Saved 'WorkerId' '') }
        if (-not $script:Bound.ContainsKey('Port')) { $Port = [int](Get-Saved 'Port' $Port) }
        if (-not $script:Bound.ContainsKey('HttpPort')) { $HttpPort = [int](Get-Saved 'HttpPort' $HttpPort) }
        if (-not $script:Bound.ContainsKey('MaxParallel')) { $MaxParallel = [int](Get-Saved 'MaxParallel' $MaxParallel) }
        if (-not $script:Bound.ContainsKey('AllProfiles') -and (Get-Saved 'AllProfiles' $false)) { $AllProfiles = [switch]$true }
        if (-not $script:Bound.ContainsKey('InstallService') -and (Get-Saved 'InstallService' $false)) { $InstallService = [switch]$true }
    }

    if (-not $Toolchains.ContainsKey($GccVersion)) {
        Fail ("GCC version '$GccVersion' is not pinned in this script. Known: " + (($Toolchains.Keys | Sort-Object) -join ', ') +
            ". To use another version, add a verified entry (tag, asset, SHA-256) to `$Toolchains at the top of this script.")
    }
    $pin = $Toolchains[$GccVersion]

    if (-not $ToolchainOnly) {
        if (-not $Coordinator) { Fail "-Coordinator host:port is required (or set HG_COORDINATOR). Example: .\setup-worker.ps1 -Coordinator 192.168.1.10:9000" }
        $hp = Split-HostPort $Coordinator
        if (-not $hp) {
            if ($Coordinator -match '^[^:\s]+$') { $Coordinator = "${Coordinator}:9000"; $hp = Split-HostPort $Coordinator; Write-Info "no port given, assuming the default coordinator port: $Coordinator" }
            else { Fail "-Coordinator must look like host:port (got '$Coordinator')." }
        }
        if ($Port -eq $HttpPort) { Fail '-Port and -HttpPort must differ.' }
        if ($Token -match '["\r\n]') { Fail '-Token must not contain double quotes or line breaks.' }
        if (-not $WorkerId) { $WorkerId = ('worker-' + $env:COMPUTERNAME).ToLowerInvariant() }
        if ($WorkerId -notmatch '^[A-Za-z0-9._-]+$') { Fail "-WorkerId may only contain letters, digits, '.', '_' and '-' (got '$WorkerId')." }
        if (-not $AdvertiseAddress) {
            $ip = Get-OutboundIPv4 $hp.Host
            if (-not $ip) { Fail "could not detect the LAN IP toward $($hp.Host). Pass -AdvertiseAddress <ip>:$Port explicitly." }
            $AdvertiseAddress = "${ip}:$Port"
        } elseif (-not (Split-HostPort $AdvertiseAddress)) {
            $AdvertiseAddress = "${AdvertiseAddress}:$Port"
        }
    }

    Write-Info "install dir : $InstallDir"
    Write-Info "gcc pin     : $GccVersion ($($pin.Asset))"
    if (-not $ToolchainOnly) {
        Write-Info "coordinator : $Coordinator"
        Write-Info "worker id   : $WorkerId"
        Write-Info "advertise   : $AdvertiseAddress"
        Write-Info "ports       : gRPC $Port, HTTP $HttpPort"
    }

    # ----------------------------------------------------- 1. existing gcc
    Write-Step 'Checking for existing gcc on PATH'
    $foreign = @(Get-ForeignGcc | Where-Object { $_.Path -notlike "$InstallDir*" })
    if ($foreign.Count -eq 0) { Write-Info 'no gcc on PATH (fine: the pinned one will be used).' }
    foreach ($g in $foreign) {
        $v = if ($g.Version) { $g.Version } else { '(version unknown)' }
        if ($g.Version -and $g.Version -match [regex]::Escape($GccVersion)) { Write-Info "found $($g.Path): $v (matches the pin)" }
        else { Write-Warn "found $($g.Path): $v - differs from the pin $GccVersion. The worker process will use the pinned gcc first on its PATH, so this one is shadowed for the worker; your interactive shells still use it (use -ToolchainOnly on client machines)." }
    }

    # ----------------------------------------------------- 2. toolchain
    Write-Step "Installing pinned toolchain (WinLibs GCC $GccVersion)"
    if (-not $DryRun) { [void](New-Item -ItemType Directory -Force -Path $InstallDir) }
    $gccBin = Install-Toolchain -Pin $pin -Version $GccVersion -Root $InstallDir
    $env:PATH = "$gccBin;$env:PATH"   # pinned gcc wins for everything this script (and the worker it starts) runs
    if ($DryRun) { Write-Host '    [dry-run] verify gcc --version and compile hello world' } else { Test-Toolchain -BinDir $gccBin -Version $GccVersion }

    $wantUserPath = ($ToolchainOnly -and -not $NoUserPath) -or $AddToUserPath
    if ($wantUserPath) {
        Invoke-Step 'put the pinned gcc first on the USER PATH (open a new terminal to pick it up)' { Set-UserPathFirst $gccBin }
    }

    if ($ToolchainOnly) {
        if (-not $DryRun) {
            Write-TextFile $stateFile (([ordered]@{ ToolchainOnly = $true; GccVersion = $GccVersion; Updated = (Get-Date).ToString('s') } | ConvertTo-Json)) $false
        }
        Write-Host ''
        Write-Host '======================================================' -ForegroundColor Green
        Write-Host " Toolchain ready: gcc $GccVersion (WinLibs UCRT, POSIX)" -ForegroundColor Green
        Write-Host " bin dir : $gccBin"
        if ($wantUserPath) { Write-Host ' User PATH updated - open a NEW terminal, then: gcc --version' }
        else { Write-Host " Use it in a shell with: `$env:PATH = '$gccBin;' + `$env:PATH" }
        Write-Host ' Workers and clients must run the same gcc version.'
        Write-Host '======================================================' -ForegroundColor Green
        return
    }

    # ----------------------------------------------------- 3. worker binary
    Write-Step 'Obtaining hg-worker.exe'
    $stage = Join-Path ([IO.Path]::GetTempPath()) ('hg-stage-' + [guid]::NewGuid().ToString('N').Substring(0, 8))
    $workerVersionText = ''
    try {
        $src = Get-WorkerBinarySource -StageDir $stage
        Write-Info "source: $($src.Kind)"
        if ($DryRun) {
            Write-Host "    [dry-run] stop running worker, copy hg-worker.exe to $workerExe"
        } else {
            [void](New-Item -ItemType Directory -Force -Path $binRoot, $logsDir)
            $needCopy = (-not (Test-Path -LiteralPath $workerExe)) -or ((Get-FileSha256 $workerExe) -ne (Get-FileSha256 $src.Worker))
            if ($needCopy) {
                [void](Stop-Worker $workerExe)
                $replaced = Test-Path -LiteralPath $workerExe
                Copy-Item -LiteralPath $src.Worker -Destination $workerExe -Force
                Write-Ok $(if ($replaced) { 'worker binary upgraded' } else { 'worker binary installed' })
            } else { Write-Ok 'worker binary already up to date' }
            if ($src.Hgbuild) { Copy-Item -LiteralPath $src.Hgbuild -Destination $hgbuildExe -Force }
            $vr = Invoke-Native -File $workerExe -Arguments @('version') -TimeoutSec 30
            if ($vr.ExitCode -ne 0) { Fail "$workerExe does not run: $($vr.Err) (wrong architecture? this script needs a windows/amd64 build)" }
            $workerVersionText = $vr.Out.Trim()
            Write-Info "version: $workerVersionText"
        }
    } finally {
        if (Test-Path -LiteralPath $stage) { Remove-Item -LiteralPath $stage -Recurse -Force -ErrorAction SilentlyContinue }
    }

    # ----------------------------------------------------- 4. launcher + token
    Write-Step 'Writing launcher'
    $exeQ = $workerExe
    $argLine = "serve --coordinator $Coordinator --worker-id $WorkerId --advertise-address $AdvertiseAddress --port $Port --http-port $HttpPort"
    if ($MaxParallel -gt 0) { $argLine += " --max-parallel $MaxParallel" }
    $cmdText = @(
        '@echo off',
        'rem Generated by setup-worker.ps1 - re-run the script to change settings; edits are overwritten.',
        "set `"PATH=$gccBin;%PATH%`"",
        'if exist "%~dp0worker.token" set /p HG_TOKEN=<"%~dp0worker.token"',
        'if defined HG_TOKEN goto :withtoken',
        "`"$exeQ`" $argLine >> `"$logFile`" 2>&1",
        'exit /b %ERRORLEVEL%',
        ':withtoken',
        "`"$exeQ`" $argLine --token `"%HG_TOKEN%`" >> `"$logFile`" 2>&1",
        'exit /b %ERRORLEVEL%'
    ) -join "`r`n"
    if ($DryRun) {
        Write-Host "    [dry-run] write ${cmdFile}:"
        Write-Host ("        " + (($cmdText -split "`r`n") -join "`n        "))
        if ($Token) { Write-Host "    [dry-run] write token (hidden) to $tokenFile restricted to the current user" }
    } else {
        Write-TextFile $cmdFile $cmdText $true
        if ($Token) {
            Write-TextFile $tokenFile $Token $false
            Restrict-ToCurrentUser $tokenFile
            Write-Info 'token stored in worker.token (current user only); it is passed to hg-worker via --token'
        } elseif (Test-Path -LiteralPath $tokenFile) { Write-Info 'keeping the token saved by a previous run' }
        $state = [ordered]@{
            Coordinator = $Coordinator; WorkerId = $WorkerId; AdvertiseAddress = $AdvertiseAddress
            Port = $Port; HttpPort = $HttpPort; MaxParallel = $MaxParallel; GccVersion = $GccVersion
            AllProfiles = $AllProfiles.IsPresent; InstallService = $InstallService.IsPresent
            WorkerVersion = $workerVersionText; Updated = (Get-Date).ToString('s')
        }
        Write-TextFile $stateFile ($state | ConvertTo-Json) $false
    }

    # ----------------------------------------------------- 5. firewall
    $firewallStatus = 'skipped (-NoFirewall)'
    if (-not $NoFirewall) {
        Write-Step "Windows Firewall (inbound TCP $Port, $HttpPort; profiles: $(if ($AllProfiles) { 'all' } else { 'Private, Domain' }))"
        if ($DryRun) {
            Write-Host "    [dry-run] recreate rules in group '$FirewallGroup' for TCP $Port and $HttpPort"
            $firewallStatus = 'dry-run'
        } elseif (Invoke-ElevatedFirewall 'AddFirewall') {
            Write-Ok 'inbound rules present'
            $firewallStatus = "rules '$FirewallGroup' (TCP $Port, $HttpPort)"
            try {
                $pub = @(Get-NetConnectionProfile -ErrorAction SilentlyContinue | Where-Object { $_.NetworkCategory -eq 'Public' })
                if ($pub.Count -gt 0 -and -not $AllProfiles) {
                    Write-Warn "network '$($pub[0].Name)' is classified Public, which the rules do not cover. Set it to Private (Settings > Network) or re-run with -AllProfiles."
                }
            } catch { }
        } else {
            $firewallStatus = 'NOT CONFIGURED'
            Write-Warn ("could not add firewall rules (no admin / UAC declined). The coordinator will NOT be able to reach this worker. Run in an ADMIN PowerShell: " +
                "New-NetFirewallRule -DisplayName 'HybridGrid Worker gRPC' -Group '$FirewallGroup' -Direction Inbound -Protocol TCP -LocalPort $Port,$HttpPort -Action Allow -Profile Private,Domain")
        }
    }

    # ----------------------------------------------------- 6. autostart
    $autostart = 'no'
    if ($InstallService) {
        Write-Step 'Autostart at logon'
        $cmdPs = $cmdFile.Replace("'", "''")
        $psArgs = "-NoProfile -NonInteractive -WindowStyle Hidden -Command `"Start-Process -WindowStyle Hidden -FilePath '$cmdPs'`""
        if ($DryRun) { Write-Host "    [dry-run] register Scheduled Task '$TaskName' (at logon, current user) running start-worker.cmd"; $autostart = 'dry-run' }
        else {
            try {
                $user = "$env:USERDOMAIN\$env:USERNAME"
                $action = New-ScheduledTaskAction -Execute 'powershell.exe' -Argument $psArgs
                $trigger = New-ScheduledTaskTrigger -AtLogOn -User $user
                $settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -StartWhenAvailable -ExecutionTimeLimit ([TimeSpan]::Zero)
                $principal = New-ScheduledTaskPrincipal -UserId $user -LogonType Interactive -RunLevel Limited
                [void](Register-ScheduledTask -TaskName $TaskName -Action $action -Trigger $trigger -Settings $settings -Principal $principal -Force)
                Remove-ItemProperty -Path 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run' -Name $RunKeyName -ErrorAction SilentlyContinue
                $autostart = "Scheduled Task '$TaskName' (at logon of $user)"
                Write-Ok $autostart
            } catch {
                Write-Warn "Scheduled Task registration failed ($($_.Exception.Message)); using the HKCU Run key instead."
                $runCmd = "powershell.exe $psArgs"
                Set-ItemProperty -Path 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run' -Name $RunKeyName -Value $runCmd
                $autostart = "HKCU Run key '$RunKeyName' (at logon)"
                Write-Ok $autostart
            }
        }
    } elseif (-not $DryRun) {
        # Switching autostart off on re-run removes a previous registration.
        Unregister-ScheduledTask -TaskName $TaskName -Confirm:$false -ErrorAction SilentlyContinue
        Remove-ItemProperty -Path 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run' -Name $RunKeyName -ErrorAction SilentlyContinue
    }

    # ----------------------------------------------------- 7. start + verify
    $registered = 'not started (-NoStart)'
    if ($NoStart) {
        Write-Step 'Start skipped (-NoStart)'
        Write-Info "start later with: `"$cmdFile`""
    } else {
        Write-Step 'Starting worker'
        if ($DryRun) {
            Write-Host "    [dry-run] check coordinator reachable at $Coordinator"
            Write-Host "    [dry-run] start $cmdFile hidden; wait for http://127.0.0.1:$HttpPort/health and registration"
            $registered = 'dry-run'
        } else {
            $hp = Split-HostPort $Coordinator
            if (-not (Test-TcpPort $hp.Host $hp.Port)) {
                Fail "coordinator $Coordinator is not reachable from this machine. Is hg-coord running, and is TCP $($hp.Port) open on it (firewall)? Fix that and re-run (state is saved, re-running is safe)."
            }
            Write-Ok "coordinator reachable at $Coordinator"
            [void](Stop-Worker $workerExe)
            if (Test-WorkerHealth $HttpPort) {
                Fail "something else already answers on 127.0.0.1:$HttpPort (HTTP port in use). Stop it or choose another -HttpPort."
            }
            if (Test-Path -LiteralPath $logFile) {
                Move-Item -LiteralPath $logFile -Destination "$logFile.1" -Force -ErrorAction SilentlyContinue
            }
            [void](Start-Process -FilePath $cmdFile -WindowStyle Hidden)
            $deadline = (Get-Date).AddSeconds(60)
            $healthy = $false
            while ((Get-Date) -lt $deadline) {
                Start-Sleep -Milliseconds 700
                if (Test-WorkerHealth $HttpPort) { $healthy = $true; break }
                if (@(Get-Process -Name 'hg-worker' -ErrorAction SilentlyContinue).Count -eq 0 -and (Test-Path -LiteralPath $logFile) -and ((Get-Item -LiteralPath $logFile).Length -gt 0)) { break }
            }
            if (-not $healthy) {
                $tail = if (Test-Path -LiteralPath $logFile) { (Get-Content -LiteralPath $logFile -Tail 15) -join "`n        " } else { '(no log)' }
                Fail "worker did not become healthy on http://127.0.0.1:$HttpPort/health. Last log lines ($logFile):`n        $tail"
            }
            Write-Ok "worker /health answers on port $HttpPort"
            $reg = $false
            $regDeadline = (Get-Date).AddSeconds(30)
            while ((Get-Date) -lt $regDeadline) {
                if ((Test-Path -LiteralPath $logFile) -and ((Get-Content -Raw -LiteralPath $logFile) -match 'Worker registered successfully')) { $reg = $true; break }
                Start-Sleep -Milliseconds 700
            }
            if (-not $reg) {
                $tail = if (Test-Path -LiteralPath $logFile) { (Get-Content -LiteralPath $logFile -Tail 15) -join "`n        " } else { '(no log)' }
                Fail "worker is up but did not register with $Coordinator (wrong address/token?). Log:`n        $tail"
            }
            Write-Ok 'worker registered with the coordinator'
            $registered = 'yes'
            $hgb = $null
            if (Test-Path -LiteralPath $hgbuildExe) { $hgb = $hgbuildExe } else { $c = Get-Command hgbuild -ErrorAction SilentlyContinue; if ($c) { $hgb = $c.Source } }
            if ($hgb) {
                $hbArgs = @('-C', $Coordinator, 'workers')
                $r = Invoke-Native -File $hgb -Arguments $hbArgs -TimeoutSec 60
                $needle = $WorkerId.Substring(0, [Math]::Min(17, $WorkerId.Length))
                if ($r.ExitCode -eq 0 -and $r.Out.Contains($needle)) { Write-Ok "hgbuild workers lists $WorkerId" }
                else { Write-Warn "hgbuild workers did not list $WorkerId (exit $($r.ExitCode)); coordinator output: $($r.Out.Trim()) $($r.Err.Trim())" }
            } else { Write-Info 'hgbuild.exe not found - skipping the coordinator-side listing check.' }
            if ($firewallStatus -ne 'NOT CONFIGURED' -and $firewallStatus -notlike 'skipped*') {
                Write-Info ('note: reachability FROM the coordinator can only be proven there. If tasks never arrive, run on the coordinator machine: Test-NetConnection ' + $AdvertiseAddress.Split(':')[0] + ' -Port ' + $Port)
            }
        }
    }

    # ----------------------------------------------------- summary
    Write-Host ''
    Write-Host '================================================================' -ForegroundColor Green
    if ($DryRun) { Write-Host ' Dry run complete - nothing was changed' -ForegroundColor Green } else { Write-Host ' Hybrid-Grid worker ready' -ForegroundColor Green }
    Write-Host '================================================================' -ForegroundColor Green
    Write-Host " worker id     : $WorkerId"
    Write-Host " coordinator   : $Coordinator"
    Write-Host " advertised at : $AdvertiseAddress (gRPC), http://127.0.0.1:$HttpPort/health"
    Write-Host " gcc (pinned)  : $GccVersion  [$gccBin]"
    Write-Host " worker binary : $workerExe $workerVersionText"
    Write-Host " registered    : $registered"
    Write-Host " firewall      : $firewallStatus"
    Write-Host " autostart     : $autostart"
    Write-Host " log file      : $logFile"
    Write-Host ''
    Write-Host " IMPORTANT: every client must use the same gcc version ($GccVersion)."
    Write-Host '   On client machines run: .\setup-worker.ps1 -ToolchainOnly'
    Write-Host ''
    Write-Host " stop      : Stop-Process -Name hg-worker"
    Write-Host " restart   : & `"$cmdFile`""
    Write-Host " uninstall : .\setup-worker.ps1 -Uninstall"
    if ($script:Warnings.Count -gt 0) {
        Write-Host ''
        Write-Host " $($script:Warnings.Count) warning(s) above need attention:" -ForegroundColor Yellow
        foreach ($w in $script:Warnings) { Write-Host "   - $w" -ForegroundColor Yellow }
    }
}

try {
    Main
    exit 0
} catch {
    Write-Host ''
    Write-Host "ERROR: $($_.Exception.Message)" -ForegroundColor Red
    exit 1
}
