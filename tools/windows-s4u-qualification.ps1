# Windows logged-out S4U qualification (cli/internal/hostruntime/service/s4u_qualification_windows_test.go, tag paperboat_native_e2e).
# Proves Paperboat works while nobody is signed in: a LocalSystem service starts a workload as the enrolled owner through S4U and the
# owner's DPAPI/FileSecretStore/EFS/Git/network all work. Runs in a GitHub Windows runner step (elevated administrator, console session) from the
# repository root: .github/workflows/test.yml job `s4u`.
#   1. a throwaway local user with a random password (masked, never printed, piped to the test as UTF-16 on stdin);
#   2. phase one runs as that owner under LogonUser impersonation (the test process itself stays the runner);
#   3. phase two is the logged-out part: a LocalSystem service launches the owner workload through S4U.
# Every test must print `--- PASS`: a skip or a test that never ran fails the step, and so does a report file without the expected content.
# -Cleanup removes the user, its profile, the service and the working directory (the workflow runs it with if: always()).
param([switch]$Cleanup)
$ErrorActionPreference = 'Stop'

$id = "$($env:GITHUB_RUN_ID)$($env:GITHUB_RUN_ATTEMPT)"
if ($id -notmatch '^\d{2,20}$') { $id = [string][DateTimeOffset]::UtcNow.ToUnixTimeSeconds() }
$user = "pbs4u$id"
$root = 'C:\ProgramData\PaperboatS4UQual'

