package environmentmanager

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	env "github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
)

// countedControl answers each request after a delay and records it, so requests made one after the other are told from
// those made together.
type countedControl struct {
	*layerControl
	counted  sync.Mutex
	requests []countedRequest
	// refuse answers one machine's upload instead of the control plane; commit runs the real upload.
	refuse map[string]func(commit func()) error
}
type countedRequest struct {
	name       string
	start, end time.Time
}

func (c *countedControl) count(name string) (done func()) {
	c.counted.Lock()
	index := len(c.requests)
	c.requests = append(c.requests, countedRequest{name: name, start: time.Now()})
	c.counted.Unlock()
	time.Sleep(20 * time.Millisecond)
	return func() {
		c.counted.Lock()
		c.requests[index].end = time.Now()
		c.counted.Unlock()
	}
}

// taken returns the requests since the last call and how many of them were made in a row.
func (c *countedControl) taken() (names []string, inRow int) {
	c.counted.Lock()
	defer c.counted.Unlock()
	depth := make([]int, len(c.requests))
	for i, request := range c.requests {
		for j, earlier := range c.requests[:i] {
			if !earlier.end.After(request.start) {
				depth[i] = max(depth[i], depth[j])
			}
		}
		depth[i]++
		inRow = max(inRow, depth[i])
		names = append(names, request.name)
	}
	c.requests = nil
	return names, inRow
}

func (c *countedControl) GetPasswordVault(ctx context.Context) (api.PasswordVaultHead, error) {
	defer c.count("vault")()
	return c.layerControl.GetPasswordVault(ctx)
}
func (c *countedControl) PutPasswordVault(ctx context.Context, raw []byte, wraps []environmente2ee.VaultPasskeyWrap) (api.PasswordVaultHead, error) {
	defer c.count("PUT vault")()
	return c.layerControl.PutPasswordVault(ctx, raw, wraps)
}
func (c *countedControl) GetVaultScope(ctx context.Context, kind, owner, machine string) (api.VaultScopeState, error) {
	defer c.count("scope")()
	return c.layerControl.GetVaultScope(ctx, kind, owner, machine)
}
func (c *countedControl) GetVaultGrants(ctx context.Context) ([]api.VaultGrantState, error) {
	defer c.count("grants")()
	return c.layerControl.GetVaultGrants(ctx)
}
func (c *countedControl) GetVaultPersonalScopes(ctx context.Context) (api.VaultPersonalScopes, error) {
	defer c.count("scopes")()
	return c.layerControl.GetVaultPersonalScopes(ctx)
}
func (c *countedControl) GetVaultRecord(ctx context.Context, coordinate api.VaultLayerCoordinate, id string) (api.VaultRecordState, error) {
	defer c.count("record")()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.layerControl.GetVaultRecord(ctx, coordinate, id)
}
func (c *countedControl) PutVaultRecords(ctx context.Context, coordinate api.VaultLayerCoordinate, in api.VaultRecordsPut) (api.VaultRecordsWritten, error) {
	defer c.count("PUT records")()
	return c.layerControl.PutVaultRecords(ctx, coordinate, in)
}
func (c *countedControl) VaultLayerRecipients(ctx context.Context, source api.VaultLayerCoordinate) ([]api.VaultLayerRecipient, error) {
	defer c.count("recipients")()
	return c.layerControl.VaultLayerRecipients(ctx, source)
}
func (c *countedControl) PutVaultLayer(ctx context.Context, workspace, machine string, in api.VaultLayerPut) (api.VaultLayerDelivery, error) {
	defer c.count("PUT layer")()
	local, err := c.store.LoadPasswordVault(c.issuer, c.account)
	if err != nil {
		return api.VaultLayerDelivery{}, err
	}
	defer local.Clear()
	var saved []layerUpload
	if local.Operation == nil || local.Operation.Kind != "layer-put" || json.Unmarshal(local.Operation.Request, &saved) != nil || !slices.Contains(saved, layerUpload{MachineID: machine, Layer: in}) {
		return api.VaultLayerDelivery{}, errors.New("layer was uploaded before it was saved")
	}
	if refuse := c.refuse[machine]; refuse != nil {
		return api.VaultLayerDelivery{}, refuse(func() { _, _ = c.layerControl.PutVaultLayer(ctx, workspace, machine, in) })
	}
	return c.layerControl.PutVaultLayer(ctx, workspace, machine, in)
}

