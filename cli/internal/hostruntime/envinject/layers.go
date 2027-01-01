// Package envinject puts the account's and team's ENV variables into the environment of processes a machine starts,
// without writing values to disk.
package envinject

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	env "github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/environmentkey"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
)

type LayerConfig struct {
	Path, Issuer, AccountID, MachineID string
	InstallationGeneration             uint64
	Keys                               environmentkey.Source
	Marker                             environmentkey.LayerGenesisMarker
	Records                            LayerRecordSource
	// Kept are the contexts that must stay deliverable while Paperboat cannot be reached, the newest first; nil is none.
	Kept func() []api.VaultLayerContext
}
type LayerRecordSource interface {
	VaultRecordPage(context.Context, LaunchContext, api.VaultLayerSource, uint64, uint64, string) (api.VaultRecordsPage, error)
}

type layerFloor struct {
	RecordFloors   []layerRecordFloor         `json:"record_floors,omitempty"`
	RecordSequence uint64                     `json:"record_sequence"`
	Records        []api.VaultRecordState     `json:"records,omitempty"`
	ObservationSeq uint64                     `json:"observation_seq"`
	ObservedState  string                     `json:"observed_state"`
	Pending        *api.VaultLayerObservation `json:"pending,omitempty"`
	Generation     uint64                     `json:"generation"`
	DocumentID     string                     `json:"document_id"`
	Fence          uint64                     `json:"fence"`
	Epoch          uint64                     `json:"epoch"`
	Revision       uint64                     `json:"revision"`
	SourceID       string                     `json:"source_id"`
}
type layerHighWater struct {
	Schema                 string                `json:"schema"`
	AccountID              string                `json:"account_id"`
	MachineID              string                `json:"machine_id"`
	InstallationGeneration uint64                `json:"installation_generation"`
	HostKeyGeneration      uint64                `json:"host_key_generation"`
	HostPublic             string                `json:"host_public"`
	Floors                 map[string]layerFloor `json:"floors"`
}
type LayerStore struct {
	mu     sync.Mutex
	config LayerConfig
	write  func(string, []byte, any) error
}

func NewLayerStore(c LayerConfig) (*LayerStore, error) {
	if !filepath.IsAbs(c.Path) || c.Issuer == "" || !validIdentifier(c.AccountID) || !validIdentifier(c.MachineID) || c.InstallationGeneration == 0 || c.Keys == nil || c.Marker == nil {
		return nil, ErrInvalidSnapshot
	}
	return &LayerStore{config: c, write: writeLayerState}, nil
}
func layerCoordinate(s api.VaultLayerSource) string {
	return s.WorkspaceID + "\x00" + s.OwnerKind + "\x00" + s.OwnerID + "\x00" + s.MachineID
}

// Environment accepts only a fresh, machine-authenticated context. Values never
// enter persistent state; authenticated floors survive restart and cache loss.
func (s *LayerStore) Environment(ctx context.Context, binding LaunchContext, bundle api.VaultLayerContext) ([]string, error) {
	return s.environment(ctx, binding, bundle, nil)
}

// EnvironmentWithScopes is Environment that also says which layer each name came from: "team", "personal"
// (the account's own values on every machine) or "machine" (this machine's override). Names only, no values.
func (s *LayerStore) EnvironmentWithScopes(ctx context.Context, binding LaunchContext, bundle api.VaultLayerContext) ([]string, map[string]string, error) {
	scopes := map[string]string{}
	values, err := s.environment(ctx, binding, bundle, scopes)
	return values, scopes, err
}

var layerScopeNames = [...]string{"team", "personal", "machine"}

