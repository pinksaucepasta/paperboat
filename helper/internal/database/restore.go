package database

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
)

// machineKeysPath holds MachineKeys. No container sees this folder: a server that could read the origin key could forge the files
// a later restore writes as root.
const machineKeysPath = stateDir + "/keys.json"

var ErrNoBackups = errors.New("there are no backups at this place")

// LoadMachineKeys reads what SaveMachineKeys stored; os.ErrNotExist when this machine has no recovery key yet.
func LoadMachineKeys() (MachineKeys, error) {
	var m MachineKeys
	data, err := os.ReadFile(machineKeysPath)
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(data, &m); err != nil || m.BackupPassphrase == "" || len(m.LockPublic) == 0 || len(m.Origin) == 0 {
		return MachineKeys{}, errors.New(machineKeysPath + " is damaged; the backups need it")
	}
	if len(m.LockPublic) != hybridkem.PublicKeySize {
		return MachineKeys{}, errors.New(machineKeysPath + " is from an older version of Paperboat, whose backups this version cannot use. Remove this installation and install it again")
	}
	return m, nil
}

// checkMachineKeys refuses to replace other keys: the backups made so far need them.
func checkMachineKeys(m MachineKeys) error {
	now, err := LoadMachineKeys()
	if errors.Is(err, os.ErrNotExist) || err == nil && now.BackupPassphrase == m.BackupPassphrase {
		return nil
	}
	return errors.Join(errors.New("this machine already has other backup keys in "+machineKeysPath), err)
}

// ForgetMachineKeys removes them, on a machine whose installation is removed.
func ForgetMachineKeys() error {
	err := removeFiles(machineKeysPath)
	_ = os.Remove(stateDir) // stays when something else is in it
	return err
}

// Unfinished is an error while a restore waits for Accept or Undo.
func Unfinished() error { return refuseUnfinishedRestore(dataDir) }

// UnfinishedOnNew reports whether that restore began on a machine that had no Paperboat yet.
func UnfinishedOnNew() bool { return exists(dataDir + ".before-restore/" + wasEmpty) }

