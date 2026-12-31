package envinject

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	env "github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/environmentkey"
)

type layerTestMarker struct{ established bool }

func (m *layerTestMarker) LayerGenesisEstablished() (bool, error) { return m.established, nil }
func (m *layerTestMarker) EstablishLayerGenesis() error           { m.established = true; return nil }

func TestLayerStoreWorkspaceHierarchyFloorsAndForeignActor(t *testing.T) {
	ctx := context.Background()
	material := environmentkey.Material{Generation: 7}
	copy(material.Private[:], bytes.Repeat([]byte{0x37}, 32))
	defer material.Destroy()
	public, err := material.Public()
	if err != nil {
		t.Fatal(err)
	}
	writer := bytes.Repeat([]byte{0x49}, 32)
	defer clear(writer)
	recipient := api.VaultLayerRecipient{RecipientAccount: "account_1", MachineID: "machine_1", InstallationGeneration: 11, HostKeyGeneration: 7, HostPublic: base64.RawURLEncoding.EncodeToString(public[:])}
	marker := &layerTestMarker{}
	path := filepath.Join(t.TempDir(), "floor.json")
	recordPages := layerTestRecordPages{}
	config := LayerConfig{Path: path, Issuer: "https://control.example", AccountID: "account_1", MachineID: "machine_1", InstallationGeneration: 11, Keys: layerStaticHostKey{material}, Marker: marker, Records: recordPages}
	store, err := NewLayerStore(config)
	if err != nil {
		t.Fatal(err)
	}
	seal := func(workspace, kind, owner, machine, value string, generation, fence uint64, previous env.DocumentID) api.VaultLayerDelivery {
		t.Helper()
		source := api.VaultLayerSource{VaultLayerCoordinate: api.VaultLayerCoordinate{WorkspaceID: workspace, OwnerKind: kind, OwnerID: owner, MachineID: machine}, KeyEpoch: 1, Revision: generation, DocumentID: env.DocumentID([32]byte{byte(generation)}).String()}
		id, _ := env.ParseDocumentID(source.DocumentID)
		contents := map[string][]byte{"VALUE": []byte(value)}
		if value == "wide" {
			contents = map[string][]byte{}
			for i := 0; i < 4; i++ {
				contents[fmt.Sprintf("V_%s_%s_%d", kind, machine, i)] = bytes.Repeat([]byte("x"), 31000)
			}
		}
		defer clearLayerValues(contents)
		scopeKey := bytes.Repeat([]byte{byte(7)}, 32)
		layer, err := env.SealVaultScopeKey(ctx, env.VaultLayerClaims{Issuer: config.Issuer, RecipientAccount: recipient.RecipientAccount, MachineID: recipient.MachineID, InstallationGeneration: 11, HostKeyGeneration: 7, HostPublic: public[:], DeliveryGeneration: generation, Previous: previous[:], FenceGeneration: fence, Source: env.VaultLayerSource{WorkspaceID: workspace, OwnerKind: kind, OwnerID: owner, MachineID: machine, KeyEpoch: 1, Revision: generation, Digest: id[:]}, WriterAccount: "account_1", WriterVaultGeneration: 1}, writer, scopeKey)
		if err != nil {
			t.Fatal(err)
		}

		states := []api.VaultRecordState{}
		for name, value := range contents {
			record, err := env.SealVaultRecord(ctx, env.VaultRecordClaims{Issuer: config.Issuer, WorkspaceID: workspace, OwnerKind: kind, OwnerID: owner, MachineID: machine, KeyEpoch: 1, Revision: generation, WriterAccount: "account_1", WriterVaultGeneration: 1}, scopeKey, writer, name, value)
			if err != nil {
				t.Fatal(err)
			}
			states = append(states, api.VaultRecordState{WorkspaceID: workspace, OwnerKind: kind, OwnerID: owner, MachineID: machine, KeyEpoch: 1, RecordID: record.Claims.RecordID, Revision: generation, Sequence: generation, DocumentID: record.ID.String(), WriterPublic: base64.RawURLEncoding.EncodeToString(layer.Claims.WriterPublic), Envelope: base64.RawURLEncoding.EncodeToString(record.Raw)})
		}
		recordPages[layerCoordinate(source)] = api.VaultRecordsPage{Records: states, Sequence: generation}
		r := recipient
		r.DeliveryGeneration = generation
		r.FenceGeneration = fence
		r.DocumentID = layer.ID.String()
		return api.VaultLayerDelivery{RecordSequence: generation, Recipient: r, Source: source, WriterAccount: "account_1", WriterPublic: base64.RawURLEncoding.EncodeToString(layer.Claims.WriterPublic), Envelope: base64.RawURLEncoding.EncodeToString(layer.Raw), State: "ready"}
	}
	wideConfig := config
	wideConfig.Path = filepath.Join(t.TempDir(), "wide-floor.json")
	wideConfig.Marker = &layerTestMarker{}
	wideStore, err := NewLayerStore(wideConfig)
	if err != nil {
		t.Fatal(err)
	}
	wide := []api.VaultLayerDelivery{seal("team_1", "team", "team_1", "", "wide", 1, 1, env.DocumentID{}), seal("team_1", "personal", "account_1", "", "wide", 1, 1, env.DocumentID{}), seal("team_1", "personal", "account_1", "machine_1", "wide", 1, 1, env.DocumentID{})}
	if all, err := wideStore.Environment(ctx, LaunchContext{"team_1", "account_1"}, api.VaultLayerContext{Recipient: recipient, WorkspaceID: "team_1", ActorAccountID: "account_1", MachineID: "machine_1", Layers: wide}); err != nil || len(all) != 12 {
		t.Fatalf("a launch got %d of 12 variables from three places that together pass one place's 256 KiB: %v", len(all), err)
	}
	// The values of every kept answer stay on this machine, whichever was used last; when they do not fit the oldest go.
	keptConfig := config
	keptConfig.Path = filepath.Join(t.TempDir(), "kept-floor.json")
	keptConfig.Marker = &layerTestMarker{}
	answers := []api.VaultLayerContext{}
	for _, workspace := range []string{"team_3", "team_2", "team_1"} {
		answers = append(answers, api.VaultLayerContext{Recipient: recipient, WorkspaceID: workspace, ActorAccountID: "account_1", MachineID: "machine_1", Layers: []api.VaultLayerDelivery{seal(workspace, "team", workspace, "", workspace, 1, 1, env.DocumentID{})}})
	}
	keptConfig.Kept = func() []api.VaultLayerContext { return answers }
	use := func(store *LayerStore, answer api.VaultLayerContext) error {
		values, err := store.Environment(ctx, LaunchContext{answer.WorkspaceID, "account_1"}, answer)
		if err == nil && !reflect.DeepEqual(values, []string{"VALUE=" + answer.WorkspaceID}) {
			t.Fatalf("%s got %v", answer.WorkspaceID, values)
		}
		return err
	}
	keptStore, err := NewLayerStore(keptConfig)
	if err != nil {
		t.Fatal(err)
	}
	for _, answer := range answers {
		if err := use(keptStore, answer); err != nil {
			t.Fatal(err)
		}
	}
	keptConfig.Records = layerTestRecordPages{} // Paperboat cannot be asked
	if keptStore, err = NewLayerStore(keptConfig); err != nil {
		t.Fatal(err)
	}
	for _, answer := range answers {
		if err := use(keptStore, answer); err != nil {
			t.Fatalf("%s offline: %v", answer.WorkspaceID, err)
		}
	}
	keptStore.write = func(path string, key []byte, value any) error {
		held := 0
		for _, floor := range value.(layerHighWater).Floors {
			if floor.Records != nil {
				held++
			}
		}
		if held > 2 {
			return ErrResourceExhausted
		}
		return writeLayerState(path, key, value)
	}
	for i, want := range []bool{true, true, false} { // the oldest answer's values made room
		if err := use(keptStore, answers[i]); (err == nil) != want {
			t.Fatalf("%s with room for two: %v", answers[i].WorkspaceID, err)
		}
	}
	team := seal("team_1", "team", "team_1", "", "team", 1, 1, env.DocumentID{})
	member := seal("team_1", "personal", "account_1", "", "member", 1, 1, env.DocumentID{})
	device := seal("team_1", "personal", "account_1", "machine_1", "device", 1, 1, env.DocumentID{})
	bundle := api.VaultLayerContext{WorkspaceID: "team_1", ActorAccountID: "account_1", MachineID: "machine_1", Recipient: recipient, Layers: []api.VaultLayerDelivery{device, team, member}}
	binding := LaunchContext{"team_1", "account_1"}
	values, scopes, err := store.EnvironmentWithScopes(ctx, binding, bundle)
	if err != nil || !reflect.DeepEqual(values, []string{"VALUE=device"}) {
		t.Fatalf("hierarchy failed: %v", err)
	}
	if !reflect.DeepEqual(scopes, map[string]string{"VALUE": "machine"}) {
		t.Fatalf("a name must report the layer that won: %v", scopes)
	}
	reports, err := store.PendingObservations(ctx)
	if err != nil || len(reports) != 3 {
		t.Fatal("applied reports not durably queued")
	}
	for _, report := range reports {
		if report.State != "applied" || report.ErrorCode != nil || report.ObservationSeq != 1 {
			t.Fatal("wrong applied report")
		}
	}
	if err := store.AcknowledgeObservations(ctx, reports); err != nil {
		t.Fatal(err)
	}
	if pending, err := store.PendingObservations(ctx); err != nil || len(pending) != 0 {
		t.Fatal("ACK did not clear matching reports")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("VALUE")) || bytes.Contains(raw, []byte("device")) {
		t.Fatal("plaintext persisted")
	}
	bundle.Layers = []api.VaultLayerDelivery{member, team}
	values, scopes, err = store.EnvironmentWithScopes(ctx, binding, bundle)
	if err != nil || !reflect.DeepEqual(values, []string{"VALUE=member"}) || scopes["VALUE"] != "personal" {
		t.Fatalf("member precedence failed: %v %v", err, scopes)
	}
	bundle.ActorAccountID = "account_2"
	bundle.Layers = []api.VaultLayerDelivery{team}
	values, err = store.Environment(ctx, LaunchContext{"team_1", "account_2"}, bundle)
	if err != nil || !reflect.DeepEqual(values, []string{"VALUE=team"}) {
		t.Fatal("foreign actor Teamglobal failed")
	}
	bundle.Layers = []api.VaultLayerDelivery{team, member}
	if _, err := store.Environment(ctx, LaunchContext{"team_1", "account_2"}, bundle); err == nil {
		t.Fatal("foreign actor private ENV leaked")
	}
	bundle.WorkspaceID = "personal"
	bundle.ActorAccountID = "account_1"
	bundle.Layers = []api.VaultLayerDelivery{team}
	if _, err := store.Environment(ctx, LaunchContext{"personal", "account_1"}, bundle); err == nil {
		t.Fatal("Team ENV leaked into Personal")
	}
	bundle.WorkspaceID = "team_1"
	bundle.Layers = []api.VaultLayerDelivery{team}
	prior, _ := env.ParseDocumentID(team.Recipient.DocumentID)
	updated := seal("team_1", "team", "team_1", "", "new", 2, 2, prior)
	bundle.Layers = []api.VaultLayerDelivery{updated}
	if _, err := store.Environment(ctx, binding, bundle); err != nil {
		t.Fatal(err)
	}
	if err := store.AcknowledgeObservations(ctx, reports); err != nil {
		t.Fatal(err)
	}
	pending, err := store.PendingObservations(ctx)
	if err != nil || len(pending) != 1 || pending[0].DeliveryGeneration != 2 || pending[0].ObservationSeq != 2 {
		t.Fatal("old ACK cleared newer report")
	}
	malformed := updated
	malformed.Envelope = "%"
	bundle.Layers = []api.VaultLayerDelivery{malformed}
	if _, err := store.Environment(ctx, binding, bundle); err == nil {
		t.Fatal("malformed encrypted layer was applied")
	}
	pending, err = store.PendingObservations(ctx)
	if err != nil || len(pending) != 1 || pending[0].State != "failed" || pending[0].ErrorCode == nil || *pending[0].ErrorCode != "environment_projection_invalid" || pending[0].ObservationSeq != 3 {
		t.Fatal("malformed envelope failure was not durably observed")
	}
	corrupted := updated
	damaged, _ := base64.RawURLEncoding.Strict().DecodeString(corrupted.Envelope)
	damaged[len(damaged)-1] ^= 1
	corrupted.Envelope = base64.RawURLEncoding.EncodeToString(damaged)
	bundle.Layers = []api.VaultLayerDelivery{corrupted}
	if _, err := store.Environment(ctx, binding, bundle); err == nil {
		t.Fatal("invalid encrypted layer applied")
	}
	pending, err = store.PendingObservations(ctx)
	if err != nil || len(pending) != 1 || pending[0].State != "failed" || pending[0].ErrorCode == nil || *pending[0].ErrorCode != "environment_projection_invalid" {
		t.Fatal("failed report missing or unsafe")
	}
	bundle.Layers = []api.VaultLayerDelivery{updated}
	if _, err := store.Environment(ctx, binding, bundle); err != nil {
		t.Fatal("valid layer did not recover")
	}
	pending, err = store.PendingObservations(ctx)
	if err != nil || len(pending) != 1 || pending[0].State != "applied" || pending[0].ObservationSeq != 4 {
		t.Fatal("recovery report did not advance sequence")
	}
	restarted, _ := NewLayerStore(config)
	bundle.Layers = []api.VaultLayerDelivery{team}
	if _, err := restarted.Environment(ctx, binding, bundle); err == nil {
		t.Fatal("restarted runtime accepted rollback")
	}
	bundle.Layers = []api.VaultLayerDelivery{updated}
	bundle.Layers[0].State = "pending"
	if _, err := restarted.Environment(ctx, binding, bundle); err == nil {
		t.Fatal("pending source accepted")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	bundle.Layers = []api.VaultLayerDelivery{}
	if _, err := restarted.Environment(ctx, binding, bundle); err == nil {
		t.Fatal("lost floors silently recreated")
	}
}

type layerStaticHostKey struct{ material environmentkey.Material }

func (k layerStaticHostKey) Load(ctx context.Context) (environmentkey.Material, error) {
	return k.material, ctx.Err()
}

func TestLayerStoreStateFailuresRetainCausesWithoutPrivatePaths(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	blocker := filepath.Join(root, "private-state-parent")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, bundle := newLayerErrorFixture(t, filepath.Join(blocker, "floor.json"), false)
	_, err := store.Environment(ctx, LaunchContext{WorkspaceID: "personal", ActorAccountID: "account_1"}, bundle)
	if err == nil {
		t.Fatal("blocked state path unexpectedly succeeded")
	}
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) {
		t.Fatalf("state path cause was lost: %T", err)
	}
	if strings.Contains(err.Error(), root) {
		t.Fatal("state error exposed the private state path")
	}

	err = writeLayerState(filepath.Join(blocker, "floor.json"), make([]byte, 32), layerHighWater{})
	if !errors.As(err, &pathErr) {
		t.Fatalf("state write cause was lost: %T", err)
	}
	if strings.Contains(err.Error(), root) {
		t.Fatal("state write error exposed the private state path")
	}
}

