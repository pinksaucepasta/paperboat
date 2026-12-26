package breakglass

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
)

// The keys of a server that made them itself: new ones need a code and no update or run in progress, and the old ones go
// only after a run finished with the keys in use now.
func TestOwnKeysAreMadeAndTheOldOnesDroppedOnlyWhenNothingNeedsThem(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	admin := w.operator("keys")
	if err := w.svc.AddKeys(ctx, admin, "123456"); !errors.Is(err, ErrKeysGiven) {
		t.Fatalf("a server that was given its keys: %v", err)
	}
	added, dropped, restarts := 0, 0, 0
	w.cfg.OwnKeys = &OwnKeys{Add: func() error { added++; return nil }, DropOld: func() error { dropped++; return nil }, Restart: func() { restarts++ }}
	w.rebuild()
	if err := w.svc.AddKeys(ctx, admin, "000000"); !errors.Is(err, operatorauth.ErrMFAInvalid) || added != 0 {
		t.Fatalf("a wrong code: %v, added %d", err, added)
	}
	w.exec(`DELETE FROM paperboat.installation_updates WHERE state='running'`)
	w.exec(`INSERT INTO paperboat.installation_updates(run_id,version,state,started_by,short_stop,stop_after_server,hold_seconds,traffic_steps,started_at) VALUES('upd_keys_` + w.sfx + `','2026.12.26.1','running','pbh',false,false,60,1,now())`)
	if err := w.svc.AddKeys(ctx, admin, "123456"); !errors.Is(err, ErrUpdating) || added != 0 {
		t.Fatalf("during an update: %v, added %d", err, added)
	}
	w.exec(`DELETE FROM paperboat.installation_updates WHERE run_id='upd_keys_` + w.sfx + `'`)
	if err := w.svc.AddKeys(ctx, admin, "123456"); err != nil || added != 1 || restarts != 1 {
		t.Fatalf("new keys: %v, added %d, restarts %d", err, added, restarts)
	}

	w.exec(`DELETE FROM paperboat.breakglass_runs`)
	if err := w.svc.DropOldKeys(ctx, admin); !errors.Is(err, ErrOldKeysInUse) {
		t.Fatalf("before any run: %v", err)
	}
	run, err := w.svc.Start(ctx, StartInput{OperatorID: admin, Phrase: Phrase, Reason: "a laptop was stolen", TOTPCode: "123456"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.svc.DropOldKeys(ctx, admin); !errors.Is(err, ErrOldKeysInUse) {
		t.Fatalf("while a run is running: %v", err)
	}
	w.exec(`UPDATE paperboat.breakglass_runs SET state='done',finished_at=now() WHERE id=$1`, run.ID)
	preview, err := w.svc.Preview(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Sealed) == 0 {
		if err := w.svc.DropOldKeys(ctx, admin); err != nil || dropped != 1 || restarts != 2 {
			t.Fatalf("after the run: %v, dropped %d, restarts %d", err, dropped, restarts)
		}
	}
	w.cfg.Mint = fakeMint{active: "mint-newest", published: []string{"mint-newest", "mint-new"}} // new keys again, no run since
	w.rebuild()
	if err := w.svc.DropOldKeys(ctx, admin); !errors.Is(err, ErrOldKeysInUse) || dropped > 1 {
		t.Fatalf("a run of earlier keys let newer ones drop: %v, dropped %d", err, dropped)
	}
}