func (s *LayerStore) environment(ctx context.Context, binding LaunchContext, bundle api.VaultLayerContext, scopes map[string]string) ([]string, error) {
	if ctx == nil || s == nil {
		return nil, ErrInvalidSnapshot
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.config
	r := bundle.Recipient
	if bundle.WorkspaceID != binding.WorkspaceID || bundle.ActorAccountID != binding.ActorAccountID || bundle.MachineID != c.MachineID || r.RecipientAccount != c.AccountID || r.MachineID != c.MachineID || r.InstallationGeneration != c.InstallationGeneration || len(bundle.Layers) > 3 {
		return nil, ErrInvalidSnapshot
	}
	if binding.WorkspaceID == "personal" && binding.ActorAccountID != c.AccountID {
		return nil, ErrInvalidSnapshot
	}
	material, err := c.Keys.Load(ctx)
	if err != nil {
		return nil, err
	}
	defer material.Destroy()
	public, err := material.Public()
	if err != nil || r.HostKeyGeneration != material.Generation || r.HostPublic != base64.RawURLEncoding.EncodeToString(public[:]) {
		return nil, ErrInvalidSnapshot
	}
	integrity, err := material.StateIntegrityKey()
	if err != nil {
		return nil, err
	}
	defer clear(integrity[:])
	floor := layerHighWater{}
	established, err := c.Marker.LayerGenesisEstablished()
	if err != nil {
		return nil, err
	}
	missing, err := readLayerState(c.Path, integrity[:], &floor)
	if missing {
		if established {
			return nil, errors.Join(ErrObservationLost, err)
		}
		floor = layerHighWater{Schema: "paperboat.environment-layer-high-water/v1", AccountID: c.AccountID, MachineID: c.MachineID, InstallationGeneration: c.InstallationGeneration, HostKeyGeneration: material.Generation, HostPublic: r.HostPublic, Floors: map[string]layerFloor{}}
	} else if err != nil {
		return nil, errors.Join(ErrObservationLost, err)
	}
	if !established && floor.Schema == "paperboat.environment-layer-high-water/v1" && floor.AccountID == c.AccountID && floor.MachineID == c.MachineID && floor.InstallationGeneration < c.InstallationGeneration && floor.HostKeyGeneration < material.Generation {
		floor = layerHighWater{Schema: "paperboat.environment-layer-high-water/v1", AccountID: c.AccountID, MachineID: c.MachineID, InstallationGeneration: c.InstallationGeneration, HostKeyGeneration: material.Generation, HostPublic: r.HostPublic, Floors: map[string]layerFloor{}}
	}
	if floor.Schema != "paperboat.environment-layer-high-water/v1" || floor.AccountID != c.AccountID || floor.MachineID != c.MachineID || floor.InstallationGeneration != c.InstallationGeneration || floor.HostKeyGeneration != material.Generation || floor.HostPublic != r.HostPublic || floor.Floors == nil || len(floor.Floors) > 1024 {
		return nil, ErrInvalidSnapshot
	}
	if err := validateRecordFloors(floor.Floors); err != nil {
		return nil, err
	}
	committedFloor := floor
	committedFloor.Floors = make(map[string]layerFloor, len(floor.Floors))
	for coordinate, previous := range floor.Floors {
		committedFloor.Floors[coordinate] = previous
	}
	// Retain rollback floors for previous workspaces, but only cache the current three sources and those of kept answers.
	active := map[string]bool{}
	for _, delivery := range bundle.Layers {
		active[layerCoordinate(delivery.Source)] = true
	}
	kept := c.keptCoordinates()
	for coordinate, previous := range floor.Floors {
		if !active[coordinate] && !slices.Contains(kept, coordinate) {
			previous.Records = nil
			floor.Floors[coordinate] = previous
		}
	}
	values := map[string][]byte{}
	byFold := map[string]string{}
	defer func() {
		for _, v := range values {
			clear(v)
		}
	}()
	seen := map[int]bool{}
	layers := append([]api.VaultLayerDelivery(nil), bundle.Layers...)
	rank := func(source api.VaultLayerSource) (int, bool) {
		if source.WorkspaceID != binding.WorkspaceID {
			return 0, false
		}
		if source.OwnerKind == "team" {
			return 0, binding.WorkspaceID != "personal" && source.OwnerID == binding.WorkspaceID && source.MachineID == ""
		}
		if source.OwnerKind != "personal" || source.OwnerID != binding.ActorAccountID || binding.ActorAccountID != c.AccountID {
			return 0, false
		}
		if source.MachineID == "" {
			return 1, true
		}
		return 2, source.MachineID == c.MachineID
	}
	sort.Slice(layers, func(i, j int) bool { a, _ := rank(layers[i].Source); b, _ := rank(layers[j].Source); return a < b })
	for _, delivery := range layers {
		n, ok := rank(delivery.Source)
		if !ok || seen[n] || delivery.State != "ready" {
			return nil, ErrNotReady
		}
		seen[n] = true
		recipient := delivery.Recipient
		if recipient.RecipientAccount != r.RecipientAccount || recipient.MachineID != r.MachineID || recipient.InstallationGeneration != r.InstallationGeneration || recipient.HostKeyGeneration != r.HostKeyGeneration || recipient.HostPublic != r.HostPublic {
			return nil, ErrInvalidSnapshot
		}
		writer, err := base64.RawURLEncoding.Strict().DecodeString(delivery.WriterPublic)
		if err != nil {
			return nil, errors.Join(ErrInvalidSnapshot, s.recordLayerFailure(ctx, &committedFloor, integrity[:], public[:], delivery))
		}
		raw, err := base64.RawURLEncoding.Strict().DecodeString(delivery.Envelope)
		if err != nil {
			return nil, errors.Join(ErrInvalidSnapshot, s.recordLayerFailure(ctx, &committedFloor, integrity[:], public[:], delivery))
		}
		layer, err := env.ParseVaultLayer(raw, writer)
		if err != nil {
			return nil, errors.Join(ErrInvalidSnapshot, s.recordLayerFailure(ctx, &committedFloor, integrity[:], public[:], delivery))
		}
		claims := layer.Claims
		sourceID, err := env.ParseDocumentID(delivery.Source.DocumentID)
		if err != nil {
			return nil, ErrInvalidSnapshot
		}
		source := delivery.Source
		if claims.Issuer != c.Issuer || claims.RecipientAccount != r.RecipientAccount || claims.MachineID != r.MachineID || claims.InstallationGeneration != r.InstallationGeneration || claims.HostKeyGeneration != r.HostKeyGeneration || !bytes.Equal(claims.HostPublic, public[:]) || claims.DeliveryGeneration != recipient.DeliveryGeneration || claims.FenceGeneration != recipient.FenceGeneration || layer.ID.String() != recipient.DocumentID || claims.WriterAccount != delivery.WriterAccount || claims.Source.WorkspaceID != source.WorkspaceID || claims.Source.OwnerKind != source.OwnerKind || claims.Source.OwnerID != source.OwnerID || claims.Source.MachineID != source.MachineID || claims.Source.KeyEpoch != source.KeyEpoch || claims.Source.Revision != source.Revision || !bytes.Equal(claims.Source.Digest, sourceID[:]) {
			return nil, ErrInvalidSnapshot
		}
		coordinate := layerCoordinate(source)
		previous := floor.Floors[coordinate]
		if recipient.FenceGeneration < previous.Fence || recipient.DeliveryGeneration < previous.Generation || source.KeyEpoch < previous.Epoch || source.KeyEpoch == previous.Epoch && source.Revision < previous.Revision {
			return nil, ErrInvalidSnapshot
		}
		if recipient.DeliveryGeneration == previous.Generation && previous.Generation > 0 && recipient.DocumentID != previous.DocumentID {
			return nil, ErrInvalidSnapshot
		}
		if source.KeyEpoch == previous.Epoch && source.Revision == previous.Revision && previous.Revision > 0 && source.DocumentID != previous.SourceID {
			return nil, ErrInvalidSnapshot
		}
		scopeKey, err := env.OpenVaultScopeKey(ctx, layer, claims, material.Private[:])
		if err != nil {
			if ctx.Err() == nil {
				err = errors.Join(err, s.recordLayerFailure(ctx, &committedFloor, integrity[:], public[:], delivery))
			}
			return nil, err
		}
		opened, records, recordFloors, err := s.openRecords(ctx, binding, delivery, previous, scopeKey)
		clear(scopeKey)
		if err != nil {
			return nil, err
		}
		overlay(values, byFold, scopes, opened, layerScopeNames[n])
		next := layerFloor{RecordFloors: recordFloors, RecordSequence: delivery.RecordSequence, Records: records, Generation: recipient.DeliveryGeneration, DocumentID: recipient.DocumentID, Fence: recipient.FenceGeneration, Epoch: source.KeyEpoch, Revision: source.Revision, SourceID: source.DocumentID, ObservationSeq: previous.ObservationSeq, ObservedState: previous.ObservedState, Pending: previous.Pending}
		if previous.Generation != next.Generation || previous.DocumentID != next.DocumentID || previous.Fence != next.Fence || previous.ObservedState != "applied" {
			keyID, err := hybridkem.KeyID(public[:])
			if err != nil {
				return nil, err
			}
			next.ObservationSeq++
			next.ObservedState = "applied"
			next.Pending = &api.VaultLayerObservation{WorkspaceID: source.WorkspaceID, OwnerKind: source.OwnerKind, OwnerID: source.OwnerID, SourceMachineID: source.MachineID, DeliveryGeneration: next.Generation, DocumentID: next.DocumentID, FenceGeneration: next.Fence, HostRecipientKeyID: keyID, ObservationSeq: next.ObservationSeq, State: "applied", ObservedAt: time.Now().UTC()}
		}
		floor.Floors[coordinate] = next
	}
	if len(floor.Floors) > 1024 {
		return nil, ErrResourceExhausted
	}
	if err := validateRecordFloors(floor.Floors); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	err = s.write(c.Path, integrity[:], floor)
	for _, coordinate := range slices.Backward(kept) { // too large: the oldest kept values go first
		if previous := floor.Floors[coordinate]; errors.Is(err, ErrResourceExhausted) && !active[coordinate] && previous.Records != nil {
			previous.Records = nil
			floor.Floors[coordinate] = previous
			err = s.write(c.Path, integrity[:], floor)
		}
	}
	if err != nil {
		return nil, err
	}
	if !established {
		if err := c.Marker.EstablishLayerGenesis(); err != nil {
			return nil, err
		}
	}
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	result := make([]string, 0, len(names))
	for _, name := range names {
		result = append(result, name+"="+string(values[name]))
	}
	return result, nil
}

// overlay lets a later layer's names replace the earlier ones. Where names ignore case (Windows) a later layer's Path
// replaces an earlier layer's PATH: one variable, the most specific scope wins. Elsewhere both names stay.
func overlay(values map[string][]byte, byFold map[string]string, scopes map[string]string, opened map[string][]byte, scope string) {
	for name, value := range opened {
		clear(values[name])
		if prior, ok := byFold[FoldName(name)]; ok && prior != name {
			clear(values[prior])
			delete(values, prior)
			delete(scopes, prior)
		}
		byFold[FoldName(name)] = name
		values[name] = value
		if scopes != nil {
			scopes[name] = scope
		}
	}
}

func (s *LayerStore) pendingState(ctx context.Context) (layerHighWater, []byte, error) {
	material, err := s.config.Keys.Load(ctx)
	if err != nil {
		return layerHighWater{}, nil, err
	}
	defer material.Destroy()
	integrity, err := material.StateIntegrityKey()
	if err != nil {
		return layerHighWater{}, nil, err
	}
	floor := layerHighWater{}
	missing, err := readLayerState(s.config.Path, integrity[:], &floor)
	if missing {
		clear(integrity[:])
		return floor, nil, errors.Join(ErrObservationLost, err)
	}
	if err != nil {
		clear(integrity[:])
		return floor, nil, err
	}
	return floor, bytes.Clone(integrity[:]), nil
}

// keptCoordinates are the layers of the contexts in Kept.
func (c LayerConfig) keptCoordinates() []string {
	var kept []string
	if c.Kept != nil {
		for _, answer := range c.Kept() {
			for _, delivery := range answer.Layers {
				kept = append(kept, layerCoordinate(delivery.Source))
			}
		}
	}
	return kept
}

// ForgetRecords removes the sealed values no kept context needs from the state on disk. The floors stay: an older value
// is still refused.
func (s *LayerStore) ForgetRecords(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	floor, key, err := s.pendingState(ctx)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer clear(key)
	held, kept := false, s.config.keptCoordinates()
	for coordinate, value := range floor.Floors {
		if value.Records == nil || slices.Contains(kept, coordinate) {
			continue
		}
		held = true
		value.Records = nil
		floor.Floors[coordinate] = value
	}
	if !held {
		return nil
	}
	return s.write(s.config.Path, key, floor)
}
func (s *LayerStore) PendingObservations(ctx context.Context) ([]api.VaultLayerObservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	floor, key, err := s.pendingState(ctx)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	coordinates := make([]string, 0, len(floor.Floors))
	for coordinate, value := range floor.Floors {
		if value.Pending != nil {
			coordinates = append(coordinates, coordinate)
		}
	}
	sort.Strings(coordinates)
	reports := []api.VaultLayerObservation{}
	for _, coordinate := range coordinates {
		reports = append(reports, *floor.Floors[coordinate].Pending)
	}
	return reports, nil
}
func (s *LayerStore) AcknowledgeObservations(ctx context.Context, reports []api.VaultLayerObservation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	floor, key, err := s.pendingState(ctx)
	if err != nil {
		return err
	}
	defer clear(key)
	for _, report := range reports {
		coordinate := report.WorkspaceID + "\x00" + report.OwnerKind + "\x00" + report.OwnerID + "\x00" + report.SourceMachineID
		value := floor.Floors[coordinate]
		if value.Pending != nil && value.Pending.ObservationSeq == report.ObservationSeq && value.Pending.DocumentID == report.DocumentID && value.Pending.FenceGeneration == report.FenceGeneration {
			value.Pending = nil
			floor.Floors[coordinate] = value
		}
	}
	return s.write(s.config.Path, key, floor)
}

func (s *LayerStore) recordLayerFailure(ctx context.Context, floor *layerHighWater, key, public []byte, delivery api.VaultLayerDelivery) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r, source := delivery.Recipient, delivery.Source
	if r.DeliveryGeneration == 0 || r.DeliveryGeneration > env.MaximumContractInteger || r.FenceGeneration == 0 || r.FenceGeneration > env.MaximumContractInteger || source.KeyEpoch == 0 || source.KeyEpoch > env.MaximumContractInteger || source.Revision == 0 || source.Revision > env.MaximumContractInteger {
		return ErrInvalidSnapshot
	}
	if _, err := env.ParseDocumentID(r.DocumentID); err != nil {
		return err
	}
	if _, err := env.ParseDocumentID(source.DocumentID); err != nil {
		return err
	}
	coordinate := layerCoordinate(source)
	previous := floor.Floors[coordinate]
	if r.FenceGeneration < previous.Fence || r.DeliveryGeneration < previous.Generation || source.KeyEpoch < previous.Epoch || source.KeyEpoch == previous.Epoch && source.Revision < previous.Revision {
		return ErrInvalidSnapshot
	}
	if previous.Generation == r.DeliveryGeneration && previous.DocumentID == r.DocumentID && previous.Fence == r.FenceGeneration && previous.SourceID == source.DocumentID && previous.ObservedState == "failed" {
		return nil
	}
	keyID, err := hybridkem.KeyID(public)
	if err != nil {
		return err
	}
	next := layerFloor{Generation: r.DeliveryGeneration, DocumentID: r.DocumentID, Fence: r.FenceGeneration, Epoch: source.KeyEpoch, Revision: source.Revision, SourceID: source.DocumentID, ObservationSeq: previous.ObservationSeq + 1, ObservedState: "failed"}
	// A failed grant must never discard authenticated record rollback floors.
	next.RecordSequence = previous.RecordSequence
	next.Records = previous.Records
	next.RecordFloors = previous.RecordFloors
	if previous.Epoch > 0 && source.KeyEpoch > previous.Epoch {
		next.Epoch, next.Revision, next.SourceID = previous.Epoch, previous.Revision, previous.SourceID
	}
	code := "environment_projection_invalid"
	next.Pending = &api.VaultLayerObservation{WorkspaceID: source.WorkspaceID, OwnerKind: source.OwnerKind, OwnerID: source.OwnerID, SourceMachineID: source.MachineID, DeliveryGeneration: next.Generation, DocumentID: next.DocumentID, FenceGeneration: next.Fence, HostRecipientKeyID: keyID, ObservationSeq: next.ObservationSeq, State: "failed", ErrorCode: &code, ObservedAt: time.Now().UTC()}
	floor.Floors[coordinate] = next
	if len(floor.Floors) > 1024 {
		return ErrInvalidSnapshot
	}
	if err := s.write(s.config.Path, key, floor); err != nil {
		return err
	}
	return s.config.Marker.EstablishLayerGenesis()
}

func clearLayerValues(values map[string][]byte) {
	for _, value := range values {
		clear(value)
	}
}
