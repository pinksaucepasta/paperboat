package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/spf13/cobra"
)

// actionHomeDoctor answers "why is something broken": problems first, each with the command that fixes it on Enter,
// then every check, then the full report.
func actionHomeDoctor(command *cobra.Command) error {
	return listScreen[homeChecks]{
		id: "doctor", title: "Diagnostics", detail: "Checking this computer and the Paperboat server",
		load: func(ctx context.Context) (homeChecks, error) { return runHomeChecks(ctx, command), nil },
		menu: func(checks homeChecks) selector.Options {
			return selector.Options{Title: "Diagnostics", Subtitle: doctorSummary(checks.problems), Items: checks.items()}
		},
		act: func(_ homeChecks, selection selector.Result) error { return runHomeCheck(command, selection.Item) },
	}.run(command)
}

func runHomeCheck(command *cobra.Command, choice selector.Item) error {
	switch {
	case choice.ID == "report":
		return cmp.Or(runHomeResult(command, []string{"doctor"}), selector.ErrCanceled)
	case choice.ID == "repair":
		if err := confirmHomeAction(command, "Repair Paperboat on this computer?", "Restarts its background service and fixes its folders."); err != nil {
			return err
		}
		return runConfirmingHomeResult(command, []string{"doctor", "--repair"})
	case choice.ID == "bugreport":
		if err := confirmHomeAction(command, "Send diagnostics to Paperboat support?", "Uploads a redacted report: recent events and status. You get a reference to quote."); err != nil {
			return err
		}
		return runConfirmingHomeResult(command, []string{"bugreport"})
	case choice.ID == "config":
		return actionHomeConfigSync(command)
	case strings.HasPrefix(choice.ID, "recovery-"):
		if args := recoveryCommand(choice.Title); args != nil {
			return runConfirmingHomeResult(command, args)
		}
	}
	return cmp.Or(showHomeText(command, choice.Title, homeDoctorDetail(choice)), selector.ErrCanceled) // it only told something
}

// recoveryCommand is the pb command a recovery text tells the user to run, when it needs nothing filled in.
func recoveryCommand(recovery string) []string {
	for _, args := range [][]string{{"doctor", "--repair"}, {"setup"}, {"pair"}, {"auth", "login"}} {
		if strings.Contains(recovery, "pb "+strings.Join(args, " ")) {
			return args
		}
	}
	return nil
}

var errConfigNotChecked = errors.New("assignment not checked")

type homeChecks struct{ problems, checks []selector.Item }

func (c homeChecks) items() []selector.Item {
	tools := []selector.Item{
		{ID: "repair", Group: "Tools", Title: "Repair this computer", Description: "Restart and fix the background service"},
		{ID: "report", Group: "Tools", Title: "Full report", Description: "Everything pb doctor checks; c copies it"},
		{ID: "bugreport", Group: "Tools", Title: "Send to support", Description: "Upload a redacted report, get a reference"},
	}
	return slices.Concat(c.problems, c.checks, tools)
}

// runHomeChecks looks at this computer and asks the server at the same time.
func runHomeChecks(ctx context.Context, command *cobra.Command) homeChecks {
	var report localDoctorReport
	var server homeServerCheck
	var wait sync.WaitGroup
	wait.Go(func() { report = collectLocalDoctor(ctx) })
	wait.Go(func() { server = checkHomeServer(ctx, command) })
	wait.Wait()

	var checks homeChecks
	problem := func(recovery, detail string) {
		checks.problems = append(checks.problems, selector.Item{ID: fmt.Sprintf("recovery-%d", len(checks.problems)), Group: "Fix these", Title: strings.ToUpper(recovery[:1]) + recovery[1:], Description: detail})
	}
	if server.problem != "" {
		problem(server.problem, server.detail)
	}
	for _, recovery := range report.RecoveryActions {
		detail := "Found on this computer"
		if recoveryCommand(recovery) != nil {
			detail = "Enter runs it"
		}
		if recovery == "run pb setup" {
			detail = "This computer is not added yet. Enter adds it"
		}
		problem(recovery, detail)
	}
	if server.configErr == nil && server.config != nil && configAssignmentEnabled(*server.config) && report.ConfigService == "not_installed" {
		problem("Set up config sync again", "It is switched on for this computer, but its worker is missing")
	}
	check := func(id, title, detail string) {
		checks.checks = append(checks.checks, selector.Item{ID: id, Group: "Checks", Title: title, Description: strings.ReplaceAll(detail, "_", " ")})
	}
	check("auth", "Account", server.account)
	check("backend", "Paperboat server", server.state)
	check("setup", "Setup", report.SetupState)
	check("identity", "This computer's identity", report.IdentityState)
	check("credential", "This computer's key", report.CredentialState)
	check("runtime", "Background service", report.HostRuntime)
	check("workloads", "Running now", diagnosticWorkloads(report))
	checks.checks = append(checks.checks, selector.Item{ID: "inbox", Group: "Checks", Title: "Inbox folder", Description: strings.ReplaceAll(report.InboxState, "_", " ") + " · " + firstNonEmpty(report.InboxPath, "not set")})
	if report.MachineID == "" {
		check("config", "Config sync", "needs this computer to be set up")
	} else {
		check("config", "Config sync", diagnosticConfigSync(report.ConfigService, server.config, server.configErr))
	}
	return checks
}

// homeServerCheck is what the server says about this account and computer.
type homeServerCheck struct {
	account, state  string
	problem, detail string
	config          *api.ConfigAssignment
	configErr       error
}

func checkHomeServer(ctx context.Context, command *cobra.Command) homeServerCheck {
	unchecked := homeServerCheck{account: "not checked", state: "not checked", configErr: errConfigNotChecked}
	d, err := buildDeps(actionContext(command, nil))
	if err != nil {
		unchecked.account, unchecked.problem, unchecked.detail = "saved sign-in could not be read", "Sign in again: pb auth login", userFacingError(err)
		return unchecked
	}
	credential, err := d.auth.Credential()
	if err != nil {
		unchecked.account = diagnosticCredentialFailure(err)
		unchecked.problem, unchecked.detail = "Sign in: pb auth login", unchecked.account
		return unchecked
	}
	if strings.TrimSpace(d.cfg.ServerURL) == "" {
		unchecked.state, unchecked.problem, unchecked.detail = "not set", "Set the Paperboat server in Settings, Advanced", "pb does not know which server to use"
		return unchecked
	}
	client := api.New(d.cfg.ServerURL, credential, nil)
	result := homeServerCheck{state: "connected", configErr: errConfigNotChecked}
	var me api.Me
	var meErr error
	var wait sync.WaitGroup
	wait.Go(func() { me, meErr = client.Me(ctx) })
	if machineID, idErr := configuredMachineID(); idErr == nil && machineID != "" {
		wait.Go(func() {
			assignment, err := client.ConfigAssignment(ctx, machineID)
			result.config, result.configErr = &assignment, err
		})
	}
	wait.Wait()
	if meErr != nil {
		message := userFacingError(meErr)
		result.account, result.state = "not checked", "cannot be used · "+message
		result.problem, result.detail = "Reach the Paperboat server", message
		return result
	}
	result.account = firstNonEmpty(me.Email, me.DisplayName, me.ID)
	return result
}

// doctorSummary is the Diagnostics subtitle: all good, or how many problems are listed first.
func doctorSummary(problems []selector.Item) string {
	if len(problems) == 0 {
		return "Everything works"
	}
	return fmt.Sprintf("%d problem%s", len(problems), plural(len(problems)))
}
