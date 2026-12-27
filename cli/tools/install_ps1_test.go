package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakePB answers like pb for the calls the PowerShell installer makes and logs each one.
const fakePB = "#!/bin/sh\necho \"pb $*\" >> \"$FAKE_LOG\"\n" +
	"case \"$1\" in\n" +
	"install) if [ -n \"$FAKE_INSTALL_ERROR\" ]; then printf '{\"ok\":false,\"error\":{\"message\":\"%s\",\"support_reference\":\"support_00000000-0000-4000-8000-000000000000\",\"cause\":\"private fixture detail\"}}' \"$FAKE_INSTALL_ERROR\"; exit 2; fi\n" +
	"  printf '{\"ok\":true,\"data\":{\"executable\":\"%s\"}}' \"$FAKE_PB\" ;;\n" +
	"reset) printf '{\"ok\":true,\"data\":{\"resume\":false,\"executable\":\"\"}}' ;;\n" +
	"esac\n"

func findPwsh(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"pwsh", "powershell"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	t.Skip("PowerShell not installed")
	return ""
}

// windowsRelease is a signed fake release holding both Windows products.
func windowsRelease(t *testing.T) *fakeRelease {
	t.Helper()
	r := newFakeRelease(t, "Linux", "x86_64", "pb-windows-amd64.exe", fakePB)
	r.addAsset(t, "pb-windows-arm64.exe", fakePB)
	return r
}

