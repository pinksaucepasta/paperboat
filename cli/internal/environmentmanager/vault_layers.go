package environmentmanager

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	env "github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
)

type vaultWorkspaceSourceClient interface {
	GetVaultScopeInWorkspace(context.Context, string, string, string, string) (api.VaultScopeState, error)
	PutVaultScopeInWorkspace(context.Context, string, string, string, string, api.VaultScopePut) (api.VaultScopeState, error)
}

func readScopedVaultSource(ctx context.Context, c VaultDataClient, workspace, kind, owner, machine string) (api.VaultScopeState, error) {
	if scoped, ok := c.(vaultWorkspaceSourceClient); ok {
		return scoped.GetVaultScopeInWorkspace(ctx, workspace, kind, owner, machine)
	}
	return c.GetVaultScope(ctx, kind, owner, machine)
}
func putScopedVaultSource(ctx context.Context, c VaultDataClient, workspace, kind, owner, machine string, in api.VaultScopePut) (api.VaultScopeState, error) {
	if scoped, ok := c.(vaultWorkspaceSourceClient); ok {
		return scoped.PutVaultScopeInWorkspace(ctx, workspace, kind, owner, machine, in)
	}
	return c.PutVaultScope(ctx, kind, owner, machine, in)
}

type VaultLayerClient interface {
	VaultLayerRecipients(context.Context, api.VaultLayerCoordinate) ([]api.VaultLayerRecipient, error)
	PutVaultLayer(context.Context, string, string, api.VaultLayerPut) (api.VaultLayerDelivery, error)
}

// sourceRecipients is what the server answers about who a source goes to.
type sourceRecipients struct {
	machines []api.VaultLayerRecipient
	team     *api.VaultTeamState // the members, for a Team source
	err      error
}

func (v PasswordVault) readSourceRecipients(ctx context.Context, c VaultDataClient, kind, owner, machine string) (out sourceRecipients) {
	layers, ok := v.Client.(VaultLayerClient)
	if !ok {
		out.err = env.ErrInvalid
		return out
	}
	var teamErr error
	reads := []func(){func() {
		out.machines, out.err = layers.VaultLayerRecipients(ctx, api.VaultLayerCoordinate{WorkspaceID: v.scopeWorkspace(kind, owner), OwnerKind: kind, OwnerID: owner, MachineID: machine})
	}}
	if kind == "team" {
		reads = append(reads, func() {
			var state api.VaultTeamState
			state, teamErr = c.GetVaultTeam(ctx, owner)
			out.team = &state
		})
	}
	together(reads)
	if out.err == nil {
		out.err = teamErr
	}
	return out
}

// RefreshSource delivers a complete encrypted source to its currently authorized
// recipients. Recipient discovery grants no new device or Team access.
func (v PasswordVault) RefreshSource(ctx context.Context, kind, owner, machine string) (int, error) {
	return v.refreshSource(ctx, kind, owner, machine, nil)
}

// refreshSource is RefreshSource; with leaveOut, which takes machines out of the recipients the server named, it also
// creates no source that does not exist yet.
func (v PasswordVault) refreshSource(ctx context.Context, kind, owner, machine string, leaveOut func([]api.VaultLayerRecipient) ([]api.VaultLayerRecipient, error)) (int, error) {
	count := 0
	var state api.VaultScopeState
	var stateErr error
	var recipients sourceRecipients
	err := v.withVaultKeysBeside(ctx, func(c VaultDataClient) {
		together([]func(){
			func() {
				state, stateErr = readScopedVaultSource(ctx, c, v.scopeWorkspace(kind, owner), kind, owner, machine)
			},
			func() { recipients = v.readSourceRecipients(ctx, c, kind, owner, machine) },
		})
	}, func(local *config.PasswordVaultRecord, keys *env.VaultKeys, c VaultDataClient) error {
		if leaveOut != nil && stateErr != nil {
			return stateErr
		}
		scope, err := v.ensureRecordAnchor(ctx, local, keys, state, stateErr, kind, owner, machine)
		if err != nil {
			return err
		}
		if stateErr != nil { // the scope is new: the server had no recipients to name for it before
			recipients = v.readSourceRecipients(ctx, c, kind, owner, machine)
		}
		if leaveOut != nil && recipients.err == nil {
			recipients.machines, recipients.err = leaveOut(recipients.machines)
		}
		count, err = v.deliverSource(ctx, local, keys, scope, recipients)
		return err
	})
	return count, err
}

