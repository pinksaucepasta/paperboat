package rootupdate

import (
	"runtime"
	"strings"
	"testing"
)

func TestCovRootUpCVersionCheckEnvScrubsTheEnvironment(t *testing.T) {
	const secretValue = "covrootupc-secret-must-not-leak"
	t.Setenv("COVROOTUPC_SECRET_SENTINEL", secretValue)
	t.Setenv("LD_PRELOAD", "/covrootupc/evil.so")
	t.Setenv("PAPERBOAT_COVROOTUPC_TOKEN", secretValue)
	t.Setenv("TEMP", "covrootupc-upper-temp")
	t.Setenv("TMP", "covrootupc-tmp")
	t.Setenv("SYSTEMROOT", "covrootupc-systemroot")
	t.Setenv("WINDIR", "covrootupc-windir")
	t.Setenv("PATH", "/covrootupc/evil-path")
	if runtime.GOOS != "windows" {
		// Unix environment names are case-sensitive, so a lowercase temp is a distinct
		// entry whose upper-cased name must still be forwarded.
		t.Setenv("temp", "covrootupc-lower-temp")
	}

	env := versionCheckEnv()
	valuesByUpperName := map[string][]string{}
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		upperName := strings.ToUpper(name)
		switch upperName {
		case "PATH", "SYSTEMROOT", "WINDIR", "TEMP", "TMP":
		default:
			t.Errorf("versionCheckEnv forwarded unexpected variable %q", name)
		}
		valuesByUpperName[upperName] = append(valuesByUpperName[upperName], value)
		if strings.Contains(entry, secretValue) {
			t.Errorf("versionCheckEnv leaked the secret value in variable %q", name)
		}
	}
	for _, leaked := range []string{"COVROOTUPC_SECRET_SENTINEL", "LD_PRELOAD", "PAPERBOAT_COVROOTUPC_TOKEN"} {
		if _, ok := valuesByUpperName[leaked]; ok {
			t.Errorf("versionCheckEnv forwarded %s", leaked)
		}
	}

	containsValue := func(upperName, want string) bool {
		for _, value := range valuesByUpperName[upperName] {
			if value == want {
				return true
			}
		}
		return false
	}
	for upperName, want := range map[string]string{
		"TEMP":       "covrootupc-upper-temp",
		"TMP":        "covrootupc-tmp",
		"SYSTEMROOT": "covrootupc-systemroot",
		"WINDIR":     "covrootupc-windir",
	} {
		if !containsValue(upperName, want) {
			t.Errorf("versionCheckEnv did not forward %s=%q; got %v", upperName, want, valuesByUpperName[upperName])
		}
	}

	if runtime.GOOS != "windows" {
		if !containsValue("TEMP", "covrootupc-lower-temp") {
			t.Errorf("versionCheckEnv did not forward lowercase temp; TEMP values = %v", valuesByUpperName["TEMP"])
		}
		if got := valuesByUpperName["PATH"]; len(got) != 1 || got[0] != "/usr/sbin:/usr/bin:/sbin:/bin" {
			t.Errorf("unix PATH values = %v, want exactly the fixed system PATH", got)
		}
	} else {
		if got := valuesByUpperName["PATH"]; len(got) != 1 || got[0] != "/covrootupc/evil-path" {
			t.Errorf("windows PATH values = %v, want the inherited PATH forwarded verbatim", got)
		}
	}
}
