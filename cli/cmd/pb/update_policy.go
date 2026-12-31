package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/cliout"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/selfupdate"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/spf13/cobra"
)

func updatePolicyRecoveryCommand(command *cobra.Command) bool {
	path := strings.Fields(command.CommandPath())
	if len(path) > 1 {
		switch path[1] {
		case "update", "login", "logout", "switch", "doctor", "diagnostics", "version", "help", "completion", "daemon", "install", "uninstall", "__service":
			return true
		}
		if strings.HasPrefix(path[1], "__") {
			return true
		}
	}
	switch command.Name() {
	case "cancel", "stop", "close", "delete", "remove", "disconnect", "revoke", "__complete", "__completeNoDesc":
		return true
	}
	return false
}

// cliUpdatePolicyCacheFor is the cache file of the server and configuration a command talks to.
func cliUpdatePolicyCacheFor(command *cobra.Command) (cachePath string, cfg *config.Config, issuer string, ok bool) {
	cfg, err := config.Load(commandFlagString(command, "config"))
	if err != nil {
		return "", nil, "", false // The owning action reports configuration errors.
	}
	issuer = cfg.ServerURL
	if override := commandFlagString(command, "server"); override != "" {
		issuer = override
	}
	issuer, err = config.NormalizeServerURL(issuer)
	if err != nil {
		return "", nil, "", false
	}
	return updatePolicyDependenciesOf(command.Context()).cachePath(issuer, cfg.Path()), cfg, issuer, true
}

// forgetUpdatePolicyAfterRefusal drops the cached policy when the server refused a request as update_required: the
// cache can hold an empty policy for up to an hour, a floor set after it was fetched is invisible to the pre-command
// gate until then, and the commands that follow a server refusal ran to the peer and failed natively (F14-07 on
// the staging fixture: `pb exec` said 'reached but did not open the connection' after `pb machine list` was refused).
func forgetUpdatePolicyAfterRefusal(cachePath string, err error) {
	var refusal *api.APIError
	if cachePath != "" && errors.As(err, &refusal) && refusal.Status == http.StatusUpgradeRequired && refusal.Code == "update_required" {
		_ = os.Remove(cachePath)
	}
}

func checkCLIUpdatePolicy(command *cobra.Command) error {
	deps := updatePolicyDependenciesOf(command.Context())
	if deps.distribution != "official" {
		return nil
	}
	if updatePolicyRecoveryCommand(command) {
		return nil
	}
	cachePath, _, issuer, ok := cliUpdatePolicyCacheFor(command)
	if !ok {
		return nil
	}
	policy, err := freshCLIUpdatePolicy(cachePath)
	if err != nil {
		if policy, err = askCLIUpdatePolicy(command.Context(), issuer, cachePath); err != nil {
			policy, err = readCLIUpdatePolicy(cachePath)
		}
		if err != nil {
			return nil // The server still enforces incompatible requests.
		}
	}
	version := deps.version()
	if !api.UpdatePolicyBehind(policy, version) {
		return nil
	}
	jsonOutput, _ := command.Flags().GetBool("json")
	if api.UpdatePolicyRequired(policy, version, time.Now()) {
		if !jsonOutput {
			fmt.Fprintf(command.ErrOrStderr(), "Update required: Paperboat %s or newer.\n", policy.MinimumVersion)
			if policy.Reason != "" {
				fmt.Fprintln(command.ErrOrStderr(), policy.Reason)
			}
		}
		return &api.APIError{Status: http.StatusUpgradeRequired, Code: "update_required", Details: map[string]any{"minimum_version": policy.MinimumVersion, "enforce_at": policy.EnforceAt}}
	}
	if !jsonOutput {
		fmt.Fprintf(command.ErrOrStderr(), "Update Paperboat before %s: version %s or newer will be required. Run `pb update`.\n", policy.EnforceAt.Local().Format(time.RFC3339), policy.MinimumVersion)
	}
	return nil
}