// layerUpload is one machine's layer in a "layer-put" operation. The layers of one source that are uploaded together are
// saved together as that one operation, each with its own operation ID, so a resume repeats each exactly.
type layerUpload struct {
	MachineID string            `json:"machine_id"`
	Layer     api.VaultLayerPut `json:"layer"`
}

// deliverSource seals scope's key to every recipient this writer may give it to and uploads the layers,
// maximumTogether at a time. It returns how many machines were given it.
func (v PasswordVault) deliverSource(ctx context.Context, local *config.PasswordVaultRecord, keys *env.VaultKeys, scope env.VaultScope, recipients sourceRecipients) (int, error) {
	if recipients.err != nil {
		return 0, recipients.err
	}
	key, err := v.recordKey(keys, scope)
	if err != nil {
		return 0, err
	}
	defer clear(key)
	source := scope.Claims
	var uploads []layerUpload
	seen := map[string]bool{}
	for _, recipient := range recipients.machines {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if seen[recipient.MachineID] {
			return 0, ErrIntegrity
		}
		seen[recipient.MachineID] = true
		if !v.mayReceiveLayer(source, recipients.team, recipient) {
			continue
		}
		public, err := base64.RawURLEncoding.Strict().DecodeString(recipient.HostPublic)
		if err != nil {
			return 0, ErrIntegrity
		}
		var previous env.DocumentID
		if recipient.DeliveryGeneration > 0 {
			previous, err = env.ParseDocumentID(recipient.DocumentID)
			if err != nil {
				return 0, ErrIntegrity
			}
		} else if recipient.DocumentID != "" {
			return 0, ErrIntegrity
		}
		layer, err := env.SealVaultScopeKey(ctx, env.VaultLayerClaims{Issuer: v.Issuer, RecipientAccount: recipient.RecipientAccount, MachineID: recipient.MachineID, InstallationGeneration: recipient.InstallationGeneration, HostKeyGeneration: recipient.HostKeyGeneration, HostPublic: public, DeliveryGeneration: recipient.DeliveryGeneration + 1, Previous: previous[:], FenceGeneration: recipient.FenceGeneration, Source: env.VaultLayerSource{WorkspaceID: source.WorkspaceID, OwnerKind: source.OwnerKind, OwnerID: source.OwnerID, MachineID: source.MachineID, KeyEpoch: source.KeyEpoch, Revision: source.Revision, Digest: scope.ID[:]}, WriterAccount: v.AccountID, WriterVaultGeneration: local.Head.Generation}, keys.WriterSeed, key)
		if err != nil {
			return 0, err
		}
		operation, err := newVaultOperationID()
		if err != nil {
			return 0, err
		}
		uploads = append(uploads, layerUpload{MachineID: recipient.MachineID, Layer: api.VaultLayerPut{OperationID: operation, Envelope: vaultEncoded(layer.Raw)}})
	}
	count := 0
	for batch := range slices.Chunk(uploads, maximumTogether) {
		if err := v.stageOperation(ctx, local, "layer-put", source.OwnerKind, source.OwnerID, "", batch); err != nil {
			return count, err
		}
		count += len(batch)
	}
	return count, nil
}

