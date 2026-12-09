package configsync

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

var ErrWorkspaceReconcilerInvalid = errors.New("invalid config workspace reconciler")

type WorkspaceReconcilerConfig struct {
	HomeRoot              string
	StateRoot             string
	ComparisonStatusPath  string
	Descriptor            RuntimeDescriptor
	MachineSource         SourceConfig
	ApprovedConfiguration *RuntimeDescriptor
	SharedSource          func(context.Context) (SourceConfig, error)
	Resolutions           ConflictResolutionAuthority
	Clock                 func() time.Time
	// MergeConcurrentEdits lets a push-only half merge an edit made on both sides: a bidirectional assignment runs as a
	// pull half and a push half, and neither is bidirectional on its own, so without it nothing ever merges.
	MergeConcurrentEdits bool
	// PushBaselinePath is the push half's baseline of a split assignment. The pull half reads it as a merge ancestor for a
	// file its own baseline has not recorded yet (see adoptPushBaselineAncestors).
	PushBaselinePath string
	// PullBaselinePath is the pull half's baseline of a split assignment. The push half reads it as a merge ancestor for a
	// file the pull half brought in that its own baseline has not recorded yet (see adoptPullBaselineAncestors).
	PullBaselinePath string
}

type pendingBaseline struct {
	CommitID    string
	Value       Baseline
	Resolutions []ConflictResolution
}

type ReconciliationDiagnostics struct {
	Skipped               []PathSummary
	Conflicts             []PathSummary
	ManifestHealth        string
	ManifestRevision      string
	ManagedPathCount      int
	PendingCleanPathCount int
	LastAppliedRevision   string
	LastPublishedRevision string
}

// leavesToOtherDirection reports a resolution that only the other half of a split (pull plus push)
// assignment can carry out. The pull reconciler used to take "keep the machine's version" and
// "force push" too: it acknowledged them without publishing anything, or tried to publish and
// failed the whole sync, so the conflict never resolved and could not be resolved again.
func (r *PlaintextWorkspaceReconciler) leavesToOtherDirection(resolution ConflictResolution) bool {
	switch r.descriptor.Mode {
	case ModePullOnly:
		return r.descriptor.PushRepositoryID != "" && (resolution.Action == "keep_local" || resolution.Action == "force_push")
	case ModePushOnly:
		return r.descriptor.PullRepositoryID != "" && (resolution.Action == "keep_remote" || resolution.Action == "force_pull")
	}
	return false
}

// fenceOtherHalfKeepsLocal keeps a split assignment's pull half from writing over the machine
// content its push half has a pending "keep the machine's version" or force push to publish. The
// pull half runs first in a pass: it pulled a newer repository version over exactly that content,
// the push half then found nothing to publish and acknowledged the force, and the repository never
// got the machine's file (P-11, G-22 windows). all covers a configuration-wide force push.
func fenceOtherHalfKeepsLocal(plan *ReconcilePlan, merged map[string]mergedContent, all bool, paths map[string]bool) {
	if !all && len(paths) == 0 {
		return
	}
	keep := func(path string) bool { return !all && !paths[path] }
	plan.ApplyRemote = slices.DeleteFunc(plan.ApplyRemote, func(path string) bool { return !keep(path) })
	plan.DeleteLocal = slices.DeleteFunc(plan.DeleteLocal, func(path string) bool { return !keep(path) })
	for name := range merged {
		if !keep(name) {
			delete(merged, name)
		}
	}
}

// CombineDirectionalDiagnostics reports a bidirectional assignment's two reconcilers as one:
// a conflict found while pulling is as real as one found while pushing, and a pulled-then-applied
// revision is what the user sees as the last applied one.
func CombineDirectionalDiagnostics(pull, push ReconciliationDiagnostics) ReconciliationDiagnostics {
	push.LastAppliedRevision = pull.LastAppliedRevision
	push.Skipped = uniquePathSummaries(append(append([]PathSummary(nil), pull.Skipped...), push.Skipped...))
	push.Conflicts = uniquePathSummaries(append(append([]PathSummary(nil), pull.Conflicts...), push.Conflicts...))
	push.PendingCleanPathCount += pull.PendingCleanPathCount
	return push
}

