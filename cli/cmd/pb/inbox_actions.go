package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
)

var errOwnerOnlyFileInvalid = errors.New("invalid owner-only file")

// readOwnerOnlyFile reads a file the user passed that only its owner can read or write.
func readOwnerOnlyFile(path string, limit int64) ([]byte, error) {
	return readCheckedFile(path, limit, validateOwnerOnlyRegularFile)
}

// readRuntimeStateFile reads what the runtime publishes in its state root: owner-only and this user's own.
func readRuntimeStateFile(path string, limit int64) ([]byte, error) {
	return readCheckedFile(path, limit, validateRuntimeStateFile)
}

func readCheckedFile(path string, limit int64, validate func(string, os.FileInfo) error) (data []byte, resultErr error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if err := validate(path, info); err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			clear(data)
			data = nil
			resultErr = errors.Join(resultErr, closeErr)
		}
	}()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, opened) {
		return nil, errOwnerOnlyFileInvalid
	}
	if err := validate(path, opened); err != nil {
		return nil, err
	}
	data, err = io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		clear(data)
		return nil, err
	}
	if int64(len(data)) > limit {
		clear(data)
		return nil, errOwnerOnlyFileInvalid
	}
	return data, nil
}

func inboxRequestsCommand(c *command.Context) error {
	if c.Args().Len() != 0 {
		return localArgumentError("pb inbox requests does not accept arguments")
	}
	client, err := backendClient(c)
	if err != nil {
		return err
	}
	maxItems, err := commandListPagingMax(c)
	if err != nil {
		return err
	}
	requests, total, err := client.TeamInboxRequestsPage(c.Context, commandInventoryFilters(c), maxItems)
	if err != nil {
		return friendlyCommandError(err)
	}
	if c.Bool("json") {
		nameRequests(c.Context, client, requests)
		return json.NewEncoder(c.Writer).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": map[string]any{"requests": requests, "total": total}})
	}
	defer writeListFooter(c.ErrWriter, len(requests), total, "requests")
	if len(requests) == 0 {
		fmt.Fprintln(c.Writer, "No team file requests.")
		return nil
	}
	sender := inboxSenders(c.Context, client, requests)
	w := tabwriter.NewWriter(c.Writer, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "REQUEST\tSENDER\tFILES\tSTATUS\tEXPIRES")
	for _, request := range requests {
		fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%s\n", request.RequestID, sender(request), request.FileCount, request.Status, relativeTimestamp(request.ExpiresAt))
	}
	return w.Flush()
}

func inboxDecisionCommand(c *command.Context, action string) error {
	if c.Args().Len() != 1 {
		return localArgumentError("usage: pb inbox approve|decline <request-id>")
	}
	client, err := backendClient(c)
	if err != nil {
		return err
	}
	generation := uint64(c.Uint("generation"))
	if generation == 0 {
		request, getErr := client.TeamInboxRequest(c.Context, c.Args().First())
		if getErr != nil {
			return friendlyCommandError(getErr)
		}
		generation = request.DecisionGeneration
	}
	machineID, _ := configuredMachineID()
	request, err := client.DecideTeamInboxRequest(c.Context, c.Args().First(), action, generation, machineID)
	if err != nil {
		return friendlyCommandError(err)
	}
	if c.Bool("json") {
		return json.NewEncoder(c.Writer).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": request})
	}
	message := "Declined. Nothing is received."
	if action == "approve" {
		destination := firstNonEmpty(request.DestinationMachineName, "this computer")
		if request.Stored && request.HeldMachineID == "" && machineID != "" { // storage delivers to the computer that accepts
			destination = "this computer"
		}
		message = "Accepted. The files arrive in the Inbox of " + destination + "."
	}
	_, err = fmt.Fprintln(c.Writer, message)
	return err
}

func inboxPolicyCommand(c *command.Context) error {
	if c.Args().Len() > 1 {
		return localArgumentError("usage: pb inbox policy [manual|automatic] [--receipt-email]")
	}
	if c.Args().Len() == 1 && c.Args().First() != "manual" && c.Args().First() != "automatic" {
		return localArgumentError("acceptance must be manual or automatic")
	}
	client, err := backendClient(c)
	if err != nil {
		return err
	}
	policy, err := client.TeamInboxPolicy(c.Context)
	if err != nil {
		return friendlyCommandError(err)
	}
	if c.Args().Len() == 1 {
		acceptance := c.Args().First()
		policy.Acceptance, policy.ReceiptEmail = acceptance, c.Bool("receipt-email")
		policy, err = client.SetTeamInboxPolicy(c.Context, policy)
		if err != nil {
			return friendlyCommandError(err)
		}
	}
	if c.Bool("json") {
		return json.NewEncoder(c.Writer).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": policy})
	}
	fmt.Fprintf(c.Writer, "Acceptance: %s\nReceipt email: %t\n", policy.Acceptance, policy.ReceiptEmail)
	if policy.ReceiptEmail {
		if configuration, err := client.ClientConfiguration(c.Context); err == nil && !slices.Contains(configuration.Features, serverfeature.Mail) {
			fmt.Fprintln(c.Writer, "This server sends no email: only a team with its own mail server sends receipts. `pb inbox` lists what arrived.")
		}
	}
	return nil
}

