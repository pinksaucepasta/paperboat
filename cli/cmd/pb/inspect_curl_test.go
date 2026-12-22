package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// hostileValues are what a visitor can put in a header to break out of a shell's quoting.
var hostileValues = []string{
	`it's "quoted" \" & calc & echo "`, "$(touch pwned) `touch pwned` ${HOME}", `%PATH% %PATH:a=b% %% 100% ^& | > pwned <`, `!! !touch \\ \`,
	`'; touch pwned; '`, `'@ | iex; @'`, `[1-3] {a,b} * ? ~ # ( )`, "\u2019; touch pwned; \u2018 é",
}

func hostileCapture(url, value, body string) inspectorCapture {
	return inspectorCapture{Method: "POST", URL: url, RequestHeaders: map[string][]string{"X-Hostile": {value}}, RequestBody: body, RequestBytes: int64(len(body)), RequestBodyState: "complete"}
}

// The command, run by the real shell, sends exactly the captured request and does nothing else.
func TestCaptureCurlInRealShells(t *testing.T) {
	var got struct{ header, body, target string }
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		body, _ := io.ReadAll(request.Body)
		got.header, got.body, got.target = request.Header.Get("X-Hostile"), string(body), request.RequestURI
	}))
	defer server.Close()
	shells := map[string]string{"bash": "bash"}
	if runtime.GOOS == "windows" {
		shells = map[string]string{"powershell": "powershell.exe", "cmd": "cmd.exe"}
	}
	for shell, program := range shells {
		t.Run(shell, func(t *testing.T) {
			if _, err := exec.LookPath(program); err != nil {
				t.Skip(err)
			}
			for _, value := range hostileValues {
				for _, body := range []string{value, "two\r\nlines\n'@\n\ttab \x1b[201~ " + value} {
					if shell == "powershell" {
						body = strings.ReplaceAll(body, "\x1b", "")
					}
					got.header, got.body, got.target = "", "", ""
					command, err := captureCurl(hostileCapture(server.URL+"/a?q=[1-3]&x=%25PATH%25", value, body), shell)
					if err != nil {
						if shell == "cmd" && strings.Contains(err.Error(), "powershell") {
							continue
						}
						t.Fatal(err)
					}
					dir := t.TempDir()
					run := exec.Command(program)
					switch shell {
					case "powershell":
						script := filepath.Join(dir, "run.ps1")
						if err := os.WriteFile(script, []byte("\ufeff"+command+"\r\n"), 0o600); err != nil {
							t.Fatal(err)
						}
						run = exec.Command(program, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script)
					default: // typed at the prompt, as a paste is
						run.Stdin = strings.NewReader(command + "\n")
					}
					run.Dir = dir
					output, err := run.CombinedOutput()
					if err != nil {
						t.Fatalf("%s: %v\n%s\n%s", shell, err, command, output)
					}
					if got.header != strings.TrimSpace(value) || got.body != body || got.target != "/a?q=[1-3]&x=%25PATH%25" {
						t.Fatalf("%s sent %q\nwant header %q\nbody %q\n%s\n%s", shell, got, value, body, command, output)
					}
					if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
						t.Fatalf("%s ran the visitor's command:\n%s", shell, command)
					}
				}
			}
		})
	}
}

// What each shell is given for the same request, on every system.
func TestCaptureCurlQuotesPerShell(t *testing.T) {
	capture := hostileCapture("https://app.example.test/?a=1&b=2", `a"b\" & %PATH% 'x`, "one\ntwo!")
	for shell, want := range map[string]string{
		"bash": "curl -g \\\n  -X 'POST' \\\n  'https://app.example.test/?a=1&b=2' \\\n  -H 'X-Hostile: a\"b\\\" & %PATH% '\\''x' \\\n  --data-raw $'one\\ntwo\\x21'",
		"powershell": "& { $f = (New-TemporaryFile).FullName; try { [IO.File]::WriteAllText($f, @'\ngloboff\nrequest = \"POST\"\nurl = \"https://app.example.test/?a=1&b=2\"\n" +
			"header = \"X-Hostile: a\\\"b\\\\\\\" & %PATH% 'x\"\ndata-raw = \"one\\ntwo!\"\n'@); curl.exe -K $f } finally { [IO.File]::Delete($f) } }",
	} {
		if got, err := captureCurl(capture, shell); err != nil || got != want {
			t.Fatalf("%s:\n%s\nwant\n%s\n%v", shell, got, want, err)
		}
	}
	if _, err := captureCurl(capture, "cmd"); err == nil {
		t.Fatal("cmd was given a line break")
	}
	capture.RequestBody = `x\`
	got, err := captureCurl(capture, "cmd")
	want := `curl -g ^
  -X ^"POST^" ^
  ^"https://app.example.test/^?a=1^&b=2^" ^
  -H ^"X-Hostile: a\^"b\\\^" ^& ^%^PATH^%^ ^'x^" ^
  --data-raw ^"x\\^"`
	if err != nil || got != want {
		t.Fatalf("cmd:\n%s\nwant\n%s\n%v", got, want, err)
	}
	for _, shell := range curlShells {
		if _, err := captureCurl(hostileCapture("https://app.example.test/", "a", "nul\x00"), shell); err == nil {
			t.Fatalf("%s was given a NUL", shell)
		}
	}
}
