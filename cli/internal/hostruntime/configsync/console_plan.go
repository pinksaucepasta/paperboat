package configsync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	wire "github.com/pinksaucepasta/paperboat/shared/configsync"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/tailscale/hujson"
)

// PlanRefusal is a configuration the person fixes; Message is shown to them in the web console.
type PlanRefusal struct{ Message string }

func (r *PlanRefusal) Error() string { return r.Message }

// PlanForConsole works out what syncing the asked repository is on this machine, as `pb config sync apply --repository`
// does, and sets the asked direction in the machine's own file when the files say another. The file is written last, after
// everything that can be refused, and only its "mode" changes.
func PlanForConsole(ctx context.Context, sourcePath, home, readRoot, credentialRoot string, request wire.PlanRequest) (wire.Plan, error) {
	if request.RepositoryID == "" || request.Mode != "" && !request.Mode.Valid() {
		return wire.Plan{}, ErrAuthorization
	}
	limits := DefaultSourceConfigLimits()
	machine, err := LoadSourceConfig(sourcePath, limits)
	if err != nil {
		return wire.Plan{}, planRefusal(err, "This machine's config-sync.jsonc")
	}
	shared, _, err := ReadSharedRepositoryConfig(ctx, readRoot, credentialRoot, RepositoryReadAccess{
		RepositoryID: request.RepositoryID, CloneURL: request.CloneURL, Branch: request.Branch, Transport: request.Transport,
		Capability: "repository_contents_read", ExpiresAt: serverclock.Now().Add(time.Minute), SharedConfig: request.SharedConfig,
	}, limits)
	if err != nil {
		return wire.Plan{}, planRefusal(err, "The repository's "+SharedSourceConfigPath)
	}
	effective, err := MergeAssignedConfigs(shared, machine, request.MachineName, home, request.TeamPolicy, request.ReadOnly)
	if err != nil {
		return wire.Plan{}, planRefusal(err, "The config sync files together")
	}
	var changed []byte
	if request.Mode != "" && effective.Mode != request.Mode {
		if changed, err = sourceWithMode(sourcePath, request.Mode, limits.MaxBytes); err != nil {
			return wire.Plan{}, err
		}
		if machine, err = ParseSourceConfig(changed, limits); err != nil {
			return wire.Plan{}, err
		}
		if effective, err = MergeAssignedConfigs(shared, machine, request.MachineName, home, request.TeamPolicy, request.ReadOnly); err != nil {
			return wire.Plan{}, err
		}
	}
	if request.Mode != "" && effective.Mode != request.Mode {
		return wire.Plan{}, &PlanRefusal{"This machine's config-sync.jsonc sets \"mode\" twice. Remove one of them, then try again."}
	}
	if !effective.Enabled {
		return wire.Plan{}, &PlanRefusal{"Config sync is turned off in the config sync files (\"enabled\": false). Remove that line, then start again."}
	}
	for _, target := range []*RepositoryTarget{effective.Pull, effective.Push} {
		// The files' choice comes before the console's, and the sync worker holds the machine to it.
		if target != nil && (!strings.EqualFold(target.Repository, request.RepositoryName) || target.URL != "" || target.Branch != "" && target.Branch != request.Branch) {
			return wire.Plan{}, &PlanRefusal{"The config sync files name another repository, branch or address themselves (\"pull\" or \"push\"). Remove those lines or write the whole name " + strconv.Quote(request.RepositoryName) + " to choose it here, or run `pb config sync apply` on the machine."}
		}
	}
	if _, err := ResolveEffectiveConfig(home, effective); err != nil {
		var rule *PathRuleError
		if errors.As(err, &rule) {
			return wire.Plan{}, &PlanRefusal{rule.Error()}
		}
		return wire.Plan{}, err
	}
	for _, rule := range effective.PathRules {
		if len(rule.ID) > 128 { // the control plane's limit, refused here before the file changes
			return wire.Plan{}, &PlanRefusal{"A path in the config sync files is too long: " + rule.RepositoryPath}
		}
	}
	if changed != nil {
		if err := writeSource(sourcePath, changed); err != nil {
			return wire.Plan{}, err
		}
	}
	return wire.Plan{Revision: effective.Revision, Mode: effective.Mode, AutomaticUpdates: effective.AutomaticUpdates, PathRules: effective.PathRules}, nil
}

// planRefusal says what the person fixes; any other failure stays the machine's.
func planRefusal(err error, file string) error {
	var rule *PathRuleError
	if errors.As(err, &rule) {
		return &PlanRefusal{rule.Error()}
	}
	for _, known := range []struct {
		err     error
		message string
	}{
		{ErrSourceConfigInvalid, file + " is not a valid config sync file. Run `pb config sync validate` on the machine to see why."},
		{ErrRepositoryEmpty, "The repository has no commits yet, or its branch does not exist. Make a first commit on that branch, then start again."},
		{ErrRepositoryBranchMissing, "The repository's branch does not exist. Create it, or connect the repository with another branch."},
		{ErrRepositoryCredentials, "The machine has no working credentials for this repository. Add them there with `pb config repository credentials set`."},
		{ErrRepositoryUnavailable, "The machine could not reach the repository. Check that the address works from there."},
		{ErrRepositoryReadLimit, "The repository is larger than config sync reads. Use a small one that holds only your configuration."},
	} {
		if errors.Is(err, known.err) {
			return &PlanRefusal{known.message}
		}
	}
	return err
}

// sourceWithMode is the machine's file with its "mode" set and everything else, comments included, as it was.
func sourceWithMode(path string, mode AssignmentMode, limit int) ([]byte, error) {
	var data []byte
	if _, err := os.Lstat(path); err == nil {
		if data, _, err = secureReadFile(path, int64(limit)); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	value, err := hujson.Parse(data)
	if err != nil { // absent, empty or only comments: ParseSourceConfig refused everything else
		if value, err = hujson.Parse(append(bytes.TrimRight(data, "\n"), "\n{}\n"...)); err != nil {
			return nil, err
		}
	}
	quoted, err := json.Marshal(mode)
	if err != nil {
		return nil, err
	}
	if err := value.Patch(fmt.Appendf(nil, `[{"op":"add","path":"/mode","value":%s}]`, quoted)); err != nil {
		return nil, err
	}
	return value.Pack(), nil
}

func writeSource(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(path, data, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1})
}
