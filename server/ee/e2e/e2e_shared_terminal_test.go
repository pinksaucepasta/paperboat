package e2e

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// joinSharedTerminals opens terminals of the owner's machine host with pb session join on the member's machine guest,
// whose account has no access to host: one shared by email, one with a join code and one whose share ends meanwhile.
func (e *e2eCore) joinSharedTerminals(host, guest string) {
	api := e.apiOf(&mxAuth{session: e2eSession, csrf: e2eCSRF})
	var machineID string
	e.step("shared terminal: "+guest+" reaches the edge as a computer outside does", func() error {
		database, err := db.Open(config.Database{Driver: "postgres", DSN: os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")})
		if err != nil {
			return err
		}
		defer database.Close()
		if _, err := database.SQL().ExecContext(e.t.Context(), `UPDATE paperboat.users SET email_verified=true WHERE id='usr_e2e2'`); err != nil {
			return err
		}
		var listed struct {
			Machines []struct{ ID, Alias string }
		}
		if err := e.pbJSON(&listed, host, "machine", "list"); err != nil {
			return err
		}
		for _, machine := range listed.Machines {
			if machine.Alias == host {
				machineID = machine.ID
			}
		}
		var runtime string
		if err := database.SQL().QueryRowContext(e.t.Context(), `SELECT r.managed_public_host FROM paperboat.control_routes r
 JOIN paperboat.user_machines m USING(environment_id) WHERE m.id=$1 AND r.kind='runtime_https_wss'`, machineID).Scan(&runtime); err != nil {
			return fmt.Errorf("the address of machine %q: %w", machineID, err)
		}
		if _, err := e.run(time.Minute, "docker", "cp", e.work+"/pebble-roots.pem", e.ctr(guest)+":/usr/local/share/ca-certificates/e2e-edge.crt"); err != nil {
			return err
		}
		_, err = e.docker(guest, "sh", "-c", "update-ca-certificates && echo '"+e.gateway+" "+runtime+"' >>/etc/hosts")
		return err
	})
	open := func(name string) (string, error) {
		created, err := api(http.MethodPost, "/v1/machines/"+machineID+"/terminal-sessions", map[string]any{"name": name})
		if err != nil {
			return "", err
		}
		id, _ := created["id"].(string)
		return id, waitFor(time.Minute, func() error {
			listed, err := api(http.MethodGet, "/v1/machines/"+machineID+"/terminal-sessions", nil)
			if err != nil {
				return err
			}
			items, _ := listed["items"].([]any)
			for _, item := range items {
				if session, _ := item.(map[string]any); session["id"] == id && session["state"] == "running" {
					return nil
				}
			}
			return fmt.Errorf("terminal %s does not run: %v", id, items)
		})
	}
	// allow shares terminal id with the guest's email, or with nobody.
	allow := func(id string, shared bool) error {
		path := "/v1/terminal-sessions/" + id + "/browser-access-policy"
		policy, err := api(http.MethodGet, path, nil)
		if err != nil {
			return err
		}
		change := map[string]any{"expected_generation": policy["generation"], "audience": "owner", "confirm_interactive_access": false}
		if shared {
			people := []string{"e2e2@example.test"}
			change["audience"], change["allowed_emails"], change["interactive_emails"], change["confirm_interactive_access"] = "specific_emails", people, people, true
		}
		_, err = api(http.MethodPut, path, change)
		return err
	}
	// join is a person at guest's keyboard: typed is a shell script that prints what they type.
	join := func(id, typed string) (string, error) {
		return e.run(100*time.Second, "docker", "exec", "-u", "pbt", "-e", "HOME=/home/pbt", "-e", "XDG_RUNTIME_DIR=/run/user/1000", "-e", "TERM=xterm", "-w", "/home/pbt", e.ctr(guest), "bash", "-c",
			"("+typed+") | timeout 80 script -qec '/usr/local/bin/pb session join "+id+"' /dev/null 2>&1 | tr -d '\\r'")
	}
	const work = `sleep 10; printf 'echo joined-$((6*7))\n'; sleep 4; printf 'exit\n'; sleep 3`
	joined := func(id, typed string) error {
		if out, err := join(id, typed); !strings.Contains(out, "joined-42") {
			return fmt.Errorf("pb session join printed no joined-42 (%v): %s", err, lastBytes(out, 600))
		}
		return nil
	}

	e.step("shared terminal: the invited account joins and types", func() error {
		id, err := open("by-email")
		if err != nil {
			return err
		}
		if err := allow(id, true); err != nil {
			return err
		}
		if err := waitFor(time.Minute, func() error {
			out, err := e.pb(guest, "session", "shared", "--json")
			if err == nil && !strings.Contains(out, id) {
				err = fmt.Errorf("pb does not list it: %s", lastBytes(out, 400))
			}
			return err
		}); err != nil {
			return err
		}
		if out, err := e.pb(guest, "exec", host, "--", "true"); err == nil {
			return fmt.Errorf("the invitation gave access to the machine: %s", lastBytes(out, 200))
		}
		return joined(id, work)
	})
	e.step("shared terminal: a join code opens it, a wrong one does not", func() error {
		id, err := open("by-code")
		if err != nil {
			return err
		}
		path := "/v1/terminal-sessions/" + id + "/code-access"
		access, err := api(http.MethodGet, path, nil)
		if err != nil {
			return err
		}
		access, err = api(http.MethodPut, path, map[string]any{"expected_generation": access["generation"], "enabled": true, "role": "interactive",
			"expires_in_seconds": 3600, "reset": false, "confirm_interactive_access": true})
		if err != nil {
			return err
		}
		if out, err := e.pbStdin(guest, "WRONG-CODE\n", "/usr/local/bin/pb", "session", "join", id); err == nil {
			return fmt.Errorf("a wrong code was let in: %s", lastBytes(out, 200))
		}
		code, _ := access["code"].(string)
		return joined(id, "sleep 5; printf '"+code+"\\r'; "+work)
	})
	e.step("shared terminal: the end of the share ends pb's session", func() error {
		id, err := open("ended")
		if err != nil {
			return err
		}
		if err := allow(id, true); err != nil {
			return err
		}
		ended := make(chan string, 1)
		go func() {
			out, _ := join(id, `sleep 10; printf 'touch joined-marker\n'; sleep 60`)
			ended <- out
		}()
		if err := waitFor(45*time.Second, func() error {
			_, err := e.docker(host, "test", "-e", "/home/pbt/joined-marker")
			return err
		}); err != nil {
			return errors.Join(err, errors.New(lastBytes(<-ended, 600)))
		}
		if err := allow(id, false); err != nil {
			return err
		}
		if out := <-ended; !strings.Contains(out, "no longer shared with you") {
			return fmt.Errorf("pb did not say that the share ended: %s", lastBytes(out, 600))
		}
		if out, err := e.pbStdin(guest, "\n", "/usr/local/bin/pb", "session", "join", id); err == nil {
			return fmt.Errorf("a removed person joined again: %s", lastBytes(out, 200))
		}
		return nil
	})
}