// mayReceiveLayer refuses recipients the control plane may list but this writer
// must not seal to: Personal scope keys go only to the writer's own account,
// a device override only to its own machine, and Team scope keys only to the Team's
// own machines and those of active members who may read. The host key itself is checked by SealVaultScopeKey.
func (v PasswordVault) mayReceiveLayer(c env.VaultScopeClaims, team *api.VaultTeamState, r api.VaultLayerRecipient) bool {
	if r.MachineID == "" || r.RecipientAccount == "" || r.HostKeyGeneration == 0 || r.InstallationGeneration == 0 {
		return false
	}
	if c.MachineID != "" && c.MachineID != r.MachineID {
		return false
	}
	if c.OwnerKind == "personal" {
		return r.RecipientAccount == v.AccountID && c.OwnerID == v.AccountID
	}
	if team == nil {
		return false
	}
	_, ok := vaultTeamActor(*team, r.RecipientAccount, "read")
	return ok || r.TeamOwned
}

// publishLayerOperation uploads the saved layers together. Those the server took, and those it refused for good, leave
// the saved operation; any whose outcome is not proven stay in it, unchanged, for the next resume.
func (v PasswordVault) publishLayerOperation(ctx context.Context, local *config.PasswordVaultRecord) error {
	client, ok := v.Client.(VaultLayerClient)
	if !ok {
		return env.ErrInvalid
	}
	op := local.Operation
	var uploads []layerUpload
	if op == nil || local.Pending != nil || json.Unmarshal(op.Request, &uploads) != nil || len(uploads) == 0 || len(uploads) > maximumTogether {
		return ErrIntegrity
	}
	outcomes := make([]error, len(uploads))
	runs := make([]func(), len(uploads))
	for i, upload := range uploads {
		runs[i] = func() { outcomes[i] = v.publishLayer(ctx, client, local, upload) }
	}
	together(runs)
	var kept []layerUpload
	var unproven error
	var refused *LayerRefreshConflict
	for i, err := range outcomes {
		if err == nil {
			continue
		}
		if refusal, final := err.(*LayerRefreshConflict); final {
			// A needed rotation is the one refusal the person must act on, so it is the one told.
			if refused == nil || refusal.RotationRequired && !refused.RotationRequired {
				refused = refusal
			}
			continue
		}
		kept = append(kept, uploads[i])
		if unproven == nil {
			unproven = err
		}
	}
	if unproven == nil && refused == nil {
		return nil
	}
	result := unproven
	if unproven == nil {
		result = refused
		local.Operation = nil
	} else {
		request, err := json.Marshal(kept)
		if err != nil {
			return &LayerPublicationPending{Cause: errors.Join(unproven, err)}
		}
		remaining := *op
		remaining.Request = request
		local.Operation = &remaining
	}
	if err := v.Store.SavePasswordVault(*local); err != nil {
		return &LayerPublicationPending{Cause: errors.Join(result, err)}
	}
	return result
}

// publishLayer uploads one saved layer. It returns nil when the server holds exactly that layer, a
// *LayerRefreshConflict when the server refused it for good, and any other error when the outcome is not proven.
// It only reads local: several run at once.
func (v PasswordVault) publishLayer(ctx context.Context, client VaultLayerClient, local *config.PasswordVaultRecord, upload layerUpload) error {
	out, err := client.PutVaultLayer(ctx, local.Operation.WorkspaceID, upload.MachineID, upload.Layer)
	if err != nil {
		var rejected *api.APIError
		if errors.As(err, &rejected) && (rejected.Status == 403 && rejected.Code == "forbidden" || rejected.Status == 409 && rejected.Code == "rotation_required") {
			return &LayerRefreshConflict{Cause: err, AuthorityRevoked: rejected.Status == 403, RotationRequired: rejected.Code == "rotation_required"}
		}
		// 404: the machine, or the scope, is gone. The inventory says which: a retry for a removed machine never succeeds.
		if errors.As(err, &rejected) && rejected.Status == 409 && rejected.Code == "version_conflict" || vaultAPIResourceAbsentOnly(err) {
			return v.reconcileLayerConflict(ctx, local, upload, err)
		}
		return &LayerPublicationPending{Cause: err}
	}
	if out.Envelope != upload.Layer.Envelope {
		return ErrIntegrity
	}
	return nil
}

type LayerPublicationPending struct{ Cause error }

