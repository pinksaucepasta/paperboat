package installation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// The console and the admin panel can move between the server's machine and another one without a gap: the new machine runs the page on
// standby and its certificate is made while the old one still has the name. Only when the page answers there does the name follow.

func page(part string) bool {
	return part == string(installation.Console) || part == string(installation.Admin)
}

// canLeave: a machine may also stop running these, while the rest of it stays.
func canLeave(part string) bool {
	return page(part) || part == string(installation.Storage) || part == string(installation.Tracker)
}

func withoutPages(parts []string) []string { return slices.DeleteFunc(slices.Clone(parts), page) }

func pagesOf(parts []string) []string {
	return slices.DeleteFunc(slices.Clone(parts), func(part string) bool { return !page(part) })
}

// PagesRequest names the pages that answer on this machine with their certificate, and the parts it no longer runs.
type PagesRequest struct {
	Serve []string `json:"serve,omitempty"`
	Leave []string `json:"leave,omitempty"`
	// Storage is from a machine without the server that got the file storage with its last line.
	Storage *installation.StorageKeys `json:"storage,omitempty"`
}

// PagesAnswer is what the pages of a machine read, by the names of the settings file.
type PagesAnswer struct {
	Settings map[string]string `json:"settings"`
	// Tracker is for the machine that runs the error tracker, as soon as the server's machine has let it into the database.
	Tracker *installation.TrackerSetup `json:"tracker,omitempty"`
}