func configuredInboxPath() (string, error) {
	store, err := runtimeIdentityStore()
	if err != nil {
		return "", err
	}
	registration, err := store.Registration()
	if err != nil {
		return "", inboxRegistrationFailure(err)
	}
	if err := inbox.ValidatePath(registration.InboxPath); err != nil {
		return registration.InboxPath, err
	}
	return registration.InboxPath, nil
}

// inboxRegistrationFailure tells a computer that was never added from a registration that cannot be read.
func inboxRegistrationFailure(err error) error {
	if onlyNotExistCause(err) {
		return commandPreparationFailure{step: prepareMachineNotAdded, cause: err}
	}
	return commandPreparationFailure{step: prepareInboxRegistration, cause: err}
}

func inboxPathCommand(c *command.Context) error {
	path, err := configuredInboxPath()
	if err != nil {
		return inboxPathRefusal(path, err)
	}
	if c.Bool("json") {
		return json.NewEncoder(c.Writer).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": map[string]string{"path": path}})
	}
	fmt.Fprintln(c.Writer, path)
	return nil
}

// inboxPathRefusal names the configured folder and the OS cause when ValidatePath refused it (path is "" when the
// registration itself could not be read, which keeps its own error).
func inboxPathRefusal(path string, err error) error {
	if path == "" {
		return err
	}
	return usageError{err: err, refusal: true,
		publicMessage: fmt.Sprintf("This machine's Inbox folder %s cannot be used (%v). Choose another folder with `pb inbox set <folder>`.", path, err)}
}

func inboxSetCommand(c *command.Context) error {
	if c.Args().Len() != 1 {
		return localArgumentError("usage: pb inbox set <directory>")
	}
	return setInboxPath(c, c.Args().First())
}

func inboxResetCommand(c *command.Context) error {
	if c.Args().Len() != 0 {
		return localArgumentError("pb inbox reset does not accept arguments")
	}
	path, err := inbox.DefaultPath()
	if err != nil {
		return err
	}
	return setInboxPath(c, path)
}

// inboxDirectoryArgument turns what the user typed into this computer's own absolute form: `~` is the home directory (a shell
// does not expand it for a Windows program); a relative path or one written for the other OS is refused, naming it.
func inboxDirectoryArgument(typed string) (string, error) {
	path := strings.TrimSpace(typed)
	if home, err := os.UserHomeDir(); err == nil && (path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`)) {
		path = filepath.Join(home, path[1:])
	}
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		form := "a path starting with / (or ~)"
		if filepath.Separator == '\\' {
			form = `a path starting with a drive letter such as C:\ or with \\server\share (or ~)`
		}
		return "", usageError{err: errors.New("inbox path is not absolute"), refusal: true,
			publicMessage: fmt.Sprintf("\"%s\" is not a full path on this computer. Give %s, written the way this computer writes paths.", typed, form)}
	}
	return path, nil
}

func setInboxPath(c *command.Context, typed string) error {
	path, err := inboxDirectoryArgument(typed)
	if err != nil {
		return err
	}
	if err := inbox.EnsurePath(path); err != nil {
		return usageError{err: err, refusal: true,
			publicMessage: fmt.Sprintf("Paperboat cannot use %s as the Inbox (%v). Choose a folder that exists or that you can create, and that you can write to.", path, err)}
	}
	store, err := runtimeIdentityStore()
	if err != nil {
		return err
	}
	registration, err := store.Registration()
	if err != nil {
		return inboxRegistrationFailure(err)
	}
	registration.InboxPath = path
	registration.UpdatedAt = time.Now().UTC()
	if err := store.SaveRegistration(registration); err != nil {
		return err
	}
	if c.Bool("json") {
		return json.NewEncoder(c.Writer).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": map[string]string{"path": path}})
	}
	fmt.Fprintln(c.Writer, path)
	return nil
}
