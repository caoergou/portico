param(
    [string]$Client,
    [switch]$InstallOnly,
    [switch]$DryRun,
    [switch]$Restore,
    [switch]$Force,
    [switch]$AllowHttp,
    [switch]$NoLogin,
    [switch]$NoModifyPath
)

$base = '@@PORTICO_BASE_URL@@'
# The gateway writes 'install' here for /install.ps1, which installs and signs in.
$entry = 'connect'
if ($entry -eq 'install' -and ($InstallOnly -or $Client -or $DryRun -or $Restore -or $Force)) {
    throw 'Use -AllowHttp, -NoLogin or -NoModifyPath.'
}
# Checked here and not on the parameter: 'irm ... | iex' refuses a script whose
# empty parameter fails its own check.
$clients = @('claude', 'codex', 'opencode', 'pi', 'gemini-cli', 'dsh', 'all')
if ($Client -and $Client -notin $clients) { throw "Use -Client $($clients -join '|')." }
if ($DryRun -and $Restore) { throw 'Choose either -DryRun or -Restore.' }
if ($InstallOnly -and ($DryRun -or $Restore -or $Client)) {
    throw 'Use -InstallOnly on its own (optionally with -AllowHttp).'
}
$mode = if ($InstallOnly -or (-not $Client -and -not $DryRun -and -not $Restore)) {
    'install'
} elseif ($DryRun) {
    'preview'
} elseif ($Restore) {
    'restore'
} else {
    'apply'
}
if ($mode -ne 'install' -and -not $Client) {
    throw 'Specify -Client claude|codex|opencode|pi|gemini-cli|dsh|all, or run without flags to install portico.'
}
if (($mode -eq 'apply' -or $mode -eq 'install') -and $base.StartsWith('http://') -and -not $AllowHttp) {
    throw 'Use an HTTPS gateway, or use -AllowHttp on a trusted network.'
}

