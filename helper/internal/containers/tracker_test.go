package containers

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPrepareTracker(t *testing.T) {
	dir := t.TempDir()
	ca := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(ca, []byte("authority"), 0o600); err != nil {
		t.Fatal(err)
	}
	connection := "postgres://glitchtip:pw@db.example.test:5432/glitchtip?sslmode=verify-full&sslrootcert=" + ca
	if _, err := LoadTrackerKeys(dir, false); err != nil || fileExists(trackerKeysFile(dir)) {
		t.Fatal("a check wrote the keys", err)
	}
	keys, err := LoadTrackerKeys(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := PrepareTracker(dir, "errors.example.test", connection, keys); err != nil {
		t.Fatal(err)
	}
	again, err := LoadTrackerKeys(dir, true)
	if err != nil || again.Secret != keys.Secret || again.DSN("h", "app") != keys.DSN("h", "app") {
		t.Fatal("the keys changed", err)
	}
	if got := keys.DSN("errors.example.test", "relay"); got != "https://"+keys.Projects["relay"]+"@errors.example.test/5" || len(keys.Projects["relay"]) != 32 {
		t.Error(got)
	}
	for _, file := range []string{trackerKeysFile(dir), trackerEnvFile(dir), trackerDSNFile(dir), trackerKeyFile(dir)} {
		if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
			t.Error(file, info, err)
		}
	}
	inside, err := trackerConnection(dir)
	if copied, readErr := os.ReadFile(trackerCAFile(dir)); err != nil || readErr != nil || string(copied) != "authority" || strings.Contains(inside, ca) {
		t.Fatal("the certificate authority is not the container's own", inside, err, readErr)
	}
	args := strings.Join(trackerArgs(dir, "owner", inside, true), " ")
	for _, want := range []string{"--memory 512m --memory-swap 512m", "--read-only", "--cap-drop ALL", "src=" + trackerCAFile(dir) + ",dst=" + trackerCAInContainer + ",readonly", trackerImage} {
		if !strings.Contains(args, want) {
			t.Errorf("missing %q in %s", want, args)
		}
	}
	env, err := os.ReadFile(trackerEnvFile(dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"pw", keys.Secret, keys.Token} {
		if strings.Contains(args+string(env), secret) {
			t.Error("a secret is on the command line or in the environment")
		}
	}
	for _, bad := range [][2]string{{"errors.example.test", ""}, {"errors.example.test", "a\nDEBUG=true"}, {"not a name", connection}, {"errors.example.test", connection + "&sslcert=/c&sslkey=/k"}} {
		if err := PrepareTracker(dir, bad[0], bad[1], keys); err == nil {
			t.Error("taken:", bad)
		}
	}
}

func TestAStuckTrackerIsStartedAgain(t *testing.T) {
	dir, bin := t.TempDir(), t.TempDir()
	log := filepath.Join(bin, "calls")
	script := "#!/bin/sh\necho \"$@\" >> " + log + "\ncase $1 in\ncontainer) echo " + TrackerContainer(dir) + " ;;\ninspect) echo '{\"owner\":\"" +
		installationOwner(dir) + "\",\"running\":true}' ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	oldest, previous := "", TrackerSQL
	t.Cleanup(func() { TrackerSQL = previous })
	TrackerSQL = func(_ context.Context, _, sql string) (string, error) {
		if sql == TrackerWaiting {
			return oldest + "\n", nil
		}
		return "", nil
	}
	var queue trackerQueue
	for i, step := range []struct {
		oldest   string
		stuck    bool
		restarts int
	}{{"", false, 0}, {"", false, 0}, {"a", false, 0}, {"b", false, 0}, {"b", true, 1}, {"b", true, 1}, {"b", true, 1}, {"", false, 1}, {"c", false, 1}, {"c", true, 2}} {
		oldest = step.oldest
		if err := queue.hold(t.Context(), dir, ""); (err != nil) != step.stuck {
			t.Fatalf("step %d: stuck is %v, want %v", i, err, step.stuck)
		}
		said, _ := os.ReadFile(log)
		if got := strings.Count(string(said), "restart --time 10 "+TrackerContainer(dir)+"\n"); got != step.restarts {
			t.Fatalf("step %d: %d restarts, want %d", i, got, step.restarts)
		}
	}
}

// TestTrackerIntegration runs the real GlitchTip: PB_IT_TRACKER is the state directory, IT_DSN the tracker's own database.
func TestTrackerIntegration(t *testing.T) {
	dir := os.Getenv("PB_IT_TRACKER")
	if dir == "" {
		t.Skip("helper/deploy/test-selfhost-database.sh runs this")
	}
	keys, err := LoadTrackerKeys(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := PrepareTracker(dir, "errors.example.test", os.Getenv("IT_DSN"), keys); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second time changes nothing
		if err := StartTracker(t.Context(), dir, "ops@example.test"); err != nil {
			t.Fatal(err)
		}
	}
	client := &http.Client{Timeout: 10 * time.Second}
	send := func(project, key, id string) int {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+TrackerAddress+"/api/"+project+"/store/",
			strings.NewReader(`{"event_id":"`+strings.Repeat("0", 32-len(id))+id+`","level":"error","platform":"other","message":"pbh test"}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+key)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		return response.StatusCode
	}
	if os.Getenv("IT_FULL") != "" { // the limits said stop: the block reaches the running tracker within its cache time
		for range 60 {
			if send("5", keys.Projects["relay"], "ff") == http.StatusTooManyRequests {
				if got := send("1", keys.Projects["server"], "fe"); got != http.StatusOK {
					t.Fatal("another project is stopped too", got)
				}
				return
			}
			time.Sleep(time.Second)
		}
		t.Fatal("a project over its number is still taken")
	}
	if got := send("5", keys.Projects["relay"], "1"); got != http.StatusOK {
		t.Fatal("an event was refused", got)
	}
	if got := send("5", strings.Repeat("0", 32), "2"); got < 400 {
		t.Fatal("an unknown key was taken", got)
	}
	issues := func(token string) (found []map[string]any, status int) {
		request, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+TrackerAddress+"/api/0/organizations/paperboat/issues/", nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode == http.StatusOK {
			if err := json.NewDecoder(response.Body).Decode(&found); err != nil {
				t.Fatal(err)
			}
		}
		return found, response.StatusCode
	}
	if _, status := issues(strings.Repeat("0", 64)); status != http.StatusUnauthorized {
		t.Fatal("a wrong token reads errors", status)
	}
	for start := time.Now(); ; time.Sleep(time.Second) {
		found, status := issues(keys.Token)
		if len(found) == 1 {
			break
		}
		if time.Since(start) > time.Minute {
			t.Fatal("the event does not show", status, len(found))
		}
	}
	trackerReadsMaps(t, dir, keys)
	link, email, err := TrackerLink(t.Context(), dir)
	key, ours := strings.CutPrefix(link, "https://errors.example.test/reset-password/set-new-password/")
	if err != nil || !ours || !strings.Contains(email, "@") {
		t.Fatal("no link to sign in", err, email)
	}
	for given, want := range map[string]int{key: http.StatusOK, key[:len(key)-1] + "x-": http.StatusBadRequest} {
		request, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+TrackerAddress+"/_allauth/browser/v1/auth/password/reset", nil)
		request.Header.Set("X-Password-Reset-Key", given)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != want {
			t.Errorf("the link's key is answered with %d, want %d", response.StatusCode, want)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "limits.sql"), []byte(TrackerLimits()+"\n"+TrackerWaiting), 0o644); err != nil {
		t.Fatal(err)
	}
	os.Stdout.WriteString("IT:NAME=" + TrackerContainer(dir) + "\n")
}