// runWindowsInstaller runs install.ps1 in real PowerShell with GitHub replaced by the fake release. It returns the calls
// the fake pb and the fake downloads saw, one per line, and the installer's own error.
func runWindowsInstaller(t *testing.T, r *fakeRelease, noSSHKeygen bool, env ...string) (calls []string, output string, runErr error) {
	t.Helper()
	shell := findPwsh(t)
	if runtime.GOOS == "windows" {
		t.Skip("the fake pb is a shell script; the Windows path is checked on a Windows machine")
	}
	log := filepath.Join(r.root, "calls")
	pb := filepath.Join(r.root, "pb")
	if err := os.WriteFile(pb, []byte(fakePB), 0o755); err != nil {
		t.Fatal(err)
	}
	harness := filepath.Join(r.root, "harness.ps1")
	script := "function Invoke-WebRequest { param([string]$Uri, [string]$OutFile, [switch]$UseBasicParsing, $TimeoutSec, $MaximumRedirection, $Method)\n" +
		"  Add-Content -LiteralPath $env:FAKE_LOG -Value ('download ' + $Uri)\n" +
		"  if ($Uri -eq ('https://github.com/' + $env:PB_REPO + '/releases/latest')) {\n" +
		"    $resolved = [uri]('https://github.com/' + $env:PB_REPO + '/releases/tag/' + $env:FAKE_LATEST)\n" +
		"    return [pscustomobject]@{ BaseResponse = [pscustomobject]@{ ResponseUri = $resolved } } }\n" +
		"  $parts = $Uri -split '/'\n" +
		"  $source = Join-Path (Join-Path $env:FAKE_RELEASES $parts[-2]) $parts[-1]\n" +
		"  if (-not (Test-Path -LiteralPath $source)) { throw ('404 ' + $Uri) }\n" +
		"  Copy-Item -LiteralPath $source -Destination $OutFile; if ($OutFile -like '*pb-windows-*') { & chmod 0755 $OutFile } }\n" +
		"function Unblock-File { param($LiteralPath) }\n" +
		"function Get-ItemProperty { param($LiteralPath, $Name) [pscustomobject]@{ CurrentBuildNumber = $(if ($env:FAKE_WINDOWS_BUILD) { $env:FAKE_WINDOWS_BUILD } else { '26100' }) } }\n" +
		"$ErrorActionPreference = 'Stop'\n"
	if noSSHKeygen {
		script += "$env:PATH = '" + filepath.Join(r.root, "empty") + "'\n"
	}
	// pwsh on Linux is not Windows: the installer's OS guard (checked by its own test) is cut out so its download logic runs here.
	script += "$text = (Get-Content -Raw -LiteralPath '" + r.powershell + "') -replace '(?m)^if \\(\\$PSVersionTable\\.PSEdition -eq ''Core'' -and -not \\$IsWindows\\).*$', ''\n$text = $text -replace '(?m)^  \\$principal = .*$', '' -replace '(?m)^  if \\(-not \\$principal\\.IsInRole.*$', ''\nInvoke-Expression $text\n"
	if err := os.WriteFile(harness, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(r.root, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The installer verifies through cmd.exe /c "<command line>"; on this host a wrapper runs the line with sh, stripping the
	// outer quotes the way cmd does.
	comspec := filepath.Join(r.root, "cmd")
	if err := os.WriteFile(comspec, []byte("#!/bin/sh\nshift\nline=\"$*\"\nline=${line#\\\"}\nline=${line%\\\"}\nexec sh -c \"$line\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(shell, "-NoLogo", "-NoProfile", "-NonInteractive", "-File", harness)
	command.Env = append(os.Environ(), "ComSpec="+comspec, "FAKE_LOG="+log, "FAKE_PB="+pb, "FAKE_RELEASES="+r.releases, "FAKE_LATEST="+r.version, "PB_REPO="+fakeRepo,
		"PB_TOKEN=", "PB_RECIPE=", "PB_VERSION=", "PB_NAME=", "TMPDIR="+r.root)
	command.Env = append(command.Env, env...)
	out, err := command.CombinedOutput()
	data, _ := os.ReadFile(log)
	return strings.Split(strings.TrimSpace(string(data)), "\n"), string(out), err
}

func TestInstallPowerShellDownloadsVerifiesInstallsAndLogsIn(t *testing.T) {
	r := windowsRelease(t)
	calls, out, err := runWindowsInstaller(t, r, false)
	if err != nil {
		t.Fatalf("installer failed: %v\n%s", err, out)
	}
	want := []string{
		"download https://github.com/" + fakeRepo + "/releases/latest",
		"download https://github.com/" + fakeRepo + "/releases/download/" + fakeVersion + "/SHA256SUMS",
		"download https://github.com/" + fakeRepo + "/releases/download/" + fakeVersion + "/SHA256SUMS.sig",
	}
	for i, line := range want {
		if calls[i] != line {
			t.Fatalf("call %d = %q, want %q\nall: %q", i, calls[i], line, calls)
		}
	}
	joined := strings.Join(calls, "\n")
	if !strings.Contains(joined, "/releases/download/"+fakeVersion+"/pb-windows-") || !strings.Contains(joined, "pb install --json") || !strings.Contains(joined, "pb login") {
		t.Fatalf("calls lack the product download, install or login: %q", calls)
	}
	if strings.Index(joined, "pb install") > strings.Index(joined, "pb login") {
		t.Fatalf("login ran before install: %q", joined)
	}
	// G-33: every wait shows a step; with output redirected the lines carry no control characters.
	for _, step := range []string{"Finding the latest Paperboat release...", "Downloading the signed checksums of release " + fakeVersion + "...", "Verifying the release signature...", "Downloading pb-windows-", "Installing pb..."} {
		if !strings.Contains(out, step) {
			t.Fatalf("output lacks the step %q:\n%s", step, out)
		}
	}
	if strings.Count(out, "  ok (") < 5 || strings.ContainsAny(out, "\r\x1b") {
		t.Fatalf("redirected step output is not plain: %q", out)
	}
}

func TestInstallPowerShellPinnedVersionSkipsTheLatestLookup(t *testing.T) {
	r := windowsRelease(t)
	calls, out, err := runWindowsInstaller(t, r, false, "PB_VERSION="+fakeVersion, "FAKE_LATEST=2030.01.01.1")
	if err != nil || strings.Contains(strings.Join(calls, "\n"), "/releases/latest") {
		t.Fatalf("pinned install: %v %q\n%s", err, calls, out)
	}
}

func TestInstallPowerShellJoinsTheServerPBServerNames(t *testing.T) {
	r := windowsRelease(t)
	calls, out, err := runWindowsInstaller(t, r, false, "PB_SERVER=https://api.example.test")
	joined := strings.Join(calls, "\n")
	if err != nil || !strings.Contains(joined, "pb install --json --server https://api.example.test") || !strings.Contains(joined, "pb login --server https://api.example.test") {
		t.Fatalf("%v %q\n%s", err, calls, out)
	}
	if _, out, err := runWindowsInstaller(t, windowsRelease(t), false, "PB_SERVER=https://api.example.test/ x"); err == nil || !strings.Contains(out, "PB_SERVER must be") {
		t.Fatalf("a malformed address: %v\n%s", err, out)
	}
}

func TestInstallPowerShellRefusesBytesThatMissTheSignedDigest(t *testing.T) {
	r := windowsRelease(t)
	write(t, r.file("pb-windows-amd64.exe"), strings.Replace(fakePB, "echo", "ech0", 1), 0o755)
	write(t, r.file("pb-windows-arm64.exe"), strings.Replace(fakePB, "echo", "ech0", 1), 0o755)
	calls, out, err := runWindowsInstaller(t, r, false)
	if err == nil || !strings.Contains(out, "does not match its signed checksum") {
		t.Fatalf("tampered download was accepted: %v\n%s", err, out)
	}
	for _, call := range calls {
		if strings.HasPrefix(call, "pb ") {
			t.Fatalf("tampered binary was executed: %q", calls)
		}
	}
}

// Nothing is trusted before the signature verifies: no product is downloaded and pb never runs.
func TestInstallPowerShellRefusesAReleaseWhoseSignatureIsWrong(t *testing.T) {
	for name, damage := range map[string]func(*testing.T, *fakeRelease){
		"sums edited after signing": func(t *testing.T, r *fakeRelease) {
			body, _ := os.ReadFile(r.file("SHA256SUMS"))
			write(t, r.file("SHA256SUMS"), strings.Replace(string(body), "0", "1", 1), 0o644)
		},
		"signed for another release": func(t *testing.T, r *fakeRelease) {
			older := filepath.Join(r.releases, "2026.11.01.0")
			if err := os.MkdirAll(older, 0o755); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(older, "pb-windows-amd64.exe"), fakePB, 0o755)
			write(t, filepath.Join(older, "pb-windows-arm64.exe"), fakePB, 0o755)
			r.sign(t, "2026.11.01.0", "")
			for _, file := range []string{"SHA256SUMS", "SHA256SUMS.sig"} {
				body, _ := os.ReadFile(filepath.Join(older, file))
				write(t, r.file(file), string(body), 0o644)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := windowsRelease(t)
			damage(t, r)
			calls, out, err := runWindowsInstaller(t, r, false)
			if err == nil || !(strings.Contains(out, "release signature on SHA256SUMS is not valid") || strings.Contains(out, "signed for a different release")) {
				t.Fatalf("a wrong release was accepted: %v\n%s", err, out)
			}
			for _, call := range calls {
				if strings.HasPrefix(call, "pb ") || strings.Contains(call, "/pb-windows-") {
					t.Fatalf("the product was fetched or run before the signature was trusted: %q", calls)
				}
			}
		})
	}
}

func TestInstallPowerShellStopsWhenSshKeygenIsMissing(t *testing.T) {
	r := windowsRelease(t)
	calls, out, err := runWindowsInstaller(t, r, true)
	if err == nil || !strings.Contains(out, "ssh-keygen is required to verify the release signature") {
		t.Fatalf("missing ssh-keygen was not refused: %v\n%s", err, out)
	}
	for _, call := range calls {
		if strings.HasPrefix(call, "pb ") || strings.Contains(call, "/pb-windows-") {
			t.Fatalf("nothing may be downloaded or run without verification: %q", calls)
		}
	}
}

func TestInstallPowerShellRefusesAMalformedRecipeTokenAndABadRepository(t *testing.T) {
	r := windowsRelease(t)
	for env, want := range map[string]string{
		"PB_RECIPE=pbr_short":    "PB_RECIPE is not a recipe token",
		"PB_REPO=not a repo":     "PB_REPO must look like owner/repo",
		"PB_VERSION=latest-ish":  "is not a release version",
		"PB_VERSION=2026.11.18":  "is not a release version",
		"PB_VERSION=2026.11.018": "is not a release version",
	} {
		_, out, err := runWindowsInstaller(t, r, false, env)
		if err == nil || !strings.Contains(out, want) {
			t.Fatalf("%s: err=%v\n%s", env, err, out)
		}
	}
}

func TestInstallPowerShellResetsWithYes(t *testing.T) {
	script, err := os.ReadFile("install.ps1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(script), "& $download 'reset' '--yes'") || strings.Contains(string(script), "'--hostname'") {
		t.Fatal("the installer does not reset with --yes")
	}
}

// The PowerShell one-liner pasted on macOS or Linux (pwsh) stops before it downloads anything and says which command is for that machine.
func TestInstallPowerShellRefusesANonWindowsHostBeforeDownloading(t *testing.T) {
	text, err := os.ReadFile("install.ps1")
	if err != nil {
		t.Fatal(err)
	}
	guard := strings.Index(string(text), "-not $IsWindows")
	download := strings.Index(string(text), "Download-HttpsFile ")
	if guard < 0 || download < 0 || guard > download || !strings.Contains(string(text), "macOS and Linux paste the curl command") {
		t.Fatalf("guard at %d, first download at %d", guard, download)
	}
}

// Run for real under pwsh on macOS or Linux, the one-liner stops with the message and downloads nothing.
func TestInstallPowerShellOnANonWindowsHostSaysWhichCommandToUse(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the guard is for macOS and Linux hosts")
	}
	shell, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("pwsh not installed")
	}
	out, err := exec.Command(shell, "-NoLogo", "-NoProfile", "-NonInteractive", "-File", "install.ps1").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "this command is for Windows") || strings.Contains(string(out), "Download") {
		t.Fatalf("pwsh on this host: err %v, output %q", err, out)
	}
}

