package containers

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// maxKeptBytes bounds one file the server made itself: a key, a key ring.
const maxKeptBytes = 1 << 20

// KeptFiles are the files a restore needs beside the settings and the database, by path: the keys the server, its console, the error tracker and the
// file storage made for themselves.
func KeptFiles(dir string) (map[string][]byte, error) {
	files := map[string][]byte{}
	keep := func(path string) error {
		data, err := readPrivateFile(path, maxKeptBytes)
		if err == nil {
			files[path] = data
		}
		return err
	}
	err := filepath.WalkDir(serverDataDir(dir), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// Not what pbh writes anew, a file that is being written, or maintenance, which a restored server does not start in.
		name := entry.Name()
		if !entry.Type().IsRegular() || name == installation.ShownSettingsFile || name == installation.TrackerSetupFile || name == "maintenance.json" || strings.HasPrefix(name, ".") {
			return nil
		}
		return keep(path)
	})
	if err != nil {
		return nil, err
	}
	for _, path := range []string{webEnvFile(dir), storageKeysFile(dir), trackerKeysFile(dir)} {
		if err := keep(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	return files, nil
}

// DatabaseAccess is how a one-off command of the server's image reaches the database: owner-only files, never values.
type DatabaseAccess struct {
	Image   string
	DSNFile string
	Files   []string // the certificate files the DSN names; they are mounted at the same paths
}

// SaveRecovery stores the locked keys and settings in the installation's database, wherever that runs.
func SaveRecovery(ctx context.Context, a DatabaseAccess, locked []byte) error {
	_, err := a.recovery(ctx, "save", base64.StdEncoding.EncodeToString(locked))
	return err
}

// Recovery reads them back: how a restore starts when the database is run by someone else, who restored it already.
func Recovery(ctx context.Context, a DatabaseAccess) ([]byte, error) {
	text, err := a.recovery(ctx, "show", "")
	if err != nil {
		return nil, err
	}
	locked, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text))
	if err != nil {
		return nil, errors.New("read the keys and settings from the database: unexpected answer")
	}
	return locked, nil
}

func (a DatabaseAccess) args(verb string) []string {
	args := []string{"run", "--rm", "--interactive", "--network", "host", "--user", "0:0", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--read-only", "--mount", bindMount(a.DSNFile, true), "--env", "PAPERBOAT_DATABASE_DSN_FILE=" + a.DSNFile}
	for _, file := range a.Files {
		args = append(args, "--mount", bindMount(file, true))
	}
	return append(args, a.Image, "/usr/local/bin/paperboat-server", "recovery", verb)
}

func (a DatabaseAccess) recovery(ctx context.Context, verb, stdin string) (string, error) {
	if !imagePattern.MatchString(a.Image) {
		return "", errors.New("the server image is missing or invalid")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute) // the image may have to be downloaded first
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", a.args(verb)...)
	cmd.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	last := &lineTail{}
	cmd.Stdout, cmd.Stderr = &out, last
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		return "", &ChildExit{Err: fmt.Errorf("%s the keys and settings in the database: %w", verb, err), LastLine: last.explainingLine()}
	}
	return out.String(), nil
}
