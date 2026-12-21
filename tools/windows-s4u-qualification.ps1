# Windows logged-out launch gate (cli/internal/hostruntime/service/s4u_launch_windows_test.go, tag paperboat_native_e2e).
# Proves the production launch path with nobody signed in as the owner: as LocalSystem, enrolledSessionToken finds no session for the owner and
# returns an S4U token for exactly the owner's SID, and StartUserChild starts a child that runs as that user with its profile and environment.
# paperboatd's StartSessions starts a process as the same owner that logs to root\logs\sessions.log (hostruntimecmd's test).
# That child also decrypts the DPAPI credentials the owner prepared, creates and reopens a FileSecretStore value, reads an EFS file, runs Git, dials
# out, cannot modify the SYSTEM-owned service binary or its folder, and leaves a descendant that the job ends.
# Runs in a GitHub Windows runner step (elevated administrator) from the repository root: .github/workflows/test.yml job `s4u`.
#   1. a throwaway local user with a random password (masked, never printed; S4U needs none, the account just has one) that never stays signed in;
#   2. the test binary is built; as the owner (a password logon, unelevated) it prepares the DPAPI, EFS and Git fixtures, then the owner is gone;
#   3. the test binary runs as LocalSystem through a scheduled task (the runner is not LocalSystem) and launches the owner's S4U child;
#   4. the step fails when a test did not print `--- PASS` (a skip or a test that never ran) or the report lacks the expected content.
# -Cleanup removes the user, its profile, the task and the working directory (the workflow runs it with if: always()).
param([switch]$Cleanup)
$ErrorActionPreference = 'Stop'

$id = "$($env:GITHUB_RUN_ID)$($env:GITHUB_RUN_ATTEMPT)"
if ($id -notmatch '^\d{2,20}$') { $id = [string][DateTimeOffset]::UtcNow.ToUnixTimeSeconds() }
$user = "pbs4u$id"
$taskName = "PaperboatS4U$id"
$root = 'C:\ProgramData\PaperboatS4UQual'
$testName = 'TestNativeS4ULaunchWithoutOwnerSession'
$prepareName = 'TestNativeS4UPrepareOwner'
$sessionsName = 'TestNativeStartSessionsRunsAsTheUser'

function Write-ProfileDiagnostics($sid, $regUnloadOut, $removeError) {
    Write-Host "S4U-DIAG === profile diagnostics for $user $sid root=$root ==="
    try {
        Write-Host "S4U-DIAG Win32_UserProfile:"
        @(Get-CimInstance Win32_UserProfile | Where-Object SID -eq $sid) | Format-List * | Out-String | Write-Host
    } catch { Write-Host "S4U-DIAG Win32_UserProfile query failed: $_" }
    try {
        Write-Host "S4U-DIAG all Win32_UserProfile SID/Loaded/Status/LocalPath:"
        Get-CimInstance Win32_UserProfile | Select-Object SID, Loaded, Status, LocalPath | Format-Table -AutoSize | Out-String | Write-Host
    } catch { Write-Host "S4U-DIAG all profiles query failed: $_" }
    try {
        Write-Host "S4U-DIAG reg.exe query HKU:"
        (& reg.exe query HKU 2>&1 | Out-String).Trim() | Write-Host
        Write-Host "S4U-DIAG reg query exit=$LASTEXITCODE"
    } catch { Write-Host "S4U-DIAG reg query HKU failed: $_" }
    try {
        Write-Host "S4U-DIAG reg query ProfileList\$sid :"
        (& reg.exe query "HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion\ProfileList\$sid" 2>&1 | Out-String).Trim() | Write-Host
    } catch { Write-Host "S4U-DIAG ProfileList query failed: $_" }
    Write-Host "S4U-DIAG last reg unload output: $regUnloadOut"
    Write-Host "S4U-DIAG last Remove-CimInstance error: $removeError"
    try {
        Write-Host "S4U-DIAG processes under $root or owned by ${user}:"
        $found = $false
        foreach ($proc in @(Get-CimInstance Win32_Process -ErrorAction SilentlyContinue)) {
            $underRoot = ($proc.ExecutablePath -like "$root*") -or ($proc.CommandLine -like "*$root*")
            $ownerText = ''
            $isUser = $false
            try {
                $owner = $proc | Invoke-CimMethod -MethodName GetOwner -ErrorAction Stop
                $ownerText = "$($owner.Domain)\$($owner.User)"
                $isUser = ($owner.User -eq $user)
            } catch { $ownerText = "<GetOwner failed: $_>" }
            if ($underRoot -or $isUser) {
                $found = $true
                Write-Host ("S4U-DIAG proc pid={0} ppid={1} session={2} name={3} owner={4} exe={5} cmd={6}" -f $proc.ProcessId, $proc.ParentProcessId, $proc.SessionId, $proc.Name, $ownerText, $proc.ExecutablePath, $proc.CommandLine)
            }
        }
        if (-not $found) { Write-Host "S4U-DIAG no process under $root and none owned by $user" }
    } catch { Write-Host "S4U-DIAG process scan failed: $_" }
    try {
        Write-Host "S4U-DIAG remaining PaperboatS4U tasks:"
        @(Get-ScheduledTask -TaskName 'PaperboatS4U*' -ErrorAction SilentlyContinue) | Format-List TaskName, State | Out-String | Write-Host
    } catch { Write-Host "S4U-DIAG task query failed: $_" }
    Write-Host "S4U-DIAG === end profile diagnostics ==="
}