// uniquePathSummaries keeps one entry per path, the first one given (the pull half's). The two
// halves keep separate clones and may see the repository at different moments, so one
// disagreement can carry two revisions; listing both made the user resolve an entry the half that
// must carry it out did not recognise (test-a, 2026-10-23). Halves match path resolutions by
// path for the same reason.
func uniquePathSummaries(values []PathSummary) []PathSummary {
	seen := make(map[string]bool, len(values))
	result := values[:0:0]
	for _, value := range values {
		if seen[value.Path] {
			continue
		}
		seen[value.Path] = true
		result = append(result, value)
	}
	return result
}

type DiagnosticsSource interface {
	Diagnostics() ReconciliationDiagnostics
}

type PlaintextWorkspaceReconciler struct {
	mapping               *PathMapping
	homeRoot              string
	stateRoot             string
	comparisonStatusPath  string
	baselinePath          string
	descriptor            RuntimeDescriptor
	machineSource         SourceConfig
	approvedConfiguration RuntimeDescriptor
	sharedSource          func(context.Context) (SourceConfig, error)
	resolutions           ConflictResolutionAuthority
	clock                 func() time.Time
	mergeConcurrentEdits  bool
	pushBaselinePath      string
	pullBaselinePath      string

	mu          sync.Mutex
	pending     *pendingBaseline
	diagnostics ReconciliationDiagnostics
	manifest    Manifest
	observed    map[string]FileState
}

func NewPlaintextWorkspaceReconciler(config WorkspaceReconcilerConfig) (*PlaintextWorkspaceReconciler, error) {
	if !canonicalAbsolutePath(config.HomeRoot) || !canonicalAbsolutePath(config.StateRoot) ||
		(config.ComparisonStatusPath != "" && !canonicalAbsolutePath(config.ComparisonStatusPath)) ||
		validateRuntimeDescriptor(config.Descriptor, Credential{
			EnvironmentID: config.Descriptor.EnvironmentID, MachineID: config.Descriptor.MachineID,
			AssignmentID: config.Descriptor.AssignmentID, AssignmentVersion: config.Descriptor.AssignmentVersion, WarningRevision: config.Descriptor.WarningRevision,
		}) != nil {
		return nil, ErrWorkspaceReconcilerInvalid
	}
	for _, root := range []string{config.HomeRoot, config.StateRoot} {
		if err := checkSafeAbsolutePath(root); err != nil {
			return nil, errors.Join(ErrWorkspaceReconcilerInvalid, err)
		}
		info, err := os.Lstat(root)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, errors.Join(ErrWorkspaceReconcilerInvalid, err)
		}
		resolved, err := filepath.EvalSymlinks(root)
		if err != nil || !mappedPlatformPathsEqual(resolved, root) {
			return nil, errors.Join(ErrWorkspaceReconcilerInvalid, err)
		}
	}
	config.Descriptor.Policy.AbsoluteRuntimeExclusionRoots = append(append([]string(nil), config.Descriptor.Policy.AbsoluteRuntimeExclusionRoots...), config.StateRoot)
	if config.Clock == nil {
		config.Clock = func() time.Time { return serverclock.Now().UTC() }
	}
	approved := config.Descriptor
	if config.ApprovedConfiguration != nil {
		approved = *config.ApprovedConfiguration
	}
	reconciler := &PlaintextWorkspaceReconciler{
		approvedConfiguration: approved, sharedSource: config.SharedSource,
		homeRoot: config.HomeRoot, stateRoot: config.StateRoot, comparisonStatusPath: config.ComparisonStatusPath,
		baselinePath: filepath.Join(config.StateRoot, "baseline.json"),
		descriptor:   config.Descriptor, machineSource: config.MachineSource, resolutions: config.Resolutions,
		clock: config.Clock, mergeConcurrentEdits: config.MergeConcurrentEdits, pushBaselinePath: config.PushBaselinePath,
		pullBaselinePath: config.PullBaselinePath,
	}
	return reconciler, nil
}