// newCountedVault is an account whose Personal scope exists and whose machines have not been given its key.
func newCountedVault(t *testing.T, machines int) (PasswordVault, *countedControl) {
	t.Helper()
	v, control, _ := newVaultScopesFixture(t)
	if err := v.SetScopeVariable(t.Context(), "personal", v.AccountID, "", "FIRST", []byte("one")); err != nil {
		t.Fatal(err)
	}
	host, err := hybridkemtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	c := &countedControl{layerControl: &layerControl{vaultScopesControl: control, deliveries: map[string]api.VaultLayerDelivery{}, operations: map[string]api.VaultLayerDelivery{}}, refuse: map[string]func(func()) error{}}
	for i := range machines {
		c.recipients = append(c.recipients, api.VaultLayerRecipient{RecipientAccount: v.AccountID, MachineID: fmt.Sprintf("machine_%d", i), InstallationGeneration: 1, HostKeyGeneration: 1, HostPublic: base64.RawURLEncoding.EncodeToString(host.Public), FenceGeneration: 1})
	}
	v.Client = c
	return v, c
}

func countOf(names []string, name string) (count int) {
	for _, each := range names {
		if each == name {
			count++
		}
	}
	return count
}

// pb env set asked the server nine to twelve things in a row (2.1-2.7 s): the vault and the scope twice, then one layer
// upload per machine, each after the one before.
func TestChangeAndDeliverAsksOnceAndUploadsTheLayersTogether(t *testing.T) {
	v, c := newCountedVault(t, 5)
	v.WindowsNames = func(context.Context) (bool, error) { defer c.count("machines")(); return false, nil }
	saved, delivered, err := v.ChangeAndDeliver(t.Context(), "personal", v.AccountID, "", map[string][]byte{"SECOND": []byte("two"), "THIRD": []byte("three")}, false)
	if err != nil || !saved || delivered != 5 || len(c.deliveries) != 5 {
		t.Fatalf("saved=%v delivered=%d (%d) err=%v", saved, delivered, len(c.deliveries), err)
	}
	names, inRow := c.taken()
	if inRow != 4 || countOf(names, "vault") != 1 || countOf(names, "scope") != 1 || countOf(names, "machines") != 1 || countOf(names, "recipients") != 1 || countOf(names, "PUT layer") != 5 {
		t.Fatalf("%d requests in a row, want 4: %q", inRow, names)
	}
	record, err := c.store.LoadPasswordVault(v.Issuer, v.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	defer record.Clear()
	if record.Operation != nil {
		t.Fatal("a finished change left a saved operation")
	}
}

// More machines than are uploaded together go in further groups, and every one is given the key.
func TestDeliveryReachesMoreMachinesThanAreUploadedTogether(t *testing.T) {
	v, c := newCountedVault(t, 2*maximumTogether+1)
	if delivered, err := v.RefreshSource(t.Context(), "personal", v.AccountID, ""); err != nil || delivered != 2*maximumTogether+1 || len(c.deliveries) != delivered {
		t.Fatalf("delivered=%d (%d) err=%v", delivered, len(c.deliveries), err)
	}
	if names, inRow := c.taken(); inRow != 4 {
		t.Fatalf("%d requests in a row, want the reads and three groups: %q", inRow, names)
	}
}

// Who a source goes to is read beside the write. A failure of that read must not stop the change, nor be hidden.
func TestAChangeIsSavedWhenItsRecipientsCannotBeRead(t *testing.T) {
	v, c := newCountedVault(t, 1)
	unreadable := &unreadableRecipients{c}
	v.Client = unreadable
	saved, delivered, err := v.ChangeAndDeliver(t.Context(), "personal", v.AccountID, "", map[string][]byte{"SECOND": []byte("two")}, false)
	if !saved || delivered != 0 || err == nil || !strings.Contains(err.Error(), "recipients unreadable") {
		t.Fatalf("saved=%v delivered=%d err=%v", saved, delivered, err)
	}
}

type unreadableRecipients struct{ *countedControl }

func (*unreadableRecipients) VaultLayerRecipients(context.Context, api.VaultLayerCoordinate) ([]api.VaultLayerRecipient, error) {
	return nil, errors.New("recipients unreadable")
}

// Layers uploaded together end differently. What the server confirmed or refused for good leaves the saved operation;
// what is not proven stays, and a resume repeats exactly that ciphertext, also while the vault is locked.
func TestLayersUploadedTogetherKeepOnlyTheUnprovenOnesForResume(t *testing.T) {
	v, c := newCountedVault(t, 4)
	lost := errors.New("connection lost")
	c.refuse["machine_1"] = func(commit func()) error { commit(); return lost }
	c.refuse["machine_2"] = func(func()) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.recipients[2].DeliveryGeneration++
		c.recipients[2].DocumentID = env.DocumentID([32]byte{9}).String()
		return &api.APIError{Status: 409, Code: "version_conflict"}
	}
	c.refuse["machine_3"] = func(func()) error { return &api.APIError{Status: 409, Code: "rotation_required"} }
	_, err := v.RefreshSource(t.Context(), "personal", v.AccountID, "")
	var pending *LayerPublicationPending
	if !errors.As(err, &pending) || !errors.Is(err, lost) {
		t.Fatalf("err=%v, want the unproven upload pending", err)
	}
	if c.deliveries["machine_0"].Envelope == "" {
		t.Fatal("one machine's failure kept another from its layer")
	}
	record, err := c.store.LoadPasswordVault(v.Issuer, v.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	var kept []layerUpload
	if record.Operation == nil || json.Unmarshal(record.Operation.Request, &kept) != nil || len(kept) != 1 || kept[0].MachineID != "machine_1" || kept[0].Layer.Envelope != c.deliveries["machine_1"].Envelope {
		t.Fatalf("saved operation keeps %d layers, want exactly the unproven one", len(kept))
	}
	record.Clear()
	if _, err := v.RefreshSource(t.Context(), "personal", v.AccountID, ""); !errors.Is(err, ErrVaultPending) {
		t.Fatalf("a new delivery beside an unfinished one: %v", err)
	}
	if err := v.Store.LockPasswordVault(v.Issuer, v.AccountID); err != nil {
		t.Fatal(err)
	}
	delete(c.refuse, "machine_1")
	c.taken()
	if err := v.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	if names, _ := c.taken(); !slices.Equal(names, []string{"PUT layer"}) {
		t.Fatalf("resume asked %q, want the one unproven layer", names)
	}
	record, err = c.store.LoadPasswordVault(v.Issuer, v.AccountID)
	if err != nil || record.Operation != nil {
		t.Fatalf("resume left the operation: %v", err)
	}
}

// When nothing is left to resume, the refusal the person must act on is the one told.
func TestLayersUploadedTogetherReportANeededRotation(t *testing.T) {
	v, c := newCountedVault(t, 3)
	c.refuse["machine_0"] = func(func()) error { return &api.APIError{Status: 403, Code: "forbidden"} }
	c.refuse["machine_2"] = func(func()) error { return &api.APIError{Status: 409, Code: "rotation_required"} }
	_, err := v.RefreshSource(t.Context(), "personal", v.AccountID, "")
	var refused *LayerRefreshConflict
	if !errors.As(err, &refused) || !refused.RotationRequired || c.deliveries["machine_1"].Envelope == "" {
		t.Fatalf("err=%v, want the needed rotation", err)
	}
	record, loadErr := c.store.LoadPasswordVault(v.Issuer, v.AccountID)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	defer record.Clear()
	if record.Operation != nil {
		t.Fatal("refused layers were kept for a resume that can never succeed")
	}
}

// A crash after the layers were saved and before any answer: the next resume uploads every one of them, unchanged.
func TestResumeAfterACrashUploadsEverySavedLayer(t *testing.T) {
	v, c := newCountedVault(t, 3)
	for i := range 3 {
		c.refuse[fmt.Sprintf("machine_%d", i)] = func(func()) error { return errors.New("process ended") }
	}
	if _, err := v.RefreshSource(t.Context(), "personal", v.AccountID, ""); err == nil {
		t.Fatal("lost uploads hidden")
	}
	clear(c.refuse)
	c.taken()
	if err := v.Resume(t.Context()); err != nil || len(c.deliveries) != 3 {
		t.Fatalf("deliveries=%d err=%v", len(c.deliveries), err)
	}
	if names, inRow := c.taken(); inRow != 1 || len(names) != 3 {
		t.Fatalf("resume made %d requests in a row: %q", inRow, names)
	}
}

// pb env init, once its vault was published, read the team grants, the personal scopes and the grants again, in a row.
func TestReconcilingReadsTheGrantsOnce(t *testing.T) {
	v, c := newCountedVault(t, 0)
	if delivered, err := v.ReconcileLayers(t.Context()); err != nil || delivered != 0 {
		t.Fatalf("delivered=%d err=%v", delivered, err)
	}
	if names, inRow := c.taken(); inRow != 1 || countOf(names, "grants") != 1 || countOf(names, "scopes") != 1 || len(names) != 2 {
		t.Fatalf("%d requests in a row, want the grants and the scopes together: %q", inRow, names)
	}
}

// A machine removed after its upload was saved answers 404 for ever. That left every later ENV change refused behind an
// unfinished one that no resume could finish.
func TestAnUploadForARemovedMachineDoesNotBlockLaterChanges(t *testing.T) {
	v, c := newCountedVault(t, 2)
	c.refuse["machine_1"] = func(func()) error { return errors.New("connection lost") }
	if _, err := v.RefreshSource(t.Context(), "personal", v.AccountID, ""); err == nil {
		t.Fatal("lost upload hidden")
	}
	c.refuse["machine_1"] = func(func()) error { return &api.APIError{Status: 404, Code: "not_found"} }
	// Still listed, so nothing proves that the machine is gone: the upload stays saved.
	var pending *LayerPublicationPending
	if err := v.Resume(t.Context()); !errors.As(err, &pending) {
		t.Fatalf("an unproven 404 ended the upload: %v", err)
	}
	c.recipients = c.recipients[:1]
	var refused *LayerRefreshConflict
	if err := v.Resume(t.Context()); !errors.As(err, &refused) {
		t.Fatalf("resume=%v, want the removed machine's upload ended", err)
	}
	if err := v.SetScopeVariable(t.Context(), "personal", v.AccountID, "", "SECOND", []byte("two")); err != nil {
		t.Fatalf("the next change: %v", err)
	}
}

// The first change of an account creates the scope. It has no records yet, so none is asked for.
func TestTheFirstChangeDoesNotAskForRecordsOfTheScopeItCreated(t *testing.T) {
	v, c := newCountedVault(t, 3)
	clear(c.scopes)
	clear(c.records)
	saved, delivered, err := v.ChangeAndDeliver(t.Context(), "personal", v.AccountID, "", map[string][]byte{"FIRST": []byte("one")}, false)
	if err != nil || !saved || delivered != 3 {
		t.Fatalf("saved=%v delivered=%d err=%v", saved, delivered, err)
	}
	if names, _ := c.taken(); countOf(names, "record") != 0 || countOf(names, "recipients") != 1 || countOf(names, "PUT records") != 1 {
		t.Fatalf("requests=%q", names)
	}
}