func TestLayerStoreLostFloorRetainsInvalidSnapshotCause(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "private-floor-canary")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	store, bundle := newLayerErrorFixture(t, path, true)
	_, err := store.Environment(context.Background(), LaunchContext{WorkspaceID: "personal", ActorAccountID: "account_1"}, bundle)
	if !errors.Is(err, ErrObservationLost) || !errors.Is(err, ErrInvalidSnapshot) {
		t.Fatalf("lost floor did not retain its state cause: %v", err)
	}
	if strings.Contains(err.Error(), root) {
		t.Fatal("lost-floor error exposed the private state path")
	}
}

func TestLayerStoreMalformedPersistedStateRetainsJSONCauseAndRecovers(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "floor.json")
	store, bundle := newLayerErrorFixture(t, path, false)
	binding := LaunchContext{WorkspaceID: "personal", ActorAccountID: "account_1"}
	ctx := context.Background()
	if _, err := store.Environment(ctx, binding, bundle); err != nil {
		t.Fatalf("initial state creation failed: %v", err)
	}
	valid, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(valid)
	if err := os.WriteFile(path, []byte(`{"record":!`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Environment(ctx, binding, bundle); err == nil {
		t.Fatal("malformed persisted state was accepted")
	} else {
		var syntaxErr *json.SyntaxError
		if !errors.Is(err, ErrObservationLost) || !errors.Is(err, ErrInvalidSnapshot) || !errors.As(err, &syntaxErr) {
			t.Fatalf("malformed state did not retain its JSON cause: %T %v", err, err)
		}
		if strings.Contains(err.Error(), root) || strings.Contains(err.Error(), "unexpected EOF") {
			t.Fatal("malformed-state error exposed a private path or parser text")
		}
	}
	if err := os.WriteFile(path, valid, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Environment(ctx, binding, bundle); err != nil {
		t.Fatalf("valid persisted state did not recover: %v", err)
	}
}

func newLayerErrorFixture(t *testing.T, path string, established bool) (*LayerStore, api.VaultLayerContext) {
	t.Helper()
	material := environmentkey.Material{Generation: 7}
	copy(material.Private[:], bytes.Repeat([]byte{0x37}, 32))
	public, err := material.Public()
	if err != nil {
		t.Fatal(err)
	}
	keySource := &layerStaticHostKey{material: material}
	marker := &layerTestMarker{established: established}
	store, err := NewLayerStore(LayerConfig{Path: path, Issuer: "https://control.example", AccountID: "account_1", MachineID: "machine_1", InstallationGeneration: 11, Keys: keySource, Marker: marker})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		material.Destroy()
		keySource.material.Destroy()
	})
	recipient := api.VaultLayerRecipient{RecipientAccount: "account_1", MachineID: "machine_1", InstallationGeneration: 11, HostKeyGeneration: 7, HostPublic: base64.RawURLEncoding.EncodeToString(public[:])}
	bundle := api.VaultLayerContext{Recipient: recipient, WorkspaceID: "personal", ActorAccountID: "account_1", MachineID: "machine_1"}
	return store, bundle
}

// The production page interface lets this fixture supply signed ciphertext; the
// store still owns pagination integrity, decryption, and durable publication.
type layerTestRecordPages map[string]api.VaultRecordsPage

func (p layerTestRecordPages) VaultRecordPage(_ context.Context, _ LaunchContext, source api.VaultLayerSource, after, through uint64, _ string) (api.VaultRecordsPage, error) {
	page := p[layerCoordinate(source)]
	page.AfterSequence = after
	return page, nil
}