func (r *PlaintextWorkspaceReconciler) Reconcile(ctx context.Context, repositoryRoot string, remote RemoteSnapshot) (PreparedPublication, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.recoverResolutionCommit(ctx, remote.Revision); err != nil {
		return PreparedPublication{}, err
	}
	r.pending = nil
	r.diagnostics = ReconciliationDiagnostics{}
	if !canonicalAbsolutePath(repositoryRoot) || remote.Revision == "" {
		return PreparedPublication{}, ErrWorkspaceReconcilerInvalid
	}
	repository, err := git.PlainOpen(repositoryRoot)
	if err != nil {
		return PreparedPublication{}, ErrWorkspaceReconcilerInvalid
	}
	remoteHash := plumbing.NewHash(remote.Revision)
	if remoteHash.IsZero() {
		return PreparedPublication{}, ErrRemoteRevisionChanged
	}
	worktree, err := repository.Worktree()
	if err != nil {
		return PreparedPublication{}, err
	}
	if err := worktree.Reset(&git.ResetOptions{Commit: remoteHash, Mode: git.HardReset}); err != nil {
		return PreparedPublication{}, ErrRemoteRevisionChanged
	}
	if err := ValidateConfigRepository(repositoryRoot); err != nil {
		return PreparedPublication{}, err
	}
	var shared SourceConfig
	var sourceErr error
	if r.sharedSource != nil {
		shared, sourceErr = r.sharedSource(ctx)
	} else {
		shared, sourceErr = LoadSharedSourceConfig(repositoryRoot, DefaultSourceConfigLimits())
	}
	err = sourceErr
	if err != nil {
		r.diagnostics.ManifestHealth = "invalid"
		return PreparedPublication{}, err
	}
	effective, err := MergeSourceConfigs(shared, r.machineSource, r.descriptor.MachineAlias)
	if err != nil {
		return PreparedPublication{}, err
	}
	approved := r.approvedConfiguration
	if !effective.Enabled || effective.Revision != approved.ConfigurationRevision || ProjectionRevision(effective.Mode, effective.AutomaticUpdates, effective.PathRules) != ProjectionRevision(approved.Mode, approved.AutomaticUpdates, approved.PathRules) || !r.targetsMatch(effective) {
		return PreparedPublication{}, ErrConfigurationChanged
	}
	mapping, err := ResolveEffectiveConfig(r.homeRoot, effective)
	if err != nil {
		return PreparedPublication{}, err
	}
	r.mapping = mapping
	if err := recoverApplyJournal(filepath.Join(r.stateRoot, "apply-journal.json"), r.homeRoot, r.descriptor.RepositoryID, r.descriptor.AssignmentID, r.descriptor.Policy.MaxBatchBytes, mapping); err != nil {
		return PreparedPublication{}, err
	}
	manifest := effective.Manifest()
	r.manifest = manifest.Clone()
	r.diagnostics.ManifestRevision = manifest.Revision
	r.diagnostics.ManifestHealth = "healthy"
	if len(manifest.Roots) == 0 {
		r.diagnostics.ManifestHealth = "empty"
	}

	remoteHome := repositoryRoot
	remoteFiles, err := r.mapping.SnapshotContext(ctx, r.descriptor.Policy, manifest, repositoryRoot, false)
	if err != nil {
		return PreparedPublication{}, err
	}
	localFiles, err := r.mapping.SnapshotContext(ctx, r.descriptor.Policy, manifest, repositoryRoot, true)
	if err != nil {
		return PreparedPublication{}, err
	}
	collisions, err := r.remoteCaseCollisions(repository, remoteHash, manifest)
	if err != nil {
		return PreparedPublication{}, err
	}
	for _, skipped := range collisions {
		delete(remoteFiles.Files, skipped.Path)
		if !hasSkipped(remoteFiles.Skipped, skipped.Path) {
			remoteFiles.Skipped = append(remoteFiles.Skipped, skipped)
		}
	}
	// A path one side cannot carry (a link, an unsafe file, a case collision) is left alone on both sides: its absence
	// must not read as a deletion.
	for _, skipped := range localFiles.Skipped {
		delete(remoteFiles.Files, skipped.Path)
	}
	for _, skipped := range remoteFiles.Skipped {
		delete(localFiles.Files, skipped.Path)
	}
	r.diagnostics.Skipped = boundPathSummaries(
		append(append([]PathSummary(nil), localFiles.Skipped...), remoteFiles.Skipped...),
		r.descriptor.Policy.SummaryLimit,
	)
	managed := make(map[string]struct{}, len(localFiles.Files)+len(remoteFiles.Files))
	for path := range localFiles.Files {
		managed[path] = struct{}{}
	}
	for path := range remoteFiles.Files {
		managed[path] = struct{}{}
	}
	r.diagnostics.ManagedPathCount = len(managed)
	baselineFiles := map[string]FileState{}
	baselineRevision := ""
	baselineFrozen := map[string]FrozenPath{}
	if _, statErr := os.Lstat(r.baselinePath); errors.Is(statErr, os.ErrNotExist) {
		// A missing baseline is an explicit first reconciliation. The empty
		// ancestor makes differing local and remote values conflict.
	} else if statErr != nil {
		return PreparedPublication{}, statErr
	} else if baseline, baselineErr := ReadBaseline(r.baselinePath); baselineErr != nil {
		return PreparedPublication{}, baselineErr
	} else if baseline.RepositoryID == r.descriptor.RepositoryID && baseline.AssignmentID == r.descriptor.AssignmentID {
		// A baseline recorded for another repository or assignment is no ancestor of this one, so it is
		// ignored like a missing baseline (differing files conflict). A newer policy keeps the ancestor:
		// files the policy no longer allows are dropped below and the baseline is rewritten with the new
		// policy revision when the sync commits.
		if baseline.MappingRevision == r.mapping.Revision() || len(baseline.PathDestinations) > 0 {
			baselineFiles = baseline.Files
			baselineRevision = baseline.RemoteRevision
			baselineFrozen = baseline.FrozenPaths
			if baseline.MappingRevision != r.mapping.Revision() {
				for name := range baselineFiles {
					target, ok := r.mapping.LocalPath(name)
					if !ok || baseline.PathDestinations[name] != target {
						delete(baselineFiles, name)
						delete(baselineFrozen, name)
					}
				}
			}
		}
		for name := range baselineFiles {
			target, ok := r.mapping.LocalPath(name)
			if !ok || !r.mapping.eligible(name, target, r.descriptor.Policy, manifest) {
				delete(baselineFiles, name)
				delete(baselineFrozen, name)
			}
		}
	}
	r.adoptPushBaselineAncestors(baselineFiles, localFiles.Files, remoteFiles.Files)
	pulledAncestors := r.adoptPullBaselineAncestors(baselineFiles, localFiles.Files, remoteFiles.Files)
	effectiveMode := r.descriptor.Mode
	writesEnabled := r.descriptor.WriteMode == "leased_writes"
	if !writesEnabled && effectiveMode == ModeBidirectional {
		effectiveMode = ModePullOnly
	}
	plan := PlanReconciliationMode(baselineFiles, localFiles.Files, remoteFiles.Files, effectiveMode)
	if !writesEnabled {
		plan.PublishUpdates = nil
		plan.PublishDeletes = nil
	}
	mergedContents := map[string]mergedContent{}
	// The identity of each disagreement is needed up front: a frozen conflict is only still frozen while it is the same one.
	plan.Conflicts = identifyConflicts(
		r.descriptor.RepositoryID, r.descriptor.AssignmentID, remote.Revision,
		localFiles.Files, remoteFiles.Files, plan.Conflicts,
	)
	mergeCandidates, frozenConflicts, ancestors := partitionFrozenConflicts(plan.Conflicts, baselineFrozen)
	for name, revision := range pulledAncestors {
		if _, released := ancestors[name]; !released {
			ancestors[name] = revision
		}
	}
	run := mergeRun{
		repositoryRoot: repositoryRoot, worktree: worktree, remoteHash: remoteHash, remoteHome: remoteHome,
		baselineRevision: baselineRevision, mode: effectiveMode, writesEnabled: writesEnabled,
		baseline: baselineFiles, local: localFiles.Files, remote: remoteFiles.Files, ancestors: ancestors,
		baseHomes: map[string]string{},
	}
	defer run.cleanup()
	mergeCandidates, err = r.mergeByAncestor(ctx, &run, mergeCandidates, &plan, mergedContents)
	if err != nil {
		return PreparedPublication{}, err
	}
	plan.Conflicts = append(frozenConflicts, mergeCandidates...)
	sort.Slice(plan.Conflicts, func(i, j int) bool { return plan.Conflicts[i].Path < plan.Conflicts[j].Path })
	// What the push half of this pass must publish from the machine (see fenceOtherHalfKeepsLocal).
	keepLocalAll, keepLocalPaths := false, map[string]bool{}
	if len(plan.Conflicts) > 0 || r.resolutions != nil {
		plan.Conflicts = identifyConflicts(
			r.descriptor.RepositoryID, r.descriptor.AssignmentID, remote.Revision,
			localFiles.Files, remoteFiles.Files, plan.Conflicts,
		)
		resolved := make([]ConflictResolution, 0)
		forcedPaths := make(map[string]string)
		forcedMode := AssignmentMode("")
		if r.resolutions != nil {
			resolutions, resolutionErr := r.resolutions.Pending(ctx)
			if resolutionErr != nil {
				return PreparedPublication{}, resolutionErr
			}
			for _, resolution := range resolutions {
				if r.leavesToOtherDirection(resolution) {
					if resolution.Valid() && (resolution.Action == "keep_local" || resolution.Action == "force_push") {
						if resolution.Scope == "config" {
							keepLocalAll = true
						} else {
							keepLocalPaths[resolution.Path] = true
						}
					}
					continue
				}
				// A path resolution names one disagreement at one remote head, so a stale one waits.
				// A confirmed force of the whole configuration takes whatever the remote is now:
				// the head the user saw may already have moved, and waiting for it never ends.
				if !resolution.Valid() || resolution.Scope != "config" && resolution.ExpectedRemoteRevision != remote.Revision {
					continue
				}
				if resolution.Scope == "config" {
					switch resolution.Action {
					case "force_pull":
						baselineFiles = cloneFileStates(localFiles.Files)
						forcedMode = ModePullOnly
					case "force_push":
						baselineFiles = cloneFileStates(remoteFiles.Files)
						forcedMode = ModePushOnly
					}
					resolved = append(resolved, resolution)
					continue
				}
				for _, conflict := range plan.Conflicts {
					// By path, not revision: see uniquePathSummaries. The remote head is still fenced
					// above and the server accepts only a revision it listed for this path.
					if resolution.Path != conflict.Path {
						continue
					}
					switch resolution.Action {
					case "keep_local", "force_push":
						setBaselineState(baselineFiles, resolution.Path, remoteFiles.Files)
					case "keep_remote", "force_pull":
						setBaselineState(baselineFiles, resolution.Path, localFiles.Files)
					}
					if resolution.Action == "force_pull" || resolution.Action == "force_push" {
						forcedPaths[resolution.Path] = resolution.Action
					}
					resolved = append(resolved, resolution)
					delete(baselineFrozen, resolution.Path)
					break
				}
			}
			if len(resolved) > 0 {
				planningMode := effectiveMode
				if forcedMode.Valid() {
					planningMode = forcedMode
				}
				plan = PlanReconciliationMode(baselineFiles, localFiles.Files, remoteFiles.Files, planningMode)
				for path, action := range forcedPaths {
					forcePlanPath(&plan, path, action, localFiles.Files, remoteFiles.Files)
				}
				if !writesEnabled {
					plan.PublishUpdates = nil
					plan.PublishDeletes = nil
				}
				plan.Conflicts = identifyConflicts(
					r.descriptor.RepositoryID, r.descriptor.AssignmentID, remote.Revision,
					localFiles.Files, remoteFiles.Files, plan.Conflicts,
				)
			}
		}
		r.diagnostics.Conflicts = boundPathSummaries(plan.Conflicts, r.descriptor.Policy.SummaryLimit)
		if len(plan.Conflicts) > 0 {
			newConflicts := make([]PathSummary, 0, len(plan.Conflicts))
			for _, conflict := range plan.Conflicts {
				if frozen, ok := baselineFrozen[conflict.Path]; !ok || frozen.ConflictRevision != conflict.Revision {
					newConflicts = append(newConflicts, conflict)
				}
			}
			if err := r.preserveConflicts(
				baselineFiles, localFiles.Files, remoteFiles.Files, newConflicts,
				run.baseHomes, remoteHome, baselineRevision, remote.Revision,
			); err != nil {
				return PreparedPublication{}, err
			}
		}
		if len(resolved) > 0 {
			defer func() {
				if r.pending != nil {
					r.pending.Resolutions = append(r.pending.Resolutions, resolved...)
				}
			}()
		}
	}
	fenceOtherHalfKeepsLocal(&plan, mergedContents, keepLocalAll, keepLocalPaths)
	r.diagnostics.PendingCleanPathCount = len(plan.PublishUpdates) + len(plan.PublishDeletes) + len(plan.ApplyRemote) + len(plan.DeleteLocal)

	applyPaths := append(append([]string(nil), plan.ApplyRemote...), plan.DeleteLocal...)
	for name := range mergedContents {
		applyPaths = append(applyPaths, name)
	}
	journalPath := filepath.Join(r.stateRoot, "apply-journal.json")
	if len(applyPaths) > 0 {
		if err := beginApplyJournal(
			journalPath, r.homeRoot, r.descriptor.RepositoryID, r.descriptor.AssignmentID,
			remote.Revision, applyPaths, r.descriptor.Policy.MaxBatchBytes, r.mapping,
		); err != nil {
			return PreparedPublication{}, err
		}
	}
	applySucceeded := false
	defer func() {
		if len(applyPaths) > 0 && !applySucceeded {
			_ = recoverApplyJournal(
				journalPath, r.homeRoot, r.descriptor.RepositoryID, r.descriptor.AssignmentID,
				r.descriptor.Policy.MaxBatchBytes, r.mapping,
			)
		}
	}()
	for _, name := range plan.ApplyRemote {
		value, err := readVerifiedState(repositoryRoot, name, remoteFiles.Files[name], r.descriptor.Policy.MaxFileBytes)
		if err != nil {
			return PreparedPublication{}, err
		}
		if err := r.mapping.write(name, value, remoteFiles.Files[name].Mode); err != nil {
			return PreparedPublication{}, err
		}
	}
	for _, path := range plan.DeleteLocal {
		if err := r.mapping.remove(path); err != nil {
			return PreparedPublication{}, err
		}
	}
	for name, merged := range mergedContents {
		if err := r.mapping.write(name, merged.Value, merged.Mode); err != nil {
			return PreparedPublication{}, err
		}
	}
	if len(applyPaths) > 0 {
		// Retain exactly one bounded, private pre-apply image for deliberate
		// rollback. A later successful apply atomically replaces it.
		//paperboat:allow-source-policy atomic-replacement owner=config-sync reason=journal-to-rollback-retention
		if err := os.Rename(journalPath, filepath.Join(r.stateRoot, "rollback.json")); err != nil {
			return PreparedPublication{}, err
		}
	}
	applySucceeded = true
	if len(applyPaths) > 0 {
		r.diagnostics.LastAppliedRevision = remote.Revision
	}
	for _, name := range plan.PublishUpdates {
		state, ok := localFiles.Files[name]
		if !ok {
			state = FileState{Hash: hashSnapshotBytes(mergedContents[name].Value), Bytes: int64(len(mergedContents[name].Value)), Mode: mergedContents[name].Mode}
		}
		if merged, ok := mergedContents[name]; ok {
			state = FileState{Hash: hashSnapshotBytes(merged.Value), Bytes: int64(len(merged.Value)), Mode: merged.Mode}
		}
		value, err := r.mapping.read(name, state, r.descriptor.Policy.MaxFileBytes)
		if err != nil {
			return PreparedPublication{}, err
		}
		if err := writeMergedTarget(repositoryRoot, name, mergedContent{value, state.Mode}); err != nil {
			return PreparedPublication{}, err
		}
	}
	for _, name := range plan.PublishDeletes {
		if err := removeManagedPath(repositoryRoot, name); err != nil {
			return PreparedPublication{}, err
		}
	}
	if err := worktree.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		return PreparedPublication{}, err
	}
	if !platformHasExecBits {
		if err := keepExecutableIntent(repository); err != nil {
			return PreparedPublication{}, err
		}
	}
	status, err := worktree.Status()
	if err != nil {
		return PreparedPublication{}, err
	}
	if repositoryClean(status) {
		merged, snapshotErr := r.mapping.SnapshotContext(ctx, r.descriptor.Policy, manifest, repositoryRoot, true)
		if snapshotErr != nil {
			return PreparedPublication{}, snapshotErr
		}
		settled := settleConcurrentEdits(merged.Files, localFiles.Files, plan, mergedContents)
		r.observeLocal(settled, plan.DeleteLocal)
		accepted := AcceptedBaseline(baselineFiles, settled, remoteFiles.Files, r.descriptor.Mode, writesEnabled)
		freezeConflictBaseline(accepted, baselineFiles, plan.Conflicts)
		frozen := nextFrozenPaths(baselineFrozen, plan.Conflicts, baselineRevision)
		r.pending = &pendingBaseline{CommitID: remote.Revision, Value: Baseline{
			Format: "paperboat-config-baseline-v1", RepositoryID: r.descriptor.RepositoryID,
			AssignmentID: r.descriptor.AssignmentID, PolicyRevision: r.descriptor.Policy.Revision,
			MappingRevision: r.mapping.Revision(), PathDestinations: r.mapping.destinations(accepted), ManifestRevision: manifest.Revision, SelectedRoots: append([]ManifestRoot{}, manifest.Roots...),
			FrozenPaths: frozen, RemoteRevision: remote.Revision, Files: accepted,
		}}
		r.diagnostics.PendingCleanPathCount = 0
		return PreparedPublication{ExpectedRemoteRevision: remote.Revision, CommitID: remote.Revision, HasChanges: false}, nil
	}
	if err := validateRepositoryBatch(repositoryRoot, status, r.descriptor.Policy); err != nil {
		return PreparedPublication{}, err
	}
	commit, err := worktree.Commit("Synchronize configuration", &git.CommitOptions{
		Author: &object.Signature{Name: "Paperboat", Email: "config@paperboat.invalid", When: r.clock()},
	})
	if err != nil {
		return PreparedPublication{}, err
	}
	merged, err := r.mapping.SnapshotContext(ctx, r.descriptor.Policy, manifest, repositoryRoot, true)
	if err != nil {
		return PreparedPublication{}, err
	}
	settled := settleConcurrentEdits(merged.Files, localFiles.Files, plan, mergedContents)
	r.observeLocal(settled, plan.DeleteLocal)
	accepted := AcceptedBaseline(baselineFiles, settled, settled, r.descriptor.Mode, writesEnabled)
	freezeConflictBaseline(accepted, baselineFiles, plan.Conflicts)
	frozen := nextFrozenPaths(baselineFrozen, plan.Conflicts, baselineRevision)
	r.pending = &pendingBaseline{CommitID: commit.String(), Value: Baseline{
		Format: "paperboat-config-baseline-v1", RepositoryID: r.descriptor.RepositoryID,
		AssignmentID: r.descriptor.AssignmentID, PolicyRevision: r.descriptor.Policy.Revision,
		MappingRevision: r.mapping.Revision(), PathDestinations: r.mapping.destinations(accepted), ManifestRevision: manifest.Revision, SelectedRoots: append([]ManifestRoot{}, manifest.Roots...),
		FrozenPaths: frozen, RemoteRevision: commit.String(), Files: accepted,
	}}
	r.diagnostics.PendingCleanPathCount = 0
	r.diagnostics.LastPublishedRevision = commit.String()
	return PreparedPublication{
		ExpectedRemoteRevision: remote.Revision, CommitID: commit.String(), HasChanges: true,
	}, nil
}

