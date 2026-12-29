package exitnode

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
	"unicode"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
)

// Selection is the exit node this OS user chose with pb exit use. It names the machine by its stable ID
// (an alias can be renamed or reused); Alias is only for messages.
type Selection struct {
	MachineID string `json:"machine_id"`
	Alias     string `json:"alias"`
	// Workspace is where it was chosen, "personal" or a team: only that workspace's offer lets it be used.
	Workspace  string    `json:"workspace"`
	SelectedAt time.Time `json:"selected_at"`
	// Direct are the server's and the console's host names: they never go through the exit, so signing in works
	// while it is down.
	Direct []string `json:"direct,omitempty"`
}

const maximumDirectNames = 8

// fileName lives in the OS user's daemon state folder (localapi Paths.StateRoot): pb writes it, the user's
// daemon reads it on each PAC refresh.
const fileName = "exit-node.json"

const maximumFileBytes = 4 << 10

// ErrInvalid is a selection file or value that is not one pb writes.
var ErrInvalid = errors.New("the exit node selection is invalid")

// Path is the selection file in stateRoot.
func Path(stateRoot string) string { return filepath.Join(stateRoot, fileName) }

// Load reads the selection; ok is false when no exit node is selected.
func Load(path string) (selection Selection, ok bool, err error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return Selection{}, false, nil
	}
	if err != nil {
		return Selection{}, false, fmt.Errorf("read the exit node selection: %w", err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maximumFileBytes+1))
	if err != nil {
		return Selection{}, false, fmt.Errorf("read the exit node selection: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if len(data) > maximumFileBytes || decoder.Decode(&selection) != nil || decoder.Decode(&struct{}{}) != io.EOF || selection.validate() != nil {
		return Selection{}, false, fmt.Errorf("%w: run `pb exit off`, then `pb exit use <machine>` again", ErrInvalid)
	}
	return selection, true, nil
}

// Save replaces the selection atomically, readable only by this OS user.
func Save(path string, selection Selection) error {
	if err := selection.validate(); err != nil {
		return err
	}
	data, err := json.Marshal(selection)
	if err != nil {
		return err
	}
	if err := atomicfile.Write(path, data, atomicfile.CurrentOwnerOptions(0o600)); err != nil {
		return fmt.Errorf("save the exit node selection: %w", err)
	}
	return nil
}

// Clear removes the selection; ok is false when none was selected.
func Clear(path string) (ok bool, err error) {
	err = os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("remove the exit node selection: %w", err)
	}
	return true, nil
}

func (s Selection) validate() error {
	if s.MachineID == "" || len(s.MachineID) > 128 || s.Alias == "" || len(s.Alias) > 253 || s.Workspace == "" || len(s.Workspace) > 128 || s.SelectedAt.IsZero() || len(s.Direct) > maximumDirectNames {
		return ErrInvalid
	}
	for _, name := range s.Direct {
		if name == "" || len(name) > 253 {
			return ErrInvalid
		}
	}
	for _, r := range s.MachineID + s.Workspace {
		if !(r == '_' || r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return ErrInvalid
		}
	}
	for _, r := range s.Alias {
		if !unicode.IsPrint(r) {
			return ErrInvalid
		}
	}
	return nil
}