function Remove-Qualification {
    Get-ScheduledTask -TaskName 'PaperboatS4U*' -ErrorAction SilentlyContinue | ForEach-Object {
        Stop-ScheduledTask -InputObject $_ -ErrorAction SilentlyContinue
        Unregister-ScheduledTask -InputObject $_ -Confirm:$false
    }
    $account = Get-LocalUser -Name $user -ErrorAction SilentlyContinue
    if ($account) {
        $sid = $account.SID.Value
        # Stop anything still running from the qualification root (or as the throwaway user: its conhost/cmd):
        # such a process holds the loaded profile's registry keys open and blocks the unload below.
        try {
            $stoppedAny = $false
            foreach ($proc in @(Get-CimInstance Win32_Process -ErrorAction SilentlyContinue)) {
                $underRoot = ($proc.ExecutablePath -like "$root*") -or ($proc.CommandLine -like "*$root*")
                $isUser = $false
                if (-not $underRoot) {
                    try {
                        $owner = $proc | Invoke-CimMethod -MethodName GetOwner -ErrorAction Stop
                        $isUser = ($owner.User -eq $user)
                    } catch { }
                }
                if ($underRoot -or $isUser) {
                    Write-Host "S4U cleanup stopping lingering process pid=$($proc.ProcessId) ppid=$($proc.ParentProcessId) name=$($proc.Name) exe=$($proc.ExecutablePath) cmd=$($proc.CommandLine)"
                    Stop-Process -Id $proc.ProcessId -Force -ErrorAction SilentlyContinue
                    $stoppedAny = $true
                }
            }
            if ($stoppedAny) { Start-Sleep -Seconds 2 }
        } catch { Write-Host "S4U cleanup lingering-process stop failed: $_" }
        for ($try = 0; $try -lt 10; $try++) {
            $profiles = @(Get-CimInstance Win32_UserProfile | Where-Object SID -eq $sid)
            if (-not $profiles) { break }
            $profiles | Remove-CimInstance -ErrorAction SilentlyContinue
            Start-Sleep -Seconds 2
        }
        Remove-LocalUser -Name $user
        # One reg unload attempt as LocalSystem (the cleanup token's reg unload gets access denied on a
        # profile the profile service still counts as loaded; SYSTEM is the only other caller available).
        try {
            New-Item -ItemType Directory -Path $root -Force | Out-Null
            $sysOut = "$root\regunload-sys.out"
            $sysDone = "$root\regunload-sys.done"
            $sysCmd = "$root\regunload-sys.cmd"
            @(
                '@echo off',
                "reg.exe unload HKU\$sid > `"$sysOut`" 2>&1",
                "echo SID_EXIT=%ERRORLEVEL% >> `"$sysOut`"",
                "reg.exe unload HKU\${sid}_Classes >> `"$sysOut`" 2>&1",
                "echo CLASSES_EXIT=%ERRORLEVEL% >> `"$sysOut`"",
                "echo done > `"$sysDone`""
            ) | Set-Content -Path $sysCmd -Encoding ascii
            $sysAction = New-ScheduledTaskAction -Execute 'cmd.exe' -Argument "/c `"$sysCmd`""
            $sysPrincipal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
            $sysSettings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit (New-TimeSpan -Minutes 2)
            $sysTask = "${taskName}Unload"
            Register-ScheduledTask -TaskName $sysTask -Action $sysAction -Principal $sysPrincipal -Settings $sysSettings -Force | Out-Null
            try {
                Start-ScheduledTask -TaskName $sysTask
                $sysDeadline = (Get-Date).AddSeconds(90)
                while (-not (Test-Path $sysDone) -and (Get-Date) -lt $sysDeadline) { Start-Sleep -Seconds 2 }
            } finally {
                Unregister-ScheduledTask -TaskName $sysTask -Confirm:$false -ErrorAction SilentlyContinue
            }
            Write-Host "S4U cleanup SYSTEM reg unload output:"
            $sysText = Get-Content $sysOut -Raw -ErrorAction SilentlyContinue
            if ($sysText) { Write-Host $sysText }
        } catch { Write-Host "S4U cleanup SYSTEM reg unload failed: $_" }
        # A broken-away sessions process keeps its loaded profile referenced until the system unloads it after the test process ends.
        $diagRegUnload = ''
        $diagRemoveError = ''
        for ($try = 0; $try -lt 30 -and (Get-CimInstance Win32_UserProfile | Where-Object SID -eq $sid); $try++) {
            $diagRegUnload = "try=$try HKU\$sid : " + ((& reg.exe unload "HKU\$sid" 2>&1 | Out-String).Trim()) + " exit=$LASTEXITCODE"
            $diagRegUnload += " | HKU\${sid}_Classes : " + ((& reg.exe unload "HKU\${sid}_Classes" 2>&1 | Out-String).Trim()) + " exit=$LASTEXITCODE"
            $remaining = @(Get-CimInstance Win32_UserProfile | Where-Object SID -eq $sid)
            if ($try -eq 29) {
                try { $remaining | Remove-CimInstance -ErrorAction Stop }
                catch { $diagRemoveError = "try=$try type=$($_.Exception.GetType().FullName) hresult=$($_.Exception.HResult) message=$($_.Exception.Message) detail=$_" }
            } else {
                $remaining | Remove-CimInstance -ErrorAction SilentlyContinue
            }
            Start-Sleep -Seconds 2
        }
        if (Get-CimInstance Win32_UserProfile | Where-Object SID -eq $sid) {
            Write-ProfileDiagnostics $sid $diagRegUnload $diagRemoveError
            throw "profile of throwaway user $user was not removed"
        }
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
    $sessionsExe = "$bin\hostruntimecmd.test.exe"
    go test -c -tags paperboat_native_e2e -o $sessionsExe ./internal/hostruntimecmd
    if ($LASTEXITCODE) { throw 'building the sessions test failed' }
} finally { Pop-Location }
# The owner's child runs this binary: read and execute only.
icacls $bin /grant "*${sid}:(OI)(CI)RX" | Out-Null
if ($LASTEXITCODE) { throw 'icacls failed' }

# The owner prepares its fixtures in a folder it may write (the service binary's folder is protected by the test, not by this script).
$fixtures = "$root\fixtures"
New-Item -ItemType Directory -Path $fixtures -Force | Out-Null
icacls $fixtures /grant "*${sid}:(OI)(CI)M" | Out-Null
if ($LASTEXITCODE) { throw 'icacls failed' }
$credential = New-Object System.Management.Automation.PSCredential("$env:COMPUTERNAME\$user", (ConvertTo-SecureString $password -AsPlainText -Force))
$prepareOut = "$fixtures\prepare.out"
$prepareErr = "$fixtures\prepare.err"
$prepare = Start-Process -FilePath $testExe -Credential $credential -LoadUserProfile -UseNewEnvironment -WorkingDirectory $root -Wait -PassThru `
    -RedirectStandardOutput $prepareOut -RedirectStandardError $prepareErr `
    -ArgumentList @("-test.run=^$prepareName`$", '-test.v', '-test.count=1', "-s4u-owner-sid=$sid", "-s4u-fixtures=$fixtures")
$prepareText = (Get-Content $prepareOut -Raw -ErrorAction SilentlyContinue) + (Get-Content $prepareErr -Raw -ErrorAction SilentlyContinue)
Write-Host "=== $prepareName"
Write-Host $prepareText
if ($prepare.ExitCode -ne 0 -or $prepareText -notmatch "--- PASS: $prepareName \(") { throw "the owner's fixture preparation failed (exit $($prepare.ExitCode))" }
Remove-Item $prepareOut, $prepareErr -Force

$reportPath = "$root\report.json"

# One test of a binary as LocalSystem through a scheduled task; returns its output and exit code ($null when it did not finish).
function Invoke-SystemTest($exe, $test, $testArgs, $tag) {
    $log = "$root\$tag.log"
    $exitFile = "$root\$tag.exit"
    $command = "$root\$tag.cmd"
    @(
        '@echo off',
        "`"$exe`" -test.run=^$test`$ -test.v -test.count=1 -test.timeout=8m $testArgs > `"$log`" 2>&1",
        "echo %ERRORLEVEL% > `"$exitFile`""
    ) | Set-Content -Path $command -Encoding ascii
    $action = New-ScheduledTaskAction -Execute 'cmd.exe' -Argument "/c `"$command`""
    $principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
    $settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit (New-TimeSpan -Minutes 10)
    Register-ScheduledTask -TaskName "$taskName$tag" -Action $action -Principal $principal -Settings $settings | Out-Null
    Start-ScheduledTask -TaskName "$taskName$tag"
    $deadline = (Get-Date).AddMinutes(10)
    while (-not (Test-Path $exitFile) -and (Get-Date) -lt $deadline) { Start-Sleep -Seconds 2 }
    $text = if (Test-Path $log) { Get-Content $log -Raw } else { '' }
    Write-Host "=== $test"
    Write-Host $text
    $code = if (Test-Path $exitFile) { [int](Get-Content $exitFile) } else { $null }
    return @{ Text = $text; Exit = $code }
}

function Test-Verdict($result, $test, $failures) {
    if ($null -eq $result.Exit) { $failures.Add("$test did not finish") }
    elseif ($result.Exit -ne 0) { $failures.Add("$test exited $($result.Exit)") }
    if ($result.Text -match "--- SKIP: $test\b") { $failures.Add("$test skipped") }
    elseif ($result.Text -notmatch "--- PASS: $test \(") { $failures.Add("$test did not report PASS: it did not run") }
}

$failures = [Collections.Generic.List[string]]::new()
$launch = Invoke-SystemTest $testExe $testName "-s4u-owner-sid=$sid -s4u-fixtures=$fixtures -s4u-report=$reportPath" 'launch'
Test-Verdict $launch $testName $failures
# paperboatd's StartSessions for the same owner: a process that runs as the owner and logs to the service's root\logs\sessions.log.
$sessions = Invoke-SystemTest $sessionsExe $sessionsName "-s4u-owner-sid=$sid -s4u-state=$root\sessions-state" 'sessions'
Test-Verdict $sessions $sessionsName $failures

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
    $expectedChecks = 'dpapi', 'dpapi_second', 'file_secret_store', 'efs', 'git', 'network', 'proxy_setting', 'service_binary_protected', 'job_descendant'
    foreach ($name in $expectedChecks) {
        $property = $child.checks.PSObject.Properties[$name]
        if (-not $property) { $failures.Add("the child did not run check $name") }
        elseif ($property.Value) { $failures.Add("check ${name}: $($property.Value)") }
    }
    if (-not $child.descendant_pid) { $failures.Add('the child started no descendant') }
}
if ($failures.Count) { throw ("S4U launch gate failed:`n" + ($failures -join "`n")) }
Write-Host 'S4U launch gate passed: the test ran as LocalSystem and its report was verified'
