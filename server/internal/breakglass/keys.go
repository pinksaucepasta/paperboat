package breakglass

import (
	"context"
	"errors"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// OwnKeys are the keys of a server that made them itself (config.Config): it can put new ones beside them and drop the
// old ones later. The server reads them only when it starts, so both end in Restart. ErrUpdating: another server process
// runs with the same files.
type OwnKeys struct {
	Add     func() error
	DropOld func() error
	Restart func()
}

var (
	ErrKeysGiven    = errors.New("this server was given its keys: put the new ones where the old ones are")
	ErrUpdating     = errors.New("the servers are being updated; wait until the update is done")
	ErrOldKeysInUse = errors.New("the old keys are still in use: finish an emergency run with the new keys first")
)

// AddKeys makes a new key beside each old one and restarts the server, which then uses the new ones and still trusts
// the old. Doing it twice changes nothing more.
func (s *Service) AddKeys(ctx context.Context, operatorID, code string) error {
	if s.cfg.OwnKeys == nil {
		return ErrKeysGiven
	}
	if err := s.cfg.TOTP.CheckTOTP(ctx, operatorID, code); err != nil {
		return err
	}
	return s.changeKeys(ctx, operatorID, "emergency.keys_added", s.cfg.OwnKeys.Add)
}

// DropOldKeys removes the keys a finished run replaced, and restarts the server without them.
func (s *Service) DropOldKeys(ctx context.Context, operatorID string) error {
	if s.cfg.OwnKeys == nil {
		return ErrKeysGiven
	}
	run, err := s.Get(ctx, "latest")
	if errors.Is(err, ErrNotFound) {
		return ErrOldKeysInUse
	}
	if err != nil {
		return err
	}
	preview, err := s.Preview(ctx, nil)
	if err != nil {
		return err
	}
	// The run was made with the keys in use now, and nothing stored needs an older one. An old key dropped too early
	// would leave stored secrets that nobody can open.
	if run.State != "done" || run.Preview.MintActive != preview.MintActive || len(preview.Sealed) > 0 {
		return ErrOldKeysInUse
	}
	return s.changeKeys(ctx, operatorID, "emergency.keys_removed", s.cfg.OwnKeys.DropOld)
}

func (s *Service) changeKeys(ctx context.Context, operatorID, event string, change func() error) error {
	changed := false
	err := s.cfg.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// While servers are replaced, two of them share the files and the other one would not know the new keys. The
		// lock keeps an update and a run from starting in between.
		if _, err := tx.Exec(ctx, `LOCK TABLE paperboat.installation_updates, paperboat.breakglass_runs IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
		var updating, running bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.installation_updates WHERE state='running'),EXISTS(SELECT 1 FROM paperboat.breakglass_runs WHERE state='running')`).Scan(&updating, &running); err != nil {
			return err
		}
		if updating {
			return ErrUpdating
		}
		if running {
			return ErrRunning
		}
		if err := s.writeAudit(ctx, tx, "keys", operatorID, event, nil); err != nil {
			return err
		}
		err := change()
		changed = err == nil
		return err
	})
	if changed { // also when the commit failed: the files are what the next start reads
		s.cfg.OwnKeys.Restart()
	}
	return err
}