// A recipe install pairs through the same path as a token install, named by PB_NAME (the Windows recipe row gave the
// machine the computer's hostname). The administrator check is cut out above: pwsh on Linux has no Windows principal.
func TestInstallPowerShellRecipeInstallPairsWithPBName(t *testing.T) {
	r := windowsRelease(t)
	calls, out, err := runWindowsInstaller(t, r, false, "PB_RECIPE=pbr_"+strings.Repeat("a", 63), "PB_NAME=Runner-7")
	if err != nil {
		t.Fatalf("installer failed: %v\n%s", err, out)
	}
	if joined := strings.Join(calls, "\n"); !strings.Contains(joined, "pb pair --name runner-7") {
		t.Fatalf("recipe pair did not get PB_NAME: %q", calls)
	}
}

// Without PB_NAME a recipe install lets pb pair choose the name (the token path writes a Windows ACL, so it is checked
// on Windows machines): COMPUTERNAME is cut to 15 characters and can end in
// a hyphen, which pairing refuses. An invalid PB_NAME (here one that would add arguments under Windows PowerShell 5.1)
// is refused before anything is downloaded, without echoing it.
func TestInstallPowerShellRecipeNameDefaultsAndRefusesABadPBNameFirst(t *testing.T) {
	r := windowsRelease(t)
	calls, out, err := runWindowsInstaller(t, r, false, "PB_RECIPE=pbr_"+strings.Repeat("a", 63), "COMPUTERNAME=MY-LONG-HOST-0-")
	if err != nil || calls[len(calls)-1] != "pb pair" {
		t.Fatalf("recipe without PB_NAME: %v %q\n%s", err, calls, out)
	}
	for _, bad := range []string{`box" --server https://other.example "`, "-box", "box-", "b_x", strings.Repeat("a", 64)} {
		calls, out, err := runWindowsInstaller(t, windowsRelease(t), false, "PB_RECIPE=pbr_"+strings.Repeat("a", 63), "PB_NAME="+bad)
		if err == nil || !strings.Contains(out, "PB_NAME is not a valid machine name") || strings.Contains(out, "other.example") || strings.Join(calls, "") != "" {
			t.Fatalf("PB_NAME=%q: err=%v calls=%q\n%s", bad, err, calls, out)
		}
	}
}