// TrackerSetup reads what pbh apply left for machine id, nil when there is nothing for it.
func TrackerSetup(stateDirectory, id string) (*installation.TrackerSetup, error) {
	raw, err := os.ReadFile(filepath.Join(stateDirectory, installation.TrackerSetupFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var setup installation.TrackerSetup
	if err := json.Unmarshal(raw, &setup); err != nil {
		return nil, err
	}
	if setup.Machine != id {
		return nil, nil
	}
	return &setup, nil
}

// trackerWait is how long the database stays open for a new error tracker's machine that does not answer yet.
const trackerWait = 15 * time.Minute

// TrackerMachine is the machine the database has to let in for the error tracker, nil without one. One that never got ready is none
// after trackerWait, so that nothing stays open for it.
func (m *Machines) TrackerMachine(ctx context.Context) (*installation.TrackerMachine, error) {
	var out installation.TrackerMachine
	err := m.Store.Pool().QueryRow(ctx, `SELECT m.machine_id,m.address FROM paperboat.installation_machines m WHERE 'tracker'=ANY(m.parts) AND 'server'<>ALL(m.parts) AND ('tracker'<>ALL(m.standby)
 OR EXISTS(SELECT 1 FROM paperboat.installation_join_codes c WHERE c.machine_id=m.machine_id AND 'tracker'=ANY(c.parts) AND c.used_at>$1)) LIMIT 1`, m.Now().UTC().Add(-trackerWait)).Scan(&out.ID, &out.Address)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &out, err
}

// PageSettings reads them from what pbh apply left in the server's state directory; a server without a settings file has none.
func PageSettings(stateDirectory string) (PagesAnswer, error) {
	out := PagesAnswer{Settings: map[string]string{}}
	raw, err := os.ReadFile(filepath.Join(stateDirectory, installation.ShownSettingsFile))
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	var shown []installation.ShownSetting
	if err == nil {
		err = json.Unmarshal(raw, &shown)
	}
	for _, s := range shown {
		if s.Value != "" && !s.Secret && slices.Contains(installation.PageSettings, s.Name) {
			out.Settings[s.Name] = s.Value
		}
	}
	return out, err
}

// PageKeys are the keys with which the pages of other machines sign their visitors' addresses now. A machine that was removed, or runs
// no page any more, has none.
func (m *Machines) PageKeys(ctx context.Context) ([]string, error) {
	rows, err := m.Store.Pool().Query(ctx, `SELECT machine_id FROM paperboat.installation_machines WHERE parts && ARRAY['console','admin'] AND 'server'<>ALL(parts)`)
	if err != nil {
		return nil, err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	for i, id := range keys {
		keys[i] = installation.PageKey(m.ClientAddressKey, id)
	}
	return keys, err
}

// dialPage reaches a machine as a visitor's browser would. Tests replace it.
var dialPage = func(ctx context.Context, address string) error {
	connection, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(address, "443"))
	if err != nil {
		return err
	}
	return connection.Close()
}

// Pages gives the machine that sent r the names of the pages it serves, or takes parts from it. It may be sent again.
func (m *Machines) Pages(ctx context.Context, r *http.Request, body []byte) error {
	id, parts, err := m.Signer(ctx, r, body)
	if err != nil {
		return err
	}
	var in PagesRequest
	if json.Unmarshal(body, &in) != nil {
		return ErrMachine
	}
	if slices.ContainsFunc(in.Leave, func(p string) bool { return !canLeave(p) || slices.Contains(in.Serve, p) }) ||
		slices.ContainsFunc(in.Serve, func(p string) bool {
			return !page(p) && p != string(installation.Tracker) || !slices.Contains(parts, p)
		}) {
		return ErrMachine
	}
	if in.Storage != nil {
		if len(in.Leave) > 0 || !slices.Contains(parts, string(installation.Storage)) || slices.Contains(parts, string(installation.Server)) {
			return ErrMachine
		}
		if err := m.useStorage(ctx, id, *in.Storage); err != nil || len(in.Serve) == 0 {
			return err
		}
	}
	asked := slices.Concat(in.Serve, in.Leave)
	if len(asked) == 0 && slices.ContainsFunc(parts, canLeave) { // it only asks for PageSettings, or for TrackerSetup: that starts trackerWait again
		_, err := m.Store.Pool().Exec(ctx, `UPDATE paperboat.installation_join_codes c SET used_at=$2 FROM paperboat.installation_machines m
 WHERE m.machine_id=$1 AND 'tracker'=ANY(m.standby) AND c.machine_id=m.machine_id AND 'tracker'=ANY(c.parts)`, id, m.Now().UTC())
		return err
	}
	if len(asked) == 0 {
		return ErrMachine
	}
	in.Serve = append([]string{}, in.Serve...) // nil would be NULL in the queries
	server := slices.Contains(parts, string(installation.Server))
	if len(in.Serve) > 0 && !server { // a firewall in front of it would take the page away from everybody
		var address string
		if err := m.Store.Pool().QueryRow(ctx, `SELECT address FROM paperboat.installation_machines WHERE machine_id=$1`, id).Scan(&address); err != nil {
			return err
		}
		if dialPage(ctx, address) != nil {
			return &selfhost.JoinError{Code: "join_unreachable", Message: fmt.Sprintf("Paperboat can’t reach this machine at %s. Open TCP 443 in its firewall and in your cloud provider’s.", address)}
		}
	}
	return m.inTx(ctx, func(tx *sql.Tx) error {
		if err := lockMachines(ctx, tx); err != nil {
			return err
		}
		var name string
		if err := tx.QueryRowContext(ctx, `SELECT name FROM paperboat.installation_machines WHERE machine_id=$1 AND parts @> $2::text[] FOR UPDATE`, id, in.Serve).Scan(&name); errors.Is(err, sql.ErrNoRows) {
			return ErrMachine // it was removed meanwhile
		} else if err != nil {
			return err
		}
		for _, p := range in.Serve {
			if err := serve(ctx, tx, id, name, p, server); err != nil {
				return err
			}
		}
		if len(in.Leave) == 0 {
			return nil
		}
		_, err := tx.ExecContext(ctx, `UPDATE paperboat.installation_machines SET standby=ARRAY(SELECT p FROM unnest(standby) p WHERE p<>ALL($2::text[])),
 parts=ARRAY(SELECT p FROM unnest(parts) p WHERE p<>ALL($2::text[]) ORDER BY 1) WHERE machine_id=$1 AND NOT parts <@ $2::text[]`, id, in.Leave)
		return err
	})
}

// useStorage changes the server's file storage to that of machine id, for the operator who made its line. Once: afterwards the
// machine cannot undo what an admin chose since.
func (m *Machines) useStorage(ctx context.Context, id string, keys installation.StorageKeys) error {
	var operator string
	var waits bool
	err := m.Store.Pool().QueryRow(ctx, `SELECT created_by,NOT storage_given FROM paperboat.installation_join_codes WHERE machine_id=$1 AND 'storage'=ANY(parts) ORDER BY used_at DESC LIMIT 1`, id).Scan(&operator, &waits)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrMachine
	}
	if err != nil || !waits {
		return err
	}
	if operator == CommandLine {
		operator = ""
	}
	err = m.UseStorage(ctx, operator, keys, func(ctx context.Context, tx *db.Tx) error {
		done, err := tx.Exec(ctx, `UPDATE installation_join_codes SET storage_given=true WHERE machine_id=$1 AND 'storage'=ANY(parts) AND NOT storage_given`, id)
		if err == nil && done.RowsAffected() == 0 {
			err = errStorageGiven
		}
		return err
	})
	if errors.Is(err, errStorageGiven) { // by the same request, sent twice at once
		return nil
	}
	return err
}

var errStorageGiven = errors.New("the machine gave its file storage already")

// serve gives machine id the name of page p. Only the server's machine gives one away, and only it takes one from any machine.
func serve(ctx context.Context, tx *sql.Tx, id, name, p string, server bool) error {
	mine, err := tx.ExecContext(ctx, `UPDATE paperboat.installation_machines SET standby=array_remove(standby,$2) WHERE machine_id=$1 AND $2=ANY(standby)`, id, p)
	if err != nil {
		return err
	}
	if n, err := mine.RowsAffected(); err != nil || n == 0 {
		return err // it has the name already
	}
	if _, err := tx.ExecContext(ctx, `UPDATE paperboat.installation_machines SET standby=array_append(standby,$2)
 WHERE machine_id<>$1 AND $2=ANY(parts) AND $2<>ALL(standby) AND ($3 OR 'server'=ANY(parts))`, id, p, server); err != nil {
		return err
	}
	var taken bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.installation_machines WHERE machine_id<>$1 AND $2=ANY(parts) AND $2<>ALL(standby))`, id, p).Scan(&taken); err != nil {
		return err
	}
	if taken {
		return ErrRunsElsewhere
	}
	return record(ctx, tx, "", "main_server.page_moved", id, name)
}
