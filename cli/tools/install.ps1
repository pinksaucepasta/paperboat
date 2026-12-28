<#
Paperboat installer for Windows.

Installs pb from the latest GitHub release (or PB_VERSION), then adds this computer to your account. It
downloads the release's SHA256SUMS and SHA256SUMS.sig, verifies the signature with the release key below, and
only then trusts the hash of pb.exe. It talks to GitHub only, never a Paperboat server. The script is the same
for every release; each release also publishes it as an asset, which the install address serves.

Usage (PowerShell):
  irm <installer address> | iex

Environment (all optional):
  PB_TOKEN    enrollment token from the console (Add machine); pairs this computer
  PB_RECIPE   recipe token (pbr_...); pairs this computer from a recipe (needs an administrator PowerShell)
  PB_NAME     machine name
  PB_VERSION  install this release (like 2026.11.18.1) instead of the latest
  PB_SERVER   https address of your own Paperboat server; without it, the one pb is built for
  PB_REPO     owner/repo that publishes the releases
  PB_NO_MENU_BAR=1  leave out the menu bar app (installed where a desktop exists)

Errors stop the script with "pb installer: <what failed>; <what to do>". House style: see install.sh.
pb.exe is not Authenticode-signed: trust comes from the release signature. Invoke-WebRequest saves no
Mark-of-the-Web, so this one-liner never shows a SmartScreen prompt; a pb.exe downloaded by hand in a browser may.
#>
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
function Fail([string]$Message) { throw "pb installer: $Message" }
if ($PSVersionTable.PSEdition -eq 'Core' -and -not $IsWindows) { Fail 'this command is for Windows. On macOS and Linux paste the curl command that Add machine shows for them.' }
# The oldest supported Windows is Server 2022, build 20348 (pb's windowsbuild.MinimumWindowsBuild), refused before
# anything is downloaded or changed. The registry's build is the real one, never a compatibility shim's.
$windowsBuild = [int](Get-ItemProperty -LiteralPath 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion' -Name CurrentBuildNumber).CurrentBuildNumber
if ($windowsBuild -lt 20348) { Fail "Paperboat needs Windows 11, or Windows Server 2022 or newer. This computer runs build $windowsBuild." }
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
$repository = if ($env:PB_REPO) { [string]$env:PB_REPO } else { 'pinksaucepasta/paperboat' }
# The release signing key (ssh-keygen -Y verify allowed_signers line); the private half is only in CI.
$allowedSigners = 'paperboat-release namespaces="paperboat-release" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAonuBw7PaD+214NxAVb1UwkLzJYWq0VRmpbM2EXsBhg'
$requestedVersion = if ($env:PB_VERSION) { [string]$env:PB_VERSION } else { 'latest' }
$token = [string]$env:PB_TOKEN
$name = [string]$env:PB_NAME
$serverArgs = @()
if ($env:PB_SERVER) {
  if ($env:PB_SERVER -cnotmatch '^https://(\[[0-9A-Fa-f:.]+\]|[A-Za-z0-9.-]+)(:[0-9]{1,5})?\z') { Fail 'PB_SERVER must be an https address with only a host and port' }
  $serverArgs = @('--server', [string]$env:PB_SERVER)
}
Remove-Item Env:PB_TOKEN -ErrorAction SilentlyContinue
if ($repository -notmatch '^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$') { Fail 'PB_REPO must look like owner/repo' }
# PB_NAME is checked before anything is downloaded, with the machine name rule (shared/machinename): only letters,
# digits and inner hyphens can then reach pb's command line, which Windows PowerShell 5.1 does not quote safely.
$name = $name.Trim().ToLowerInvariant()
if ($name -ne '' -and $name -cnotmatch '^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$') { Fail 'PB_NAME is not a valid machine name. Use 1-63 letters, digits and hyphens, not starting or ending with a hyphen.' }
# PB_RECIPE pairs from a recipe token and refuses at once, before anything is installed (PLAN F26).
$recipe = -not [string]::IsNullOrWhiteSpace([string]$env:PB_RECIPE)
if ($recipe) {
  $recipeToken = [string]$env:PB_RECIPE
  if (-not $recipeToken.StartsWith('pbr_') -or $recipeToken.Length -ne 67) { Fail "PB_RECIPE is not a recipe token. A token starts with pbr_ and is 67 characters; this value is $($recipeToken.Length). Copy it again from where you saved it." }
  if (-not [string]::IsNullOrWhiteSpace($token)) { Fail 'a recipe install pairs from PB_RECIPE; remove PB_TOKEN.' }
  $principal = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
  if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { Fail 'installing needs an administrator PowerShell. Start PowerShell with "Run as administrator" and run the command again.' }
}
# The Windows architecture, read first from the environment (PROCESSOR_ARCHITEW6432 is the OS's when this is a 32-bit
# PowerShell on 64-bit Windows). RuntimeInformation is only a fallback: in Windows PowerShell 5.1 on .NET Framework the
# type may be unloaded and OSArchitecture comes back empty, which once refused every amd64 interactive install.
function Get-PaperboatArch([string]$Wow64, [string]$Native, [string]$Runtime) {
  foreach ($value in @($Wow64, $Native, $Runtime)) {
    switch -Regex (([string]$value).Trim()) {
      '^(?i)(amd64|x64)$' { return 'amd64' }
      '^(?i)arm64$' { return 'arm64' }
    }
  }
  return $null
}
$runtimeArch = ''
try { $runtimeArch = [string][Runtime.InteropServices.RuntimeInformation]::OSArchitecture } catch { $runtimeArch = '' }
$arch = Get-PaperboatArch ([string]$env:PROCESSOR_ARCHITEW6432) ([string]$env:PROCESSOR_ARCHITECTURE) $runtimeArch
if (-not $arch) { Fail "Paperboat supports only Windows AMD64 and ARM64; this machine reports '$env:PROCESSOR_ARCHITECTURE'." }
$asset = "pb-windows-$arch.exe"
$tempRoot = [IO.Path]::GetFullPath([IO.Path]::GetTempPath())
if (-not [IO.Path]::IsPathRooted($tempRoot)) { Fail 'the temporary directory must be absolute.' }
$dir = Join-Path $tempRoot ('Paperboat\install-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Force -Path $dir | Out-Null

function Download-HttpsFile([string]$Url, [string]$Output, [int]$TimeoutSeconds, [int64]$MaximumBytes) {
  if ($Url -notmatch '^https://') { Fail 'downloads require HTTPS.' }
  Invoke-WebRequest -UseBasicParsing -Uri $Url -OutFile $Output -TimeoutSec $TimeoutSeconds -MaximumRedirection 5
  if ((Get-Item -LiteralPath $Output).Length -gt $MaximumBytes) { Fail "the download of $Url is larger than the allowed size." }
}
# The page GitHub redirects /releases/latest to names the newest release: .../releases/tag/<version>.
function Get-LatestVersion([string]$Repository) {
  $response = Invoke-WebRequest -UseBasicParsing -Method Head -Uri "https://github.com/$Repository/releases/latest" -TimeoutSec 60 -MaximumRedirection 5
  $base = $response.BaseResponse
  # Windows PowerShell names the final address ResponseUri, PowerShell 7 RequestMessage.RequestUri.
  $final = if ($base.PSObject.Properties['ResponseUri']) { [string]$base.ResponseUri.AbsoluteUri } else { [string]$base.RequestMessage.RequestUri.AbsoluteUri }
  if ($final -notmatch '/releases/tag/([^/?#]+)$') { Fail "$Repository has no published release yet" }
  return $Matches[1]
}
# Verifying the release signature needs ssh-keygen (the Windows OpenSSH client, installed by default on Windows 10 and 11).
function Get-SshKeygen() {
  $found = Get-Command ssh-keygen -ErrorAction SilentlyContinue
  if ($null -eq $found) {
    $system = if ($env:SystemRoot) { Join-Path $env:SystemRoot 'System32\OpenSSH\ssh-keygen.exe' } else { '' }
    if ($system -and (Test-Path -LiteralPath $system -PathType Leaf)) { return $system }
    Write-Host 'pb installer: ssh-keygen is missing; adding the Windows OpenSSH Client to verify the release signature'
    try { Invoke-PaperboatStep 'Adding the Windows OpenSSH Client' { Add-WindowsCapability -Online -Name 'OpenSSH.Client~~~~0.0.1.0' | Out-Null } | Out-Null } catch { Fail 'ssh-keygen is required to verify the release signature and could not be installed. Start PowerShell with "Run as administrator", or add Settings > Optional features > OpenSSH Client, then run the command again.' }
    if ($system -and (Test-Path -LiteralPath $system -PathType Leaf)) { return $system }
    Fail 'ssh-keygen is still missing after adding the OpenSSH Client; add it in Settings > Optional features and run the command again.'
  }
  return $found.Source
}
function Invoke-Paperboat([string]$FilePath, [object[]]$Arguments, [string]$Operation) {
  & $FilePath @Arguments
  if ($LASTEXITCODE -ne 0) { Fail "$Operation failed with exit code $LASTEXITCODE." }
}

# A live step for every wait, as in install.sh (step_*): on a console "  [|] <step> (Ns)" redrawn every 100 ms (braille
# frames when the console is UTF-8) and "  [ok] <step> (Ns)" or "  [failed] <step> (Ns)" at the end; with output
# redirected the plain step line, "  still waiting (Ns)" every 5 s and "  ok (Ns)"/"  failed (Ns)", with no control
# characters. The work runs here as before; only the progress lines come from a background runspace.
function Invoke-PaperboatStep([string]$Label, [scriptblock]$Work) {
  $tty = $false
  try { $tty = (-not [Console]::IsOutputRedirected) -and $Host.Name -eq 'ConsoleHost' } catch { $tty = $false }
  if ($env:PB_INSTALL_STEP_TTY -eq '1') { $tty = $true } elseif ($env:PB_INSTALL_STEP_TTY -eq '0') { $tty = $false }
  $every = 5
  if ([string]$env:PB_INSTALL_STEP_EVERY -match '^[1-9][0-9]{0,3}$') { $every = [int]$env:PB_INSTALL_STEP_EVERY }
  $frames = @('|', '/', '-', '\')
  try { if ([Console]::OutputEncoding.CodePage -eq 65001) { $frames = @(0x280B, 0x2819, 0x2839, 0x2838, 0x283C, 0x2834, 0x2826, 0x2827, 0x2807, 0x280F | ForEach-Object { [string][char]$_ }) } } catch { }
  $state = [hashtable]::Synchronized(@{ Done = $false; Label = $Label; Tty = $tty; Every = $every; Frames = $frames; Clock = [Diagnostics.Stopwatch]::new() })
  if (-not $tty) { [Console]::Out.WriteLine("$Label...") }
  $progress = [PowerShell]::Create()
  [void]$progress.AddScript({
    param($state)
    $esc = [string][char]27
    $i = 0
    $next = $state.Every
    while (-not $state.Done) {
      $seconds = [int][Math]::Floor($state.Clock.Elapsed.TotalSeconds)
      if ($state.Tty) { [Console]::Out.Write("`r$esc[2K  [$($state.Frames[$i % $state.Frames.Count])] $($state.Label) ($($seconds)s)"); $i++ }
      elseif ($seconds -ge $next) { [Console]::Out.WriteLine("  still waiting ($($seconds)s)"); $next += $state.Every }
      Start-Sleep -Milliseconds 100
    }
  }).AddArgument($state)
  $pending = $progress.BeginInvoke()
  # Started here, not when the state is built: starting the progress runspace can take over a second on a loaded
  # machine (a Windows runner showed "still waiting (1s)" and "failed (1s)" for a step that threw at once).
  $state.Clock.Start()
  $mark = 'failed'
  try {
    $result = & $Work
    $mark = 'ok'
    return $result
  } finally {
    # The step's time ends with the work: waiting for the progress runspace to start and stop is not part of it.
    $state.Clock.Stop()
    $state.Done = $true
    try { [void]$progress.EndInvoke($pending) } catch { }
    $progress.Dispose()
    $seconds = [int][Math]::Floor($state.Clock.Elapsed.TotalSeconds)
    if ($tty) { [Console]::Out.WriteLine("`r$([char]27)[2K  [$mark] $Label ($($seconds)s)") } else { [Console]::Out.WriteLine("  $mark ($($seconds)s)") }
  }
}

function Invoke-PaperboatInstall([string]$FilePath) {
  $installArgs = @('install', '--json')
  if ($env:PB_NO_MENU_BAR -eq '1') { $installArgs += '--no-menu-bar' }
  $installArgs += $serverArgs
  $raw = & $FilePath @installArgs
  if ($LASTEXITCODE -ne 0) {
    # pb's own --json error says why (a refusal, a missing administrator); the exit code alone does not.
    $code = $LASTEXITCODE
    $failure = try { (([string]::Join([Environment]::NewLine, [string[]]$raw)) | ConvertFrom-Json).error } catch { $null }
    $message = try { [string]$failure.message } catch { '' }
    # The support reference lets support find the report; error.cause (a privileged step's details) is never shown.
    $reference = try { [string]$failure.support_reference } catch { '' }
    $suffix = if ([string]::IsNullOrWhiteSpace($reference)) { '' } else { " (support reference: $reference)" }
    if ([string]::IsNullOrWhiteSpace($message)) { Fail "pb install failed with exit code $code.$suffix" }
    Fail "pb install failed: $message$suffix"
  }
  try {
    $result = ([string]::Join([Environment]::NewLine, [string[]]$raw)) | ConvertFrom-Json
    if ($result.ok -ne $true) { throw 'invalid' }
    $path = [string]$result.data.executable
  } catch { Fail 'pb install returned an unexpected answer; run the installer again.' }
  if ([string]::IsNullOrWhiteSpace($path) -or -not [IO.Path]::IsPathRooted($path)) { Fail 'pb install returned an invalid executable path.' }
  if (-not (Test-Path -LiteralPath $path -PathType Leaf)) { Fail "installed pb is unavailable at $path." }
  return $path
}

try {
  $tokenFile = $null
  if (-not [string]::IsNullOrWhiteSpace($token)) {
    if ($token.Length -gt 512) { Fail 'the enrollment token is too large.' }
    $tokenFile = Join-Path $dir 'enrollment-token'
    [IO.File]::WriteAllText($tokenFile, $token, [Text.Encoding]::ASCII)
    $userSid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
    $security = New-Object Security.AccessControl.FileSecurity
    $security.SetSecurityDescriptorSddlForm('O:' + $userSid + 'D:P(A;;FA;;;SY)(A;;FA;;;' + $userSid + ')')
    Set-Acl -LiteralPath $tokenFile -AclObject $security
    $token = $null
  }
  $version = if ($requestedVersion -eq 'latest') { Invoke-PaperboatStep 'Finding the latest Paperboat release' { Get-LatestVersion $repository } } else { $requestedVersion }
  if ($version -notmatch '^20[0-9]{2}\.[0-9]{2}\.[0-9]{2}\.(0|[1-9][0-9]*)\z') { Fail "$version is not a release version like 2026.11.18.1" }
  $releaseUrl = "https://github.com/$repository/releases/download/$version"
  $sums = Join-Path $dir 'SHA256SUMS'
  $sumsSignature = Join-Path $dir 'SHA256SUMS.sig'
  Invoke-PaperboatStep "Downloading the signed checksums of release $version" {
    Download-HttpsFile "$releaseUrl/SHA256SUMS" $sums 60 1048576
    Download-HttpsFile "$releaseUrl/SHA256SUMS.sig" $sumsSignature 60 65536
  } | Out-Null
  $sshKeygen = Get-SshKeygen
  $allowed = Join-Path $dir 'allowed_signers'
  [IO.File]::WriteAllText($allowed, $allowedSigners + "`n", (New-Object Text.UTF8Encoding($false)))
  # ssh-keygen reads the signed message on stdin, so cmd.exe redirects the file into it. A .NET stdin pipe makes
  # ssh-keygen.exe hang (seen on a Windows Server 2025 runner), and Start-Process re-encodes the bytes on some hosts.
  $startInfo = New-Object Diagnostics.ProcessStartInfo
  $startInfo.FileName = $env:ComSpec
  $startInfo.Arguments = '/c ""' + $sshKeygen + '" -Y verify -f "' + $allowed + '" -I paperboat-release -n paperboat-release -s "' + $sumsSignature + '" < "' + $sums + '""'
  $startInfo.UseShellExecute = $false
  $startInfo.CreateNoWindow = $true
  $startInfo.RedirectStandardOutput = $true
  $startInfo.RedirectStandardError = $true
  Invoke-PaperboatStep 'Verifying the release signature' {
    $verify = [Diagnostics.Process]::Start($startInfo)
    if (-not $verify.WaitForExit(60000)) { $verify.Kill(); Fail 'verifying the release signature timed out; nothing was installed.' }
    if ($verify.ExitCode -ne 0) { Fail 'the release signature on SHA256SUMS is not valid; nothing was installed.' }
  } | Out-Null
  # SHA256SUMS carries the release signature only when its first line names this version, so a signed file from another release cannot be replayed here.
  $sumLines = @(Get-Content -LiteralPath $sums)
  if ($sumLines.Count -lt 2 -or $sumLines[0] -cne "# paperboat-release $version") { Fail "SHA256SUMS is signed for a different release than $version" }
  $listed = @($sumLines | Where-Object { $_ -cmatch '^[0-9a-f]{64}  \S+$' -and $_.Substring(66) -ceq $asset })
  if ($listed.Count -ne 1) { Fail "SHA256SUMS does not list $asset exactly once" }
  $productSha = $listed[0].Substring(0, 64)
  $download = Join-Path $dir $asset
  Invoke-PaperboatStep "Downloading $asset" {
    Download-HttpsFile "$releaseUrl/$asset" $download 300 536870912
    $downloadItem = Get-Item -LiteralPath $download -Force
    if ($downloadItem.PSIsContainer -or ($downloadItem.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) { Fail 'the downloaded product must be a regular non-reparse file.' }
    if ((Get-FileHash -Algorithm SHA256 -LiteralPath $download).Hash.ToLowerInvariant() -cne $productSha) { Fail 'the downloaded pb does not match its signed checksum; nothing was installed. Run the installer again.' }
  } | Out-Null
  Unblock-File -LiteralPath $download -ErrorAction SilentlyContinue

  if ($null -ne $tokenFile) {
    $resetRaw = Invoke-PaperboatStep 'Clearing the previous Paperboat setup' { & $download 'reset' '--yes' '--enrollment-token-file' $tokenFile '--json' }
    if ($LASTEXITCODE -ne 0) {
      # pb's own --json error says why, as for pb install; the token stays in its file.
      $code = $LASTEXITCODE
      $message = try { [string](([string]::Join([Environment]::NewLine, [string[]]$resetRaw)) | ConvertFrom-Json).error.message } catch { '' }
      if ([string]::IsNullOrWhiteSpace($message)) { $message = "exit code $code" }
      Fail "pb reset failed: $message (run the command again to retry enrollment)"
    }
    try {
      $resetResult = ([string]::Join([Environment]::NewLine, [string[]]$resetRaw)) | ConvertFrom-Json
      if ($resetResult.ok -ne $true -or $resetResult.data.resume -isnot [bool] -or $resetResult.data.executable -isnot [string]) { throw 'invalid' }
    } catch { Fail 'pb reset returned an unexpected answer; run the installer again.' }
    $resume = [bool]$resetResult.data.resume
    $resumeExecutable = [string]$resetResult.data.executable
    if (-not [string]::IsNullOrWhiteSpace($resumeExecutable) -and (-not [IO.Path]::IsPathRooted($resumeExecutable) -or -not (Test-Path -LiteralPath $resumeExecutable -PathType Leaf))) {
      Fail 'pb reset returned an unavailable executable.'
    }
  } else {
    $resume = $false
    $resumeExecutable = ''
  }
  # The public command owns UAC and returns its owner-scoped canonical path.
  if ($resume) {
    if ([string]::IsNullOrWhiteSpace($resumeExecutable)) { $installedPb = $download } else { $installedPb = $resumeExecutable }
  } else {
    $installedPb = Invoke-PaperboatStep 'Installing pb' { Invoke-PaperboatInstall $download }
    Write-Host "Installed pb to $installedPb"
  }
  if ($recipe -or $null -ne $tokenFile) {
    # One pairing path: a recipe (pb pair reads PB_RECIPE; an already paired machine is left as it is) or an
    # enrollment token file, both named by PB_NAME. Without it pb pair names the machine from the host name, as with
    # install.sh (COMPUTERNAME is cut to 15 characters and can end in a hyphen, which pairing refuses). It uses the
    # installed binary and never purges an existing identity.
    $pairArgs = @('pair') + $serverArgs
    if (-not $recipe) { $pairArgs += @('--enrollment-token-file', $tokenFile) }
    if ($name -ne '') { $pairArgs += @('--name', $name) }
    Invoke-Paperboat $installedPb $pairArgs 'pb pair'
  } else {
    # No token: continue into the browser approval, which adds this computer to the account.
    Invoke-Paperboat $installedPb (@('login') + $serverArgs) 'pb login'
  }
} finally {
  $token = $null
  if (Test-Path -LiteralPath $dir) { Remove-Item -LiteralPath $dir -Recurse -Force -ErrorAction SilentlyContinue }
}