// G-33, release 2026.12.01.1: in a person's interactive Windows PowerShell 5.1, PSReadLine 2.0.0 shadows RuntimeInformation and
// OSArchitecture is empty, so the one-liner refused every amd64 machine. The architecture comes from the environment first
// (PROCESSOR_ARCHITEW6432 for 32-bit PowerShell on 64-bit Windows), RuntimeInformation only as a fallback.
func TestInstallPowerShellArchitectureNeverDependsOnRuntimeInformationAlone(t *testing.T) {
	text, err := os.ReadFile("install.ps1")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(text), "OSArchitecture -eq") {
		t.Fatal("install.ps1 still decides the architecture from RuntimeInformation alone")
	}
	start := strings.Index(string(text), "function Get-PaperboatArch")
	end := strings.Index(string(text[start:]), "\n}\n")
	if start < 0 || end < 0 {
		t.Fatal("install.ps1 has no Get-PaperboatArch")
	}
	fn := string(text[start : start+end+3])
	cases := []struct{ wow, native, runtime, want string }{
		{"", "AMD64", "", "amd64"},    // interactive PS 5.1: RuntimeInformation empty
		{"", "AMD64", "X64", "amd64"}, // headless
		{"AMD64", "x86", "", "amd64"}, // 32-bit PowerShell on 64-bit Windows
		{"", "ARM64", "", "arm64"},
		{"ARM64", "x86", "", "arm64"}, // x86 emulation on ARM64
		{"", "", "X64", "amd64"},      // no environment: RuntimeInformation fallback
		{"", "", "Arm64", "arm64"},
		{"", "x86", "X86", "none"},
		{"", "", "", "none"},
	}
	script := fn + "\n"
	for _, c := range cases {
		script += "$r = Get-PaperboatArch '" + c.wow + "' '" + c.native + "' '" + c.runtime + "'; if ($r) { Write-Output $r } else { Write-Output 'none' }\n"
	}
	out, err := exec.Command(findPwsh(t), "-NoProfile", "-NonInteractive", "-Command", script).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	got := strings.Fields(string(out))
	if len(got) != len(cases) {
		t.Fatalf("output %q", out)
	}
	for i, c := range cases {
		if got[i] != c.want {
			t.Errorf("Get-PaperboatArch(%q, %q, %q) = %s, want %s", c.wow, c.native, c.runtime, got[i], c.want)
		}
	}
}

