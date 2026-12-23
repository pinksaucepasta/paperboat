package maintenance

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	shared "github.com/pinksaucepasta/paperboat/shared/maintenance"
)

const fileName = "maintenance.json"

// File is maintenance switched on for one machine, without the database.
type File struct {
	shared.Notice
	Since time.Time `json:"since"`
}

// ErrNoDirectory means that a machine without a state directory has no place for the file.
var ErrNoDirectory = errors.New("this server has no state directory (PAPERBOAT_STATE_DIRECTORY), so it cannot be put into maintenance without its database")

// ReadFile returns the file in dir, or nil when there is none.
func ReadFile(dir string) (*File, error) {
	if dir == "" {
		return nil, nil
	}
	f, err := os.Open(filepath.Join(dir, fileName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the maintenance file: %w", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 16<<10))
	if err != nil {
		return nil, fmt.Errorf("read the maintenance file: %w", err)
	}
	var file File
	if err = json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("read the maintenance file: %w", err)
	}
	file.Text = shared.Clean(file.Text)
	return &file, nil
}

// WriteFile puts the machine whose state directory is dir into maintenance. The server there sees it within PollEvery.
func WriteFile(dir string, file File) error {
	if dir == "" {
		return ErrNoDirectory
	}
	raw, err := json.Marshal(file)
	if err != nil {
		return err
	}
	// A directory that is missing is not made here: made by another user than the server's, the server could not read it.
	tmp, err := os.CreateTemp(dir, ".maintenance-*") // 0600
	if err != nil {
		return fmt.Errorf("write the maintenance file: %w", err)
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(raw)
	// Readable by the server when another user runs the command; what it says is public.
	if err = errors.Join(err, tmp.Chmod(0o644), tmp.Sync(), tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(dir, fileName))
	}
	if err != nil {
		return fmt.Errorf("write the maintenance file: %w", err)
	}
	return nil
}

// RemoveFile ends the machine's own maintenance and reports whether there was one.
func RemoveFile(dir string) (bool, error) {
	if dir == "" {
		return false, nil
	}
	err := os.Remove(filepath.Join(dir, fileName))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("remove the maintenance file: %w", err)
	}
	return true, nil
}