func (e *LayerPublicationPending) Error() string {
	return "Encrypted ENV layer publication is pending; resume the saved operation before retrying"
}
func (e *LayerPublicationPending) Unwrap() error { return e.Cause }

// ReconcileLayers accepts current addressed Team keys, refreshes private heads
// across all workspaces, then current Team globals. Server discovery restricts
// read-only members to their own devices.
func (v PasswordVault) ReconcileLayers(ctx context.Context) (int, error) {
	grants, heads, grantsErr, headsErr := v.readPlaces(ctx)
	if grantsErr != nil {
		return 0, grantsErr
	}
	if err := v.syncTeamGrants(ctx, grants); err != nil {
		return 0, err
	}
	if headsErr != nil {
		return 0, headsErr
	}
	places, err := v.places(grants, heads)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, place := range places {
		n, err := v.in(place).RefreshSource(ctx, place.OwnerKind, place.OwnerID, place.MachineID)
		count += n
		if err != nil && !(place.OwnerKind == "team" && vaultAPIResourceAbsentOnly(err)) {
			return count, err
		}
	}
	return count, nil
}

// DeliverMissing is ReconcileLayers for when nobody asked: it asks the server nothing while the vault is locked, changes
// no key of the vault, leaves out machines that wait for a team's approval, and leaves no unfinished operation behind.
func (v PasswordVault) DeliverMissing(ctx context.Context) (int, error) {
	if err := v.dropLayerOperation(); err != nil {
		return 0, err
	}
	v.WorkspaceID = "personal" // only teams whose key is held here
	grants, heads, grantsErr, headsErr := v.readPlaces(ctx)
	if err := errors.Join(grantsErr, headsErr); err != nil {
		return 0, err
	}
	grants = slices.DeleteFunc(grants, func(grant api.VaultGrantState) bool { return !grant.Acknowledged })
	places, err := v.places(grants, heads)
	if err != nil {
		return 0, err
	}
	count := 0
	var failed error
	for _, place := range places {
		n, err := v.in(place).refreshSource(ctx, place.OwnerKind, place.OwnerID, place.MachineID, func(machines []api.VaultLayerRecipient) ([]api.VaultLayerRecipient, error) {
			return v.withoutWaiting(ctx, place.WorkspaceID, machines)
		})
		count += n
		if err == nil || vaultAPIResourceAbsentOnly(err) {
			continue
		}
		failed = errors.Join(failed, err)
		if err := v.dropLayerOperation(); err != nil {
			return count, errors.Join(failed, err)
		}
	}
	return count, failed
}

// dropLayerOperation forgets uploads that did not finish: the server still names their machines, so they are sealed again.
func (v PasswordVault) dropLayerOperation() (resultErr error) {
	unlock, err := v.lock()
	if err != nil {
		return err
	}
	defer func() { resultErr = joinUnlockError(resultErr, unlock) }()
	local, err := v.Store.LoadPasswordVault(v.Issuer, v.AccountID)
	if errors.Is(err, config.ErrSecretNotFound) {
		return ErrVaultLocked
	}
	if err != nil {
		return err
	}
	defer local.Clear()
	switch {
	case len(local.Payload) == 0:
		return ErrVaultLocked
	case local.Pending != nil || local.Operation != nil && local.Operation.Kind != "layer-put":
		return ErrVaultPending
	case local.Operation == nil:
		return nil
	}
	local.Operation = nil
	return v.Store.SavePasswordVault(local)
}

// teamReader is the part of the API client that names the machines waiting for a team's approval.
type teamReader interface {
	GetTeam(context.Context, string) (api.Team, error)
}

var _ teamReader = (*api.Client)(nil)