func updatePolicyClient() *http.Client {
	return &http.Client{Transport: directTransport, Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// askCLIUpdatePolicy asks the server and keeps its answer.
func askCLIUpdatePolicy(ctx context.Context, issuer, cachePath string) (api.UpdatePolicy, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	policy, err := updatePolicyDependenciesOf(ctx).fetch(ctx, issuer, updatePolicyClient())
	if err == nil {
		_ = saveCLIUpdatePolicy(cachePath, policy)
	}
	return policy, err
}

// olderServerNotice says that the server this command talks to is older than this pb, else "". A kept answer that says so is
// asked again: the admin may have updated the server since.
func olderServerNotice(command *cobra.Command) string {
	running := updatePolicyDependenciesOf(command.Context()).version()
	if !releaseindex.IsVersion(running) {
		return ""
	}
	cachePath, _, issuer, ok := cliUpdatePolicyCacheFor(command)
	if !ok {
		return ""
	}
	policy, err := freshCLIUpdatePolicy(cachePath)
	if order, _ := selfupdate.CompareVersions(policy.ServerVersion, running); err != nil || order < 0 {
		if asked, err := askCLIUpdatePolicy(command.Context(), issuer, cachePath); err == nil {
			policy = asked
		}
	}
	ctx, cancel := context.WithTimeout(command.Context(), time.Second)
	defer cancel()
	return api.OlderServerNotice(ctx, issuer, updatePolicyClient(), "pb", running, policy.ServerVersion)
}

// withOlderServer adds that sentence to the message of a failure an older server can cause.
func withOlderServer(command *cobra.Command, message string, err error) string {
	if command == nil || !api.OlderServerMayCause(err) {
		return message
	}
	if notice := olderServerNotice(command); notice != "" {
		return sentence(message) + " " + notice
	}
	return message
}

func writeOlderServerNotice(command *cobra.Command) {
	if notice := olderServerNotice(command); notice != "" {
		cliout.Warning(command.ErrOrStderr(), notice)
	}
}

func commandFlagString(command *cobra.Command, name string) string {
	value, _ := command.Flags().GetString(name)
	return value
}

// cliPolicyCachePath is in the login user's statedir cache; a root command keeps none, so it never leaves a
// root-owned file in the login user's state (B8), and before `pb install` nobody keeps one: a standard user's cache
// created C:\ProgramData\Paperboat, which the installer then refused as another account's (golden G-06).
func cliPolicyCachePath(issuer, configPath string) string {
	if statedir.Privileged() || notInstalled() {
		return ""
	}
	root := filepath.Join(statedir.CacheDir(), "update-policy")
	digest := sha256.Sum256([]byte(issuer + "\x00" + configPath))
	return filepath.Join(root, hex.EncodeToString(digest[:])+".json")
}

// cliUpdatePolicyFresh is how long a fetched policy is used without asking the server again: every command
// checks it, and pb ssh runs per connection (F5-07). The server still refuses incompatible requests.
const cliUpdatePolicyFresh = time.Hour

func freshCLIUpdatePolicy(path string) (api.UpdatePolicy, error) {
	info, err := os.Stat(path)
	if err != nil {
		return api.UpdatePolicy{}, err
	}
	if time.Since(info.ModTime()) >= cliUpdatePolicyFresh {
		return api.UpdatePolicy{}, errors.New("cached update policy is stale")
	}
	return readCLIUpdatePolicy(path)
}

func readCLIUpdatePolicy(path string) (api.UpdatePolicy, error) {
	var policy api.UpdatePolicy
	info, err := os.Lstat(path)
	if err != nil {
		return policy, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > 4096 {
		return policy, errors.New("invalid cached update policy")
	}
	file, err := os.Open(path)
	if err != nil {
		return policy, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return policy, errors.New("invalid cached update policy")
	}
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil || len(data) > 4096 || json.Unmarshal(data, &policy) != nil {
		return policy, errors.New("invalid cached update policy")
	}
	return policy, api.ValidateUpdatePolicy(policy)
}

func saveCLIUpdatePolicy(path string, policy api.UpdatePolicy) error {
	if path == "" || api.ValidateUpdatePolicy(policy) != nil {
		return errors.New("invalid cached update policy")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(policy)
	if err != nil {
		return err
	}
	return atomicfile.Write(path, data, atomicfile.Options{Mode: 0600, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid()})
}