// SaveMachineKeys stores the keys of a new installation. Other keys are never replaced.
func SaveMachineKeys(m MachineKeys) error {
	if err := checkMachineKeys(m); err != nil {
		return err
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return containers.WritePrivateFile(machineKeysPath, data)
}

// Point is one backup a person can choose. With "any second" on, every moment after it can be chosen as well.
type Point struct {
	Time      time.Time
	Release   string
	People    int // -1: not noted
	Computers int // -1: not noted
	arch      string
}

// Points lists the backups at the place, newest first. Nothing on this machine changes but pgBackRest's configuration.
func Points(ctx context.Context, out io.Writer, b Backups, key RecoveryKey) ([]Point, error) {
	keys, err := key.MachineKeys()
	if err != nil {
		return nil, err
	}
	if err := refuseForeignConfig(pgbrConf, "/etc/pgbackrest.conf"); err != nil {
		return nil, err
	}
	if err := ensurePackages(ctx, out, "pgbackrest"); err != nil {
		return nil, err
	}
	config, err := b.backrestConfig(keys)
	if err != nil {
		return nil, err
	}
	if err := configureBackRest(config); err != nil {
		return nil, fmt.Errorf("configure the backups: %w", err)
	}
	return points(ctx)
}

func points(ctx context.Context) ([]Point, error) {
	text, err := listBackups(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the list of backups: %w", err)
	}
	return parsePoints([]byte(text))
}

func parsePoints(info []byte) ([]Point, error) {
	type status struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	var stanzas []struct {
		Status status `json:"status"`
		Repo   []struct {
			Status status `json:"status"`
		} `json:"repo"`
		Backup []struct {
			Error      bool              `json:"error"`
			Annotation map[string]string `json:"annotation"`
			Timestamp  struct {
				Stop int64 `json:"stop"`
			} `json:"timestamp"`
		} `json:"backup"`
	}
	// With a wrong key pgBackRest quotes the unreadable file in its message, control characters and all, which is not JSON.
	info = bytes.Map(func(r rune) rune {
		if r < ' ' {
			return ' '
		}
		return r
	}, info)
	if err := json.Unmarshal(info, &stanzas); err != nil {
		return nil, fmt.Errorf("read the list of backups: %w", err)
	}
	var list []Point
	for _, stanza := range stanzas {
		for _, backup := range stanza.Backup {
			if backup.Error {
				continue
			}
			number := func(name string) int {
				if n, err := strconv.Atoi(backup.Annotation[name]); err == nil {
					return n
				}
				return -1
			}
			list = append(list, Point{Time: time.Unix(backup.Timestamp.Stop, 0).UTC(), Release: backup.Annotation["release"],
				People: number("users"), Computers: number("computers"), arch: backup.Annotation["arch"]})
		}
	}
	if len(list) == 0 {
		for _, stanza := range stanzas {
			for _, repo := range stanza.Repo {
				// Deciphered with a wrong key, the file mostly fails at its end (Crypto), sometimes only when it is read (Format).
				if strings.HasPrefix(repo.Status.Message, "[CryptoError]") || strings.HasPrefix(repo.Status.Message, "[FormatError]") {
					return nil, ErrWrongKey
				}
				// 1: no such stanza, 2: no backup in it. Anything else is a place that could not be read.
				if repo.Status.Code > 2 {
					return nil, errors.New("read the list of backups: " + repo.Status.Message)
				}
			}
		}
		return nil, ErrNoBackups
	}
	slices.SortFunc(list, func(a, b Point) int { return b.Time.Compare(a.Time) })
	return list, nil
}

// checkPoint finds the backup a restore to at (zero: the newest state) starts from.
func checkPoint(list []Point, at time.Time) error {
	i := 0
	if !at.IsZero() {
		if i = slices.IndexFunc(list, func(p Point) bool { return !p.Time.After(at) }); i < 0 {
			return fmt.Errorf("the oldest backup is from %s UTC", list[len(list)-1].Time.Format(time.DateTime))
		}
	}
	if arch := list[i].arch; arch != "" && arch != runtime.GOARCH {
		return fmt.Errorf("this backup is from a machine with another kind of processor (%s, this one is %s). Restore onto a machine with %s", arch, runtime.GOARCH, arch)
	}
	return nil
}

// Restored is a database that was brought back and waits for Accept or Undo. What was there before is still on the disk, and nothing is
// written to the backups. A machine that restarts in between stays in this state.
type Restored struct {
	Bundle Bundle // the settings file and the secrets, and the release to start
	keys   *MachineKeys
}

// Restore brings the installation back onto a machine whose database is new and empty (Install made it); it refuses any other. at is a
// moment, or zero for the newest state. The caller writes Bundle's files (Bundle.Write) BEFORE it starts the server, which would make
// new keys otherwise, starts exactly Bundle.Release, checks it, and calls Accept or Undo.
func Restore(ctx context.Context, out io.Writer, b Backups, key RecoveryKey, at time.Time) (*Restored, error) {
	keys, err := key.MachineKeys()
	if err != nil {
		return nil, err
	}
	list, err := Points(ctx, out, b, key)
	if err != nil {
		return nil, err
	}
	if err := checkPoint(list, at); err != nil {
		return nil, err
	}
	steps, err := newRestorer(out)
	if err != nil {
		return nil, err
	}
	if err := steps.begin(ctx, true, at); err != nil {
		return nil, err
	}
	r := &Restored{keys: &keys}
	if r.Bundle, err = openLocked(ctx, steps.on, key); err != nil {
		return nil, errors.Join(err, r.Undo(context.WithoutCancel(ctx), out))
	}
	return r, nil
}

func openLocked(ctx context.Context, on machine, key RecoveryKey) (Bundle, error) {
	text, err := on.query(ctx, dbName, "select translate(encode(locked, 'base64'), E'\n', '') from paperboat.installation_recovery;")
	if err != nil {
		return Bundle{}, fmt.Errorf("read the keys and settings: %w", err)
	}
	if text == "" {
		return Bundle{}, errors.New("this backup is from before the keys and settings were stored in it; choose a later one")
	}
	locked, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		return Bundle{}, fmt.Errorf("read the keys and settings: %w", err)
	}
	return key.Open(locked)
}

// GoBack returns the database of this machine to at. The files stay as they are. Every server must be stopped.
func GoBack(ctx context.Context, out io.Writer, at time.Time) (*Restored, error) {
	list, err := points(ctx)
	if err != nil {
		return nil, err
	}
	if err := checkPoint(list, at); err != nil {
		return nil, err
	}
	steps, err := newRestorer(out)
	if err != nil {
		return nil, err
	}
	if err := steps.begin(ctx, false, at); err != nil {
		return nil, err
	}
	return &Restored{}, nil
}

// Accept goes on with the restored database. PostgreSQL restarts once, so the server loses its connections for a moment. After Restore
// the caller then calls SetBackups, which takes the first full backup; after GoBack, Accept takes it. The database that was replaced is
// kept for a week. When it fails, it is run again.
func (r *Restored) Accept(ctx context.Context, out io.Writer) error {
	if r.keys != nil {
		if err := checkMachineKeys(*r.keys); err != nil {
			return err
		}
	}
	steps, err := newRestorer(out)
	if err != nil {
		return err
	}
	if err := steps.accept(ctx); err != nil {
		// It may have failed after the point of no return: then the next backup needs these keys.
		if r.keys != nil && Unfinished() == nil {
			err = errors.Join(err, SaveMachineKeys(*r.keys))
		}
		return err
	}
	if r.keys != nil {
		// Only now: a restore that is given up leaves no keys, which would stand in the way of another one.
		return SaveMachineKeys(*r.keys)
	}
	if err := backup(ctx, out, "", fullBackup); err != nil {
		return fmt.Errorf("the restore is done, but the first backup after it failed: %w", err)
	}
	return nil
}

// Undo returns to the database that was there before. It also finishes a restore that a restart of the machine cut short.
func (r *Restored) Undo(ctx context.Context, out io.Writer) error {
	steps, err := newRestorer(out)
	if err != nil {
		return err
	}
	return steps.undo(ctx)
}