// withoutWaiting leaves out the machines that wait for the team's approval. Only its owner and admins see everyone's
// requests, so from anyone else other people's own machines are left out too.
func (v PasswordVault) withoutWaiting(ctx context.Context, team string, machines []api.VaultLayerRecipient) ([]api.VaultLayerRecipient, error) {
	if len(machines) == 0 || team == "personal" {
		return machines, nil
	}
	reader, ok := v.Client.(teamReader)
	if !ok {
		return nil, env.ErrInvalid
	}
	state, err := reader.GetTeam(ctx, team)
	if err != nil {
		return nil, err
	}
	seesAll := state.MyRole == "owner" || state.MyRole == "admin"
	return slices.DeleteFunc(machines, func(machine api.VaultLayerRecipient) bool {
		return !seesAll && !machine.TeamOwned && machine.RecipientAccount != v.AccountID || slices.ContainsFunc(state.MachineRequests, func(request api.TeamMachineAdmission) bool {
			return request.State == "pending" && request.MachineID == machine.MachineID
		})
	}), nil
}

func (v PasswordVault) in(place api.VaultLayerCoordinate) PasswordVault {
	v.WorkspaceID = place.WorkspaceID
	return v
}

func (v PasswordVault) readPlaces(ctx context.Context) (grants []api.VaultGrantState, heads api.VaultPersonalScopes, grantsErr, headsErr error) {
	data, err := v.dataClient()
	if err != nil {
		return nil, heads, err, nil
	}
	inventory, ok := v.Client.(interface {
		GetVaultPersonalScopes(context.Context) (api.VaultPersonalScopes, error)
	})
	if !ok {
		return nil, heads, env.ErrInvalid, nil
	}
	together([]func(){
		func() { grants, grantsErr = data.GetVaultGrants(ctx) },
		func() { heads, headsErr = inventory.GetVaultPersonalScopes(ctx) },
	})
	return grants, heads, grantsErr, headsErr
}

// places is every private place of the account, then every Team's.
func (v PasswordVault) places(grants []api.VaultGrantState, heads api.VaultPersonalScopes) ([]api.VaultLayerCoordinate, error) {
	var places []api.VaultLayerCoordinate
	for _, head := range heads.Scopes {
		place := api.VaultLayerCoordinate{WorkspaceID: head.WorkspaceID, OwnerKind: "personal", OwnerID: v.AccountID, MachineID: head.MachineID}
		if head.OwnerKind != "personal" || head.OwnerID != v.AccountID || slices.Contains(places, place) {
			return nil, ErrIntegrity
		}
		places = append(places, place)
	}
	var teams []string
	for _, grant := range grants {
		teams = append(teams, grant.TeamID)
	}
	if v.WorkspaceID != "personal" {
		teams = append(teams, v.WorkspaceID)
	}
	slices.Sort(teams)
	for _, team := range slices.Compact(teams) {
		places = append(places, api.VaultLayerCoordinate{WorkspaceID: team, OwnerKind: "team", OwnerID: team})
	}
	return places, nil
}

