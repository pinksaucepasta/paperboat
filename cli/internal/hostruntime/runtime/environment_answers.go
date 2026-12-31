//go:build darwin || linux || windows

package runtime

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/envinject"
)

// maximumKeptAnswers bounds the file: one per workspace and person who starts something on this machine.
const maximumKeptAnswers = 32

func (s *layerEnvironmentService) answersFile() string {
	return filepath.Join(s.stateRoot, "environment", "last-answers.json")
}

// restoreAnswers takes over the answers of the host process before this one, so that a machine that starts again while
// Paperboat cannot be reached still delivers ENV. They hold sealed keys only; the sealed values are in the layer store.
func (s *layerEnvironmentService) restoreAnswers(ctx context.Context) {
	s.restore.Do(func() {
		keys, err := productionEnvironmentKeySourceForState(s.stateRoot, s.registration)
		if err != nil {
			return // the lookup says so
		}
		answers, err := envinject.ReadAnswers(context.WithoutCancel(ctx), s.answersFile(), keys)
		if err != nil {
			slog.Warn("the ENV answers kept from before the restart cannot be used", "error", err.Error())
			return
		}
		s.lookupMu.Lock()
		for _, answer := range answers {
			if _, newer := s.lastLayers[answer.Context]; !newer {
				if s.lastLayers == nil {
					s.lastLayers = map[envinject.LaunchContext]layerAnswer{}
				}
				s.lastLayers[answer.Context] = layerAnswer{bundle: answer.Bundle, moves: answer.Moves, restored: true}
			}
		}
		s.lookupMu.Unlock()
		if len(answers) == 0 {
			return
		}
		// Who this machine's ENV is for, until it can register again.
		s.mu.Lock()
		if s.layerRecipient.RecipientAccount == "" {
			s.layerRecipient = answers[0].Bundle.Recipient
		}
		s.mu.Unlock()
	})
}

// keptContexts are the launch contexts whose good answer is kept, the newest first. The caller holds lookupMu.
func (s *layerEnvironmentService) keptContexts() []envinject.LaunchContext {
	contexts, moves := make([]envinject.LaunchContext, 0, len(s.lastLayers)), s.moves()
	for binding, answer := range s.lastLayers {
		if answer.err == nil && answer.current(moves) {
			contexts = append(contexts, binding)
		}
	}
	slices.SortFunc(contexts, func(a, b envinject.LaunchContext) int {
		return cmp.Or(cmp.Compare(s.lastLayers[b].order, s.lastLayers[a].order), cmp.Compare(a.WorkspaceID, b.WorkspaceID), cmp.Compare(a.ActorAccountID, b.ActorAccountID))
	})
	return contexts[:min(len(contexts), maximumKeptAnswers)]
}

// keptLayers are the kept answers, the newest first: the layer store holds their sealed values.
func (s *layerEnvironmentService) keptLayers() []api.VaultLayerContext {
	s.lookupMu.Lock()
	defer s.lookupMu.Unlock()
	var kept []api.VaultLayerContext
	for _, binding := range s.keptContexts() {
		kept = append(kept, s.lastLayers[binding].bundle)
	}
	return kept
}

// saveAnswers writes the good answers when they changed. A refusal is left out, which takes the answer before it away.
func (s *layerEnvironmentService) saveAnswers() {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.lookupMu.Lock()
	contexts := s.keptContexts()
	slices.SortFunc(contexts, func(a, b envinject.LaunchContext) int { // the same answers are the same file
		return cmp.Or(cmp.Compare(a.WorkspaceID, b.WorkspaceID), cmp.Compare(a.ActorAccountID, b.ActorAccountID))
	})
	answers := make([]envinject.Answer, 0, len(contexts))
	for _, binding := range contexts {
		answers = append(answers, envinject.Answer{Context: binding, Bundle: s.lastLayers[binding].bundle, Moves: s.lastLayers[binding].moves})
	}
	s.lookupMu.Unlock()
	raw, err := json.Marshal(answers)
	if err != nil || bytes.Equal(raw, s.savedLayers) {
		return
	}
	if len(answers) == 0 {
		if err := os.Remove(s.answersFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("the ENV answers kept for a restart could not be removed", "error", err.Error())
			return
		}
		s.savedLayers = raw
		return
	}
	keys, err := productionEnvironmentKeySourceForState(s.stateRoot, s.registration)
	if err == nil {
		err = envinject.WriteAnswers(context.Background(), s.answersFile(), keys, answers)
	}
	if err != nil {
		slog.Warn("the ENV answers could not be kept for a restart", "error", err.Error())
		_ = os.Remove(s.answersFile()) // an older answer must not come back
		s.savedLayers = nil
		return
	}
	s.savedLayers = raw
}