// Rollback restores the last successfully displaced managed paths. It clears
// the reconciliation baseline so the next sync must be reviewed/reconciled
// against the restored local state instead of silently accepting stale state.
func (r *PlaintextWorkspaceReconciler) Rollback() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	err := recoverApplyJournal(filepath.Join(r.stateRoot, "rollback.json"), r.homeRoot, r.descriptor.RepositoryID, r.descriptor.AssignmentID, r.descriptor.Policy.MaxBatchBytes, r.mapping)
	if err != nil {
		return err
	}
	if removeErr := os.Remove(r.baselinePath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		return removeErr
	}
	r.pending = nil
	return nil
}

func hasSkipped(list []PathSummary, path string) bool {
	for _, item := range list {
		if item.Path == path {
			return true
		}
	}
	return false
}

// remoteCaseCollisions lists the files of the remote commit that a case-insensitive peer could not hold side by side.
func (r *PlaintextWorkspaceReconciler) remoteCaseCollisions(repository *git.Repository, commit plumbing.Hash, manifest Manifest) ([]PathSummary, error) {
	head, err := repository.CommitObject(commit)
	if err != nil {
		return nil, ErrRemoteRevisionChanged
	}
	tree, err := head.Tree()
	if err != nil {
		return nil, ErrRemoteRevisionChanged
	}
	var names []string
	if err := tree.Files().ForEach(func(file *object.File) error {
		names = append(names, file.Name)
		return nil
	}); err != nil {
		return nil, ErrRemoteRevisionChanged
	}
	return r.mapping.TreeCaseCollisions(names, r.descriptor.Policy, manifest), nil
}