function Remove-Qualification {
    foreach ($service in @(Get-Service -Name 'PaperboatS4U*' -ErrorAction SilentlyContinue)) {
        Stop-Service -Name $service.Name -Force -ErrorAction SilentlyContinue
        sc.exe delete $service.Name | Out-Null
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
    if (Get-Service -Name 'PaperboatS4U*' -ErrorAction SilentlyContinue) { throw 'a PaperboatS4U service was not removed' }
}

if ($Cleanup) { Remove-Qualification; Write-Host "removed throwaway user $user, its profile, the service and $root"; return }

# The password exists only in this process: masked first, then given to New-LocalUser and to the test's stdin.
$alphabet = [char[]]'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789'
$random = New-Object byte[] 24
[Security.Cryptography.RandomNumberGenerator]::Fill($random)
$password = (-join ($random | ForEach-Object { $alphabet[$_ % $alphabet.Length] })) + 'aZ9!'
Write-Host "::add-mask::$password"

Remove-Qualification
New-Item -ItemType Directory -Path $root | Out-Null
$account = New-LocalUser -Name $user -Password (ConvertTo-SecureString $password -AsPlainText -Force) -PasswordNeverExpires -AccountNeverExpires
Add-LocalGroupMember -Group (Get-LocalGroup -SID 'S-1-5-32-545') -Member $user
$sid = $account.SID.Value
Write-Host "throwaway owner $env:COMPUTERNAME\$user $sid"

# fixture: the future LocalSystem executable, owned by administrators; the owner may read and execute it, nothing else.
$fixtureDir, $bin, $report, $temp = 'fixture', 'bin', 'report', 'tmp' | ForEach-Object { Join-Path $root $_ }
$fixtureDir, $bin, $report, $temp | ForEach-Object { New-Item -ItemType Directory -Path $_ | Out-Null }
Push-Location cli
try {
    $env:CGO_ENABLED = '0'
    go build -trimpath -o "$fixtureDir\s4u-fixture.exe" ./internal/hostruntime/service/testdata/s4u-fixture
    if ($LASTEXITCODE) { throw 'building the S4U fixture failed' }
    go test -c -tags paperboat_native_e2e -o "$bin\service.test.exe" ./internal/hostruntime/service
    if ($LASTEXITCODE) { throw 'building the qualification test failed' }
} finally { Pop-Location }
function Set-Acl-Of([string]$path, [string]$ownerRights) {
    icacls $path /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' "*${sid}:(OI)(CI)$ownerRights" | Out-Null
    if ($LASTEXITCODE) { throw "icacls $path failed" }
}
Set-Acl-Of $fixtureDir 'RX'
Set-Acl-Of $report 'M'
Set-Acl-Of $temp 'M'
$fixture = "$fixtureDir\s4u-fixture.exe"
$digest = (Get-FileHash -Algorithm SHA256 $fixture).Hash.ToLowerInvariant()

$reportPath = "$report\s4u-report.json"
$serviceName = "PaperboatS4UDPAPI-$id"
$environment = @{
    PAPERBOAT_WINDOWS_E2E_S4U_FIXTURE        = $fixture
    PAPERBOAT_WINDOWS_E2E_S4U_FIXTURE_SHA256 = $digest
    PAPERBOAT_WINDOWS_E2E_S4U_OWNER_SID      = $sid
    PAPERBOAT_WINDOWS_E2E_S4U_REPORT_PATH    = $reportPath
    PAPERBOAT_WINDOWS_E2E_S4U_SERVICE_NAME   = $serviceName
    PAPERBOAT_WINDOWS_E2E_S4U_OWNER_ACCOUNT  = "$env:COMPUTERNAME\$user"
    TEMP = $temp; TMP = $temp
}

$failures = [Collections.Generic.List[string]]::new()
function Invoke-QualificationTest([string]$name, [bool]$withPassword) {
    $start = [Diagnostics.ProcessStartInfo]::new("$bin\service.test.exe")
    foreach ($argument in "-test.run=^$name`$", '-test.v', '-test.count=1', '-test.timeout=10m') { $start.ArgumentList.Add($argument) }
    $start.WorkingDirectory = $report # phase one requires its working directory to be the report directory
    $start.UseShellExecute = $false
    $start.RedirectStandardInput = $true
    $start.RedirectStandardOutput = $true
    $start.RedirectStandardError = $true
    foreach ($key in $environment.Keys) { $start.Environment[$key] = $environment[$key] }
    $process = [Diagnostics.Process]::Start($start)
    $stdout = $process.StandardOutput.ReadToEndAsync()
    $stderr = $process.StandardError.ReadToEndAsync()
    if ($withPassword) {
        $bytes = [Text.Encoding]::Unicode.GetBytes($password)
        $process.StandardInput.BaseStream.Write($bytes, 0, $bytes.Length)
        [Array]::Clear($bytes, 0, $bytes.Length)
    }
    $process.StandardInput.Close()
    if (-not $process.WaitForExit(12 * 60 * 1000)) { $process.Kill($true); $failures.Add("$name timed out"); return }
    $text = $stdout.Result + $stderr.Result
    Write-Host "=== $name (exit $($process.ExitCode))"
    Write-Host $text
    if ($process.ExitCode -ne 0) { $failures.Add("$name exited $($process.ExitCode)") }
    if ($text -match "--- SKIP: $name\b") { $failures.Add("$name skipped") }
    elseif ($text -notmatch "--- PASS: $name \(") { $failures.Add("$name did not report PASS: it did not run") }
}

# Phase one needs the owner's password; every logged-out phase needs the owner to have no session.
Invoke-QualificationTest 'TestNativePrepareS4UDPAPIQualification' $true
Invoke-QualificationTest 'TestNativeOwnerCannotMutateS4UFixture' $true
Invoke-QualificationTest 'TestNativeLoggedOutS4UDPAPIQualification' $false
Invoke-QualificationTest 'TestNativeLoggedOutS4UFileSecretQualification' $false
Invoke-QualificationTest 'TestNativeLoggedOutS4UQualification' $false

# The service's own report is the evidence the owner workload ran with no session: it must exist with the expected content.
if (-not (Test-Path $reportPath)) { $failures.Add("report $reportPath does not exist") }
else {
    $json = Get-Content $reportPath -Raw
    Write-Host "=== report $reportPath"
    Write-Host $json
    $record = $json | ConvertFrom-Json
    if ($record.schema -ne 'paperboat.windows-s4u-qualification/v1') { $failures.Add('report schema') }
    if ($record.owner_sid -ne $sid) { $failures.Add('report owner_sid is not the throwaway owner') }
    if ($record.session_id -ne 0) { $failures.Add('report session_id is not 0') }
    foreach ($name in 'dpapi', 'dpapi_second_credential', 'file_secret_store', 'efs', 'git', 'network') {
        if ($record.limitations.$name.status -ne 'pass') { $failures.Add("report limitation $name is $($record.limitations.$name.status)") }
    }
}
if ($failures.Count) { throw ("S4U qualification failed:`n" + ($failures -join "`n")) }
Write-Host 'S4U qualification passed: 5 of 5 tests ran, report verified'