function Resolve-PorticoWindowsArch {
    try {
        $arch = [Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToLowerInvariant()
        if ($arch -eq 'arm64') { return 'arm64' }
        if ($arch -eq 'x64') { return 'amd64' }
    } catch {}
    if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { return 'arm64' }
    return 'amd64'
}

function Install-PorticoOnUserPath {
    param([string]$SourceBinary)
    $installDir = if ($env:PORTICO_INSTALL_DIR) { $env:PORTICO_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'Portico\bin' }
    New-Item -ItemType Directory -Path $installDir -Force | Out-Null
    $targetPath = Join-Path $installDir 'portico.exe'
    $stagePath = Join-Path $installDir ('.portico-' + [Guid]::NewGuid().ToString('N') + '.tmp')
    Copy-Item -Path $SourceBinary -Destination $stagePath -Force
    try { Unblock-File -Path $stagePath -ErrorAction SilentlyContinue } catch {}
    Move-Item -Path $stagePath -Destination $targetPath -Force
    Write-Host "Installed: $targetPath"

    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    $entries = @()
    if ($userPath) { $entries = $userPath -split ';' | Where-Object { $_ -ne '' } }
    $normalizedTarget = $installDir.TrimEnd('\')
    $hasEntry = $false
    foreach ($entry in $entries) {
        if ($entry.TrimEnd('\').Equals($normalizedTarget, [StringComparison]::OrdinalIgnoreCase)) {
            $hasEntry = $true
            break
        }
    }
    if (-not $hasEntry -and $NoModifyPath) {
        Write-Host "Not added to your user PATH: $installDir"
    } elseif (-not $hasEntry) {
        $nextUserPath = if ($userPath) { $userPath.TrimEnd(';') + ';' + $installDir } else { $installDir }
        [Environment]::SetEnvironmentVariable('Path', $nextUserPath, 'User')
        Write-Host "Added to user PATH: $installDir (open a new terminal if portico is not yet recognized)"
    }
    $sessionEntries = ($env:Path -split ';') | ForEach-Object { $_.TrimEnd('\') }
    if ($sessionEntries -notcontains $normalizedTarget) {
        $env:Path = "$installDir;$env:Path"
    }
    return $targetPath
}

# Signs in when a person can answer. Every way out names the next step.
function Invoke-PorticoSignIn {
    param([string]$Binary)
    $status = try { & $Binary status 2>$null } catch { @() }
    if ($status -contains "Gateway: $base") {
        Write-Host 'Already signed in.'
        Write-Host 'Next: portico setup claude (or codex, opencode, pi, gemini-cli, dsh)'
        return
    }
    $terminal = try { -not [Console]::IsInputRedirected -and -not [Console]::IsOutputRedirected } catch { $false }
    if ($NoLogin -or -not $terminal) {
        Write-Host 'Next: portico login'
        return
    }
    $loginArgs = @('login', '--base', $base)
    if ($AllowHttp) { $loginArgs += '--allow-http' }
    # The output of a command called with & would become the result of this
    # function. Start-Process gives portico the terminal itself.
    $login = Start-Process -FilePath $Binary -ArgumentList $loginArgs -NoNewWindow -Wait -PassThru
    if ($login.ExitCode -ne 0) { Write-Host 'portico is installed. To sign in, run: portico login' }
}

function Invoke-PorticoNativeBinary {
    param([string]$Arch)
    $primaryName = "portico-windows-$Arch.exe"
    $legacyName = "portico-connect-windows-$Arch.exe"
    $tmpDir = Join-Path ([IO.Path]::GetTempPath()) ("portico-cli-" + [Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $tmpDir -Force | Out-Null
    try {
        try {
            $sumsResp = Invoke-WebRequest -UseBasicParsing -MaximumRedirection 0 -ErrorAction Stop -TimeoutSec 15 -Uri "$base/connect/bin/SHA256SUMS"
        } catch {
            return $false
        }
        # Windows PowerShell 5.1 returns a refused redirect as an answer.
        if ($sumsResp.StatusCode -ne 200) { return $false }
        $expectedSha = $null
        $matchedName = $primaryName
        foreach ($candidate in @($primaryName, $legacyName)) {
            foreach ($line in ($sumsResp.Content -split "`n")) {
                $parts = $line.Trim() -split '\s+'
                if ($parts.Length -ge 2 -and $parts[1].TrimStart('*') -eq $candidate) {
                    $expectedSha = $parts[0].ToLowerInvariant()
                    $matchedName = $candidate
                    break
                }
            }
            if ($expectedSha) { break }
        }
        if (-not $expectedSha -or ($expectedSha -notmatch '^[0-9a-f]{64}$')) {
            return $false
        }
        $binPath = Join-Path $tmpDir $matchedName
        try {
            Invoke-WebRequest -UseBasicParsing -MaximumRedirection 0 -ErrorAction Stop -TimeoutSec 60 -Uri "$base/connect/bin/windows/$Arch" -OutFile $binPath
        } catch {
            return $false
        }
        $actualSha = (Get-FileHash -Path $binPath -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($actualSha -ne $expectedSha) {
            throw "SHA-256 checksum verification failed for $matchedName; aborting without fallback."
        }
        $execPath = $binPath
        if ($mode -ne 'preview') {
            $execPath = Install-PorticoOnUserPath -SourceBinary $binPath
        }
        if ($mode -eq 'install') {
            # Remember this gateway so 'portico login' needs no address.
            $saveArgs = @('login', '--save-gateway', '--base', $base)
            if ($AllowHttp) { $saveArgs += '--allow-http' }
            try { & $execPath @saveArgs 2>&1 | Out-Null } catch {}
            if ($entry -eq 'install') {
                Invoke-PorticoSignIn -Binary $execPath
            } else {
                Write-Host 'Next: portico login'
            }
            return $true
        }
        if ($mode -eq 'restore') {
            $binArgs = @('reset', $Client)
            if ($Force) { $binArgs += '--force' }
        } else {
            $binArgs = @('setup', $Client, '--base', $base)
            if ($DryRun) { $binArgs += '--dry-run' }
            if ($Force) { $binArgs += '--force' }
            if ($AllowHttp) { $binArgs += '--allow-http' }
        }
        & $execPath @binArgs
        if ($LASTEXITCODE -ne 0) { throw 'Portico command failed. See the message above.' }
        return $true
    } finally {
        Remove-Item -Path $tmpDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}

try {
    $arch = Resolve-PorticoWindowsArch
    if (Invoke-PorticoNativeBinary -Arch $arch) { return }
    if ($mode -eq 'install') {
        throw "Native portico binary is unavailable at $base/connect/bin. See $base/connect/tools for other ways to set up."
    }
    if ($Client -notin @('claude', 'codex')) {
        throw "Native portico binary is unavailable for -Client $Client. See $base/connect/tools for other ways to set up."
    }
    if ($mode -eq 'apply' -and -not $env:PORTICO_CONNECT_CODE) {
        $secret = Read-Host 'Connect code' -AsSecureString
        $ptr = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($secret)
        try { $env:PORTICO_CONNECT_CODE = [Runtime.InteropServices.Marshal]::PtrToStringBSTR($ptr) }
        finally { [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($ptr) }
        if (-not $env:PORTICO_CONNECT_CODE) { throw 'Enter a connect code from the portal.' }
    }
    $python = Get-Command py, python, python3 -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
    if (-not $python) { throw 'Native binary unavailable. Install Python 3, download portico from the portal, or configure manually. No files changed.' }
    $flags = if ($python.Name -in @('py', 'py.exe')) { @('-3') } else { @() }
    $overwrite = if ($Force) { 'yes' } else { 'no' }
    '@@PORTICO_PYTHON@@' | & $python.Source @flags -I -c 'import base64, sys; exec(base64.b64decode(sys.stdin.buffer.readline()))' $base $Client $mode $overwrite '-' 'windows'
    if ($LASTEXITCODE -ne 0) { throw 'Portico setup failed. See the message above.' }
} finally {
    Remove-Item Env:PORTICO_CONNECT_CODE, Env:PORTICO_CONNECT_MODEL, Env:PORTICO_CONNECT_OPUS_MODEL, Env:PORTICO_CONNECT_SONNET_MODEL, Env:PORTICO_CONNECT_HAIKU_MODEL, Env:PORTICO_CONNECT_SUBAGENT_MODEL -ErrorAction SilentlyContinue
}
