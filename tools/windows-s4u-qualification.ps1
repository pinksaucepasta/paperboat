# Windows logged-out launch gate (cli/internal/hostruntime/service/s4u_launch_windows_test.go, tag paperboat_native_e2e).
# Proves the production launch path with nobody signed in as the owner: as LocalSystem, enrolledSessionToken finds no session for the owner and
# returns an S4U token for exactly the owner's SID, and StartUserChild starts a child that runs as that user with its profile and environment.
# Runs in a GitHub Windows runner step (elevated administrator) from the repository root: .github/workflows/test.yml job `s4u`.
#   1. a throwaway local user with a random password (masked, never printed; S4U needs none, the account just has one) that never signs in;
#   2. the test binary is built and run as LocalSystem through a scheduled task (the runner is not LocalSystem);
#   3. the step fails when the test did not print `--- PASS` (a skip or a test that never ran) or its report lacks the expected content.
# -Cleanup removes the user, its profile, the task and the working directory (the workflow runs it with if: always()).
param([switch]$Cleanup)
$ErrorActionPreference = 'Stop'

$id = "$($env:GITHUB_RUN_ID)$($env:GITHUB_RUN_ATTEMPT)"
if ($id -notmatch '^\d{2,20}$') { $id = [string][DateTimeOffset]::UtcNow.ToUnixTimeSeconds() }
$user = "pbs4u$id"
$taskName = "PaperboatS4U$id"
$root = 'C:\ProgramData\PaperboatS4UQual'
$testName = 'TestNativeS4ULaunchWithoutOwnerSession'

function Remove-Qualification {
    Get-ScheduledTask -TaskName 'PaperboatS4U*' -ErrorAction SilentlyContinue | ForEach-Object {
        Stop-ScheduledTask -InputObject $_ -ErrorAction SilentlyContinue
        Unregister-ScheduledTask -InputObject $_ -Confirm:$false
    }
    $account = Get-LocalUser -Name $user -ErrorAction SilentlyContinue
    if ($account) {
        $sid = $account.SID.Value
        for ($try = 0; $try -lt 10; $try++) {
            $profiles = @(Get-CimInstance Win32_UserProfile | Where-Object SID -eq $sid)
            if (-not $profiles) { break }
            $profiles | Remove-CimInstance -ErrorAction SilentlyContinue
            Start-Sleep -Seconds 2
        }
        Remove-LocalUser -Name $user
        if (Get-CimInstance Win32_UserProfile | Where-Object SID -eq $sid) { throw "profile of throwaway user $user was not removed" }
    }
    for ($try = 0; $try -lt 10 -and (Test-Path $root); $try++) {
        Remove-Item $root -Recurse -Force -ErrorAction SilentlyContinue
        if (Test-Path $root) { Start-Sleep -Seconds 2 }
    }
    if (Test-Path $root) { throw "$root was not removed" }
    if (Get-LocalUser -Name $user -ErrorAction SilentlyContinue) { throw "throwaway user $user was not removed" }
    if (Get-ScheduledTask -TaskName 'PaperboatS4U*' -ErrorAction SilentlyContinue) { throw 'a PaperboatS4U task was not removed' }
}

if ($Cleanup) { Remove-Qualification; Write-Host "removed throwaway user $user, its profile, the task and $root"; return }

# Masked first, then given to New-LocalUser and nothing else.
$alphabet = [char[]]'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789'
$random = New-Object byte[] 24
[Security.Cryptography.RandomNumberGenerator]::Fill($random)
$password = (-join ($random | ForEach-Object { $alphabet[$_ % $alphabet.Length] })) + 'aZ9!'
Write-Host "::add-mask::$password"

