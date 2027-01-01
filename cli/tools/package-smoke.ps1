# Build the official Windows release executable and smoke-test it. The release workflow runs it at a tag and test.yml on every commit (with a
# placeholder endpoint and a DSN of the right shape), on a clean elevated runner, so a package that cannot be built or started fails the commit.
#   cli/tools/package-smoke.ps1 -Arch amd64|arm64 -Version VERSION -ServerUrl URL     (SENTRY_DSN and GITHUB_SHA in the environment)
param(
  [Parameter(Mandatory)][ValidateSet('amd64', 'arm64')][string]$Arch,
  [Parameter(Mandatory)][string]$Version,
  [Parameter(Mandatory)][string]$ServerUrl
)
$ErrorActionPreference = 'Stop'
Set-Location (Split-Path -Parent $PSScriptRoot) # cli/
$output = Join-Path (Get-Location) "dist\pb-windows-$Arch.exe"
New-Item -ItemType Directory -Force -Path (Split-Path -Parent $output) | Out-Null
$env:CGO_ENABLED = '0'
$env:GOOS = 'windows'
$env:GOARCH = $Arch
if ($env:SENTRY_DSN -cnotmatch '\Ahttps://[A-Za-z0-9]+@[A-Za-z0-9.-]+(:[0-9]+)?/[0-9]+\z') { throw 'Official candidate requires a valid HTTPS SENTRY_DSN.' }
$ldflags = "-s -w -X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.DefaultSentryDSN=$env:SENTRY_DSN -X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.DefaultSentryRelease=paperboat:$Version -X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.Distribution=official -X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.Version=$Version -X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.Commit=$env:GITHUB_SHA -X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.ProtocolVersion=1 -X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.DefaultServerURL=$ServerUrl -X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.DefaultReleaseURL=$ServerUrl"
& go run ./tools/mkwinres -arch $Arch -out "cmd/pb/windows_manifest_windows_$Arch.syso" -version $Version
if ($LASTEXITCODE -ne 0) { throw 'Windows resource generation failed.' }
# The menu bar app rides inside pb.exe (internal/traybin, -tags traybundle): a GUI program, built first.
& go run ./tools/mkwinres -tray -arch $Arch -out "cmd/pb-tray/winres_windows_$Arch.syso" -version $Version
if ($LASTEXITCODE -ne 0) { throw 'Menu bar app resource generation failed.' }
& go build -buildvcs=false -trimpath -ldflags "-s -w -H=windowsgui" -o internal/traybin/pb-tray ./cmd/pb-tray
if ($LASTEXITCODE -ne 0) { throw 'Menu bar app build failed.' }
# The licence texts of what is linked in (`pb version --licenses`). -goos and -goarch name the target: go run itself builds for this machine.
$env:GOOS = ''; $env:GOARCH = ''
& go run github.com/pinksaucepasta/paperboat/shared/notices/gen -goos windows -goarch $Arch -extra 'upstream/licenses/*' -o ../shared/notices/notices.txt.gz ./cmd/pb ./cmd/pb-tray
if ($LASTEXITCODE -ne 0) { throw 'Licence notices generation failed.' }
$env:GOOS = 'windows'; $env:GOARCH = $Arch
& go build -buildvcs=false -trimpath -tags 'traybundle,notices' -ldflags $ldflags -o $output ./cmd/pb
if ($LASTEXITCODE -ne 0) { throw 'Unified Windows candidate build failed.' }
$info = (Get-Item $output).VersionInfo
if ($info.FileDescription -ne 'Paperboat' -or $info.ProductName -ne 'Paperboat' -or $info.OriginalFilename -ne 'pb.exe') { throw "pb.exe version info is not Paperboat: $($info.FileDescription) / $($info.ProductName) / $($info.OriginalFilename)" }

if (-not (Test-Path -LiteralPath $output -PathType Leaf)) { throw 'Windows candidate is missing.' }
$versionOutput = (& $output --version 2>&1 | Out-String)
if ($LASTEXITCODE -ne 0) { throw 'Windows candidate failed its version smoke test.' }
$versionMatches = [regex]::Matches($versionOutput, 'Version[\t ]+[0-9A-Za-z._-]+')
$expectedVersionLine = "Version $Version"
if ($versionMatches.Count -ne 1 -or $versionMatches[0].Value -ne $expectedVersionLine) {
  throw "Windows candidate reported an unexpected version (want $Version): $versionOutput"
}