// G-33: install.ps1 showed nothing for 17 s on a console. Invoke-PaperboatStep spins with the step and elapsed seconds on a
// console and prints plain "still waiting" lines without one, as install.sh does, and a failed step says so and rethrows.
func TestInstallPowerShellStepShowsLiveProgress(t *testing.T) {
	shell := findPwsh(t)
	text, err := os.ReadFile("install.ps1")
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(string(text), "function Invoke-PaperboatStep")
	end := strings.Index(string(text[start:]), "\n}\n")
	if start < 0 || end < 0 {
		t.Fatal("install.ps1 has no Invoke-PaperboatStep")
	}
	fn := string(text[start : start+end+3])
	run := func(tty, body string) (string, error) {
		command := exec.Command(shell, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "$ErrorActionPreference = 'Stop'\n"+fn+"\n"+body)
		command.Env = append(os.Environ(), "PB_INSTALL_STEP_TTY="+tty, "PB_INSTALL_STEP_EVERY=1")
		out, err := command.CombinedOutput()
		// WriteLine ends lines with CRLF on Windows; a bare CR is still caught below.
		return strings.ReplaceAll(string(out), "\r\n", "\n"), err
	}
	out, err := run("0", "$v = Invoke-PaperboatStep 'Downloading pb' { Start-Sleep -Milliseconds 2600; 'value' }; [Console]::Out.WriteLine('got ' + $v)")
	if err != nil || !strings.Contains(out, "Downloading pb...\n") || !strings.Contains(out, "  still waiting (1s)\n") || !strings.Contains(out, "  still waiting (2s)\n") ||
		!strings.Contains(out, "  ok (") || !strings.Contains(out, "got value") || strings.ContainsAny(out, "\r\x1b") {
		t.Fatalf("redirected: err %v, output %q", err, out)
	}
	out, err = run("1", "Invoke-PaperboatStep 'Downloading pb' { Start-Sleep -Milliseconds 1300 } | Out-Null")
	if err != nil || !strings.Contains(out, "\r\x1b[2K  [") || !strings.Contains(out, "] Downloading pb (0s)") || !strings.Contains(out, "Downloading pb (1s)") || !strings.Contains(out, "\r\x1b[2K  [ok] Downloading pb (") {
		t.Fatalf("console: err %v, output %q", err, out)
	}
	out, err = run("0", "Invoke-PaperboatStep 'Verifying' { throw 'bad signature' }")
	if err == nil || !strings.Contains(out, "  failed (0s)") || !strings.Contains(out, "bad signature") {
		t.Fatalf("failure: err %v, output %q", err, out)
	}
}