Remove-Qualification
$bin = Join-Path $root 'bin'
New-Item -ItemType Directory -Path $bin -Force | Out-Null
$account = New-LocalUser -Name $user -Password (ConvertTo-SecureString $password -AsPlainText -Force) -PasswordNeverExpires -AccountNeverExpires
Add-LocalGroupMember -Group (Get-LocalGroup -SID 'S-1-5-32-545') -Member $user
$sid = $account.SID.Value
Write-Host "throwaway owner $env:COMPUTERNAME\$user $sid (no session)"

$testExe = "$bin\service.test.exe"
Push-Location cli
try {
    go test -c -tags paperboat_native_e2e -o $testExe ./internal/hostruntime/service
    if ($LASTEXITCODE) { throw 'building the launch test failed' }
} finally { Pop-Location }
# The owner's child runs this binary: read and execute only.
icacls $bin /grant "*${sid}:(OI)(CI)RX" | Out-Null
if ($LASTEXITCODE) { throw 'icacls failed' }

$reportPath = "$root\report.json"
$log = "$root\task.log"
$exitFile = "$root\task.exit"
$command = "$root\run.cmd"
@(
    '@echo off',
    "`"$testExe`" -test.run=$testName -test.v -test.count=1 -test.timeout=8m -s4u-owner-sid=$sid -s4u-report=$reportPath > `"$log`" 2>&1",
    "echo %ERRORLEVEL% > `"$exitFile`""
) | Set-Content -Path $command -Encoding ascii

$action = New-ScheduledTaskAction -Execute 'cmd.exe' -Argument "/c `"$command`""
$principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
$settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit (New-TimeSpan -Minutes 10)
Register-ScheduledTask -TaskName $taskName -Action $action -Principal $principal -Settings $settings | Out-Null
Start-ScheduledTask -TaskName $taskName
$deadline = (Get-Date).AddMinutes(10)
while (-not (Test-Path $exitFile) -and (Get-Date) -lt $deadline) { Start-Sleep -Seconds 2 }

$failures = [Collections.Generic.List[string]]::new()
$text = if (Test-Path $log) { Get-Content $log -Raw } else { '' }
Write-Host "=== $testName"
Write-Host $text
if (-not (Test-Path $exitFile)) { $failures.Add('the test did not finish') }
elseif ([int](Get-Content $exitFile) -ne 0) { $failures.Add("the test exited $((Get-Content $exitFile).Trim())") }
if ($text -match "--- SKIP: $testName\b") { $failures.Add('the test skipped') }
elseif ($text -notmatch "--- PASS: $testName \(") { $failures.Add('the test did not report PASS: it did not run') }

# The report is written by the LocalSystem test after it checked the child: it must exist with the expected content.
if (-not (Test-Path $reportPath)) { $failures.Add("report $reportPath does not exist") }
else {
    $json = Get-Content $reportPath -Raw
    Write-Host "=== report"
    Write-Host $json
    $record = $json | ConvertFrom-Json
    $child = $record.child
    if ($record.owner_sid -ne $sid) { $failures.Add('report owner_sid is not the throwaway owner') }
    if ($record.service_user_sid -ne 'S-1-5-18') { $failures.Add('the service side did not run as LocalSystem') }
    if ($record.owner_had_session) { $failures.Add('the owner had a session') }
    if ($record.token_session -ne 4294967295) { $failures.Add('the token was not the no-session S4U token') }
    if (-not $record.profile_loaded) { $failures.Add('the owner profile was not loaded') }
    if ($record.child_exit_code -ne 0 -or -not $record.child_pid) { $failures.Add('the child did not run and exit 0') }
    if ($record.child_ran_as_system -or $child.user_sid -ne $sid) { $failures.Add('the child did not run as exactly the owner') }
    if ($child.username -ne $user -or $child.userprofile -notlike "*\$user") { $failures.Add('the child is not in the owner profile and environment') }
}
if ($failures.Count) { throw ("S4U launch gate failed:`n" + ($failures -join "`n")) }
Write-Host 'S4U launch gate passed: the test ran as LocalSystem and its report was verified'