// adoptPushBaselineAncestors makes a local file that still equals what this machine's push half last published count as
// unchanged for the pull half, so a remote change to it is applied instead of conflicting. The pull half records a file only
// when it sees local and remote agree; a file created and edited on both machines within one poll is never recorded, its
// merge ancestor is empty, and the other machine's already merged result would conflict forever. Git does the same with the
// remote-tracking branch: what we last sent is the base. Only files the remote still has are adopted, so a removal on the
// remote side is never read as a deletion of a file the pull half never saw.
func (r *PlaintextWorkspaceReconciler) adoptPushBaselineAncestors(baseline, local, remote map[string]FileState) {
	if r.pushBaselinePath == "" {
		return
	}
	pushed, err := ReadBaseline(r.pushBaselinePath)
	// A push half writing to another repository says nothing about the one this half pulls from.
	if err != nil || pushed.AssignmentID != r.descriptor.AssignmentID || pushed.RepositoryID != r.descriptor.RepositoryID {
		return
	}
	for name, state := range local {
		if _, known := baseline[name]; known {
			continue
		}
		if remoteState, ok := remote[name]; ok && remoteState != state && pushed.Files[name] == state {
			baseline[name] = state
		}
	}
}

// adoptPullBaselineAncestors gives the push half an ancestor for a file the pull half brought in: the pull half recorded it
// when it wrote it here, so it is what this machine and the remote last shared. Without it, a file the other machine created
// and both machines edited before this half's next pass has no ancestor and the two edits conflict forever (X-03 M>L). It
// returns the revision each adopted file is read from; the merge verifies the content against the recorded hash.
func (r *PlaintextWorkspaceReconciler) adoptPullBaselineAncestors(baseline, local, remote map[string]FileState) map[string]string {
	if r.pullBaselinePath == "" {
		return nil
	}
	pulled, err := ReadBaseline(r.pullBaselinePath)
	// A pull half reading another repository says nothing about the one this half publishes to.
	if err != nil || pulled.AssignmentID != r.descriptor.AssignmentID || pulled.RepositoryID != r.descriptor.RepositoryID {
		return nil
	}
	ancestors := map[string]string{}
	for name, state := range pulled.Files {
		_, known := baseline[name]
		_, localOK := local[name]
		_, remoteOK := remote[name]
		if !known && localOK && remoteOK {
			baseline[name] = state
			ancestors[name] = pulled.RemoteRevision
		}
	}
	return ancestors
}