// Windows 10 and Server 2019 are refused before anything is downloaded or run, with pb's own message.
// Mutation that fails it: the build check removed or moved after the first download.
func TestInstallPowerShellRefusesWindowsOlderThanServer2022BeforeDownloading(t *testing.T) {
	r := windowsRelease(t)
	calls, out, err := runWindowsInstaller(t, r, false, "FAKE_WINDOWS_BUILD=19045")
	if err == nil || !strings.Contains(out, "Paperboat needs Windows 11, or Windows Server 2022 or newer. This computer runs build 19045.") {
		t.Fatalf("installer on build 19045: %v\n%s", err, out)
	}
	if joined := strings.Join(calls, "\n"); strings.TrimSpace(joined) != "" {
		t.Fatalf("the installer downloaded or ran pb on an unsupported Windows: %q", calls)
	}
}

// A pb install refusal reaches the user as pb's own message, not only its exit code.
// Mutation that fails it: Invoke-PaperboatInstall ignoring the JSON error on a non-zero exit, or its support reference.
func TestInstallPowerShellShowsPbInstallsOwnRefusal(t *testing.T) {
	r := windowsRelease(t)
	_, out, err := runWindowsInstaller(t, r, false, "FAKE_INSTALL_ERROR=Paperboat is still being removed")
	if err == nil || !strings.Contains(out, "pb install failed: Paperboat is still being removed (support reference: support_00000000-0000-4000-8000-000000000000)") ||
		strings.Contains(out, "private fixture detail") {
		t.Fatalf("installer with a refusing pb install: %v\n%s", err, out)
	}
}

// PB_NO_MENU_BAR=1 reaches pb install as --no-menu-bar.
func TestInstallPowerShellPassesNoMenuBar(t *testing.T) {
	r := windowsRelease(t)
	calls, out, err := runWindowsInstaller(t, r, false, "PB_NO_MENU_BAR=1")
	if err != nil {
		t.Fatalf("installer failed: %v\n%s", err, out)
	}
	if joined := strings.Join(calls, "\n"); !strings.Contains(joined, "pb install --json --no-menu-bar") {
		t.Fatalf("pb install did not get --no-menu-bar: %q", calls)
	}
}