// A typed CAS rejection is reconciled against the authorized current source and
// recipient cursor, with publishLayer's meaning of the result. Ambiguous network
// failures retain the exact ciphertext.
func (v PasswordVault) reconcileLayerConflict(ctx context.Context, local *config.PasswordVaultRecord, upload layerUpload, rejected error) error {
	pending := func(err error) error { return &LayerPublicationPending{Cause: errors.Join(rejected, err)} }
	if len(local.Payload) == 0 {
		return pending(ErrIntegrity)
	}
	keys, err := env.ParseVaultKeys(local.Payload)
	if err != nil {
		return pending(ErrIntegrity)
	}
	defer keys.Clear()
	signer := ed25519.NewKeyFromSeed(keys.WriterSeed)
	defer clear(signer)
	raw, err := base64.RawURLEncoding.Strict().DecodeString(upload.Layer.Envelope)
	if err != nil {
		return pending(ErrIntegrity)
	}
	candidate, err := env.ParseVaultLayer(raw, signer.Public().(ed25519.PublicKey))
	if err != nil {
		return pending(ErrIntegrity)
	}
	claims := candidate.Claims
	op := local.Operation
	if claims.Issuer != v.Issuer || claims.WriterAccount != v.AccountID || claims.WriterVaultGeneration != local.Head.Generation || claims.Source.WorkspaceID != op.WorkspaceID || claims.MachineID != upload.MachineID {
		return pending(ErrIntegrity)
	}
	data, err := v.dataClient()
	if err != nil {
		return pending(err)
	}
	state, err := readScopedVaultSource(ctx, data, op.WorkspaceID, claims.Source.OwnerKind, claims.Source.OwnerID, claims.Source.MachineID)
	if err != nil {
		return pending(err)
	}
	source, err := api.DecodeVaultScope(state)
	if err != nil || source.Claims.WorkspaceID != claims.Source.WorkspaceID || source.Claims.OwnerKind != claims.Source.OwnerKind || source.Claims.OwnerID != claims.Source.OwnerID || source.Claims.MachineID != claims.Source.MachineID || source.Claims.KeyEpoch < claims.Source.KeyEpoch || source.Claims.KeyEpoch == claims.Source.KeyEpoch && source.Claims.Revision < claims.Source.Revision {
		return pending(ErrIntegrity)
	}
	client, ok := v.Client.(VaultLayerClient)
	if !ok {
		return pending(ErrIntegrity)
	}
	// Pending-filtered discovery is not sufficient proof of a committed candidate.
	reader, ok := client.(interface {
		VaultAllLayerRecipients(context.Context, api.VaultLayerCoordinate) ([]api.VaultLayerRecipient, error)
	})
	if !ok {
		return pending(ErrIntegrity)
	}
	recipients, err := reader.VaultAllLayerRecipients(ctx, api.VaultLayerCoordinate{WorkspaceID: claims.Source.WorkspaceID, OwnerKind: claims.Source.OwnerKind, OwnerID: claims.Source.OwnerID, MachineID: claims.Source.MachineID})
	if err != nil {
		return pending(err)
	}
	for _, r := range recipients {
		if r.MachineID != claims.MachineID {
			continue
		}
		if r.RecipientAccount == claims.RecipientAccount && (r.InstallationGeneration > claims.InstallationGeneration || r.HostKeyGeneration > claims.HostKeyGeneration) {
			return &LayerRefreshConflict{Cause: rejected}
		}
		if r.RecipientAccount != claims.RecipientAccount || r.InstallationGeneration != claims.InstallationGeneration || r.HostKeyGeneration != claims.HostKeyGeneration || r.HostPublic != base64.RawURLEncoding.EncodeToString(claims.HostPublic) || r.FenceGeneration < claims.FenceGeneration {
			return pending(ErrIntegrity)
		}
		committed := r.DeliveryGeneration == claims.DeliveryGeneration && r.DocumentID == candidate.ID.String()
		superseded := r.DeliveryGeneration >= claims.DeliveryGeneration || r.FenceGeneration > claims.FenceGeneration || source.Claims.KeyEpoch > claims.Source.KeyEpoch || source.Claims.Revision > claims.Source.Revision
		if !committed && !superseded {
			return pending(ErrIntegrity)
		}
		if committed {
			return nil
		}
		return &LayerRefreshConflict{Cause: rejected}
	}
	// An all-state Personal inventory is owner-complete. Team inventory is complete
	// across members only for a still-authorized writer.
	complete := claims.Source.OwnerKind == "personal"
	if !complete {
		team, err := data.GetVaultTeam(ctx, claims.Source.OwnerID)
		if err != nil {
			return pending(err)
		}
		_, complete = vaultTeamActor(team, v.AccountID, "write")
	}
	if complete {
		return &LayerRefreshConflict{Cause: rejected}
	}
	return pending(ErrIntegrity)
}

type LayerRefreshConflict struct {
	RotationRequired bool
	Cause            error
	AuthorityRevoked bool
}

func (e *LayerRefreshConflict) Error() string {
	if e.AuthorityRevoked {
		return "ENV delivery authority was revoked; the saved source remains unchanged"
	}
	return "ENV delivery changed; resume to refresh the machines authorized now from the saved source"
}
func (e *LayerRefreshConflict) Unwrap() error { return e.Cause }
