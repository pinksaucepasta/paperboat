package main

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/pinksaucepasta/paperboat/cli/internal/cliout"
	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/cli/internal/session"
	"golang.org/x/term"
)

// The layout follows flutter doctor and tailscale status: one verdict line, one aligned row per healthy area,
// and under each problem the single thing to do. Check codes, machine IDs and the support reference are for -v.
const (
	doctorAreaAccount  = "Account"
	doctorAreaComputer = "This computer"
	doctorAreaNetwork  = "Network"
	doctorAreaMachines = "Machines"
	doctorAreaUpdates  = "Updates"
)

var doctorAreas = []string{doctorAreaAccount, doctorAreaComputer, doctorAreaNetwork, doctorAreaMachines, doctorAreaUpdates}

const doctorLegend = "✓ ok   ! warning   ✗ failed   ? not checked   … in progress"

type doctorRenderOptions struct {
	verbose bool
	colour  bool
	// host is this computer's name, shown in the footer.
	host string
}

func doctorArea(report doctorpkg.Report, check doctorpkg.Check) string {
	switch check.Code {
	case "machine_credentials":
		return doctorAreaAccount
	case "daemon:" + localdaemon.NetworkDownCode, "daemon:" + localdaemon.RelayFailoverCode:
		return doctorAreaNetwork
	case "update_health": // the selected machine's updater
		return doctorAreaMachines
	}
	switch check.Category {
	case "control":
		return doctorAreaAccount
	case "network":
		return doctorAreaNetwork
	case "transport", "machine", "ssh":
		return doctorAreaMachines
	case "update":
		return doctorAreaUpdates
	}
	return doctorAreaComputer
}

// doctorStatusRank orders problems first: fail, warning, pending, unavailable, pass.
func doctorStatusRank(status string) int {
	switch status {
	case doctorpkg.StatusFail:
		return 0
	case doctorpkg.StatusWarning:
		return 1
	case doctorpkg.StatusPending:
		return 2
	case doctorpkg.StatusUnavailable:
		return 3
	}
	return 4
}

func doctorSymbol(status string, colour bool) string {
	symbol, code := "✓", "2"
	switch status {
	case doctorpkg.StatusFail:
		symbol, code = "✗", "1"
	case doctorpkg.StatusWarning:
		symbol, code = "!", "3"
	case doctorpkg.StatusPending:
		symbol, code = "…", "6"
	case doctorpkg.StatusUnavailable:
		symbol, code = "?", "8"
	}
	return cliout.Paint(colour, code, symbol)
}

func doctorProblem(check doctorpkg.Check) bool {
	return check.Status == doctorpkg.StatusFail || check.Status == doctorpkg.StatusWarning
}

// doctorFixLine is the one thing to do about a problem: its command, or the action when no command does it.
func doctorFixLine(check doctorpkg.Check) string {
	if check.Fix != "" {
		return "→ fix: " + check.Fix
	}
	if check.Recovery != "" {
		return "→ " + check.Recovery
	}
	return ""
}

func doctorVerdict(report doctorpkg.Report, colour bool) string {
	problems, unknown, failed, finishing := 0, 0, false, false
	for _, check := range report.Checks {
		switch {
		case check.Code == "daemon" && check.Summary == doctorOwnerStoppedSummary:
			return doctorSymbol(doctorpkg.StatusFail, colour) + " Paperboat is offline (stopped by you) → run `pb service start`"
		case doctorProblem(check):
			problems++
			failed = failed || check.Status == doctorpkg.StatusFail
		case check.Status == doctorpkg.StatusUnavailable:
			unknown++
		case check.Status == doctorpkg.StatusPending && !doctorUpdateSettling(check):
			finishing = true
		}
	}
	switch {
	case problems > 0:
		status, noun := doctorpkg.StatusWarning, "problem needs"
		if failed {
			status = doctorpkg.StatusFail
		}
		if problems > 1 {
			noun = "problems need"
		}
		return fmt.Sprintf("%s %d %s your attention", doctorSymbol(status, colour), problems, noun)
	case finishing:
		return doctorSymbol(doctorpkg.StatusPending, colour) + " Paperboat is finishing something; there is nothing for you to do"
	case unknown > 0:
		noun := "checks"
		if unknown == 1 {
			noun = "check"
		}
		return fmt.Sprintf("%s Paperboat is healthy (%d %s could not be run; -v shows why)", doctorSymbol(doctorpkg.StatusPass, colour), unknown, noun)
	}
	return doctorSymbol(doctorpkg.StatusPass, colour) + " Paperboat is healthy"
}

// doctorUpdateSettling is a new version in its health check, the normal ten minutes after every update: the
// computer works, so it reads as healthy with a note. A failed or rolled-back activation is a warning. The JSON
// check stays pending (and overall "starting") for scripts that wait for the update to settle.
func doctorUpdateSettling(check doctorpkg.Check) bool {
	return check.Code == "update_activation" && check.Status == doctorpkg.StatusPending
}

// doctorPassPhrase is what a passing check measured, in a few words, or "" when it adds nothing to the row.
// A phrase never claims more than the check's own summary.
func doctorPassPhrase(report doctorpkg.Report, check doctorpkg.Check) string {
	switch check.Code {
	case "authentication":
		return "signed in, accepted by the server"
	case "daemon":
		return "background service ready"
	case "hostd":
		if check.Summary == hostdAnswersSummary {
			return "host service ready"
		}
	case "clock":
		return "clock ok"
	case "udp_ipv4", "udp_ipv6":
		return "UDP sockets ok"
	case "captive_portal":
		return "no captive portal"
	case "machine_runtime":
		if report.Machine != nil {
			return report.Machine.Alias + " is ready"
		}
	case "peer_reachability":
		switch check.SelectedPath {
		case "direct":
			return "connected directly"
		case "peer_relay", "regional_relay":
			return "connected through a relay"
		}
		return "connected"
	case "peer_paths":
		text := strings.TrimSuffix(strings.TrimPrefix(check.Summary, "Paths: "), ".")
		if strings.HasPrefix(text, "No ") {
			text = "no " + strings.TrimPrefix(text, "No ")
		}
		return strings.ReplaceAll(text, ". ", "; ")
	case "update_activation":
		if check.Summary != noUpdateSummary {
			return strings.TrimSuffix(check.Summary, ".") // an update in its health check
		}
		return "no update in progress"
	}
	return ""
}

// doctorHealthyRow collapses an area without problems into one line. checks is sorted worst first.
func doctorHealthyRow(report doctorpkg.Report, area string, checks []doctorpkg.Check) (status, text string) {
	var phrases []string
	passed := 0
	for _, check := range checks {
		if check.Status != doctorpkg.StatusPass {
			continue
		}
		passed++
		if phrase := doctorPassPhrase(report, check); phrase != "" && !slices.Contains(phrases, phrase) {
			phrases = append(phrases, phrase)
		}
	}
	if area == doctorAreaNetwork && report.HomeRelay != nil && report.HomeRelay.Region != "" {
		phrases = append(phrases, "home relay "+report.HomeRelay.Region)
	}
	// With nothing to say about what passed, a check that was skipped is the news: "1 check passed" would paint
	// the area green while its main question went unasked (live check 2026-11-30, signed out).
	skipped := slices.IndexFunc(checks, func(c doctorpkg.Check) bool { return strings.HasPrefix(c.Summary, doctorSkippedPrefix) })
	if len(phrases) == 0 && skipped >= 0 {
		passed, checks = 0, checks[skipped:]
	}
	if passed == 0 {
		reason := strings.TrimSuffix(checks[0].Summary, ".")
		if rest, ok := strings.CutPrefix(reason, doctorSkippedPrefix); ok {
			return doctorpkg.StatusUnavailable, "not checked (" + rest + ")"
		}
		return doctorpkg.StatusUnavailable, doctorLowerFirst(reason)
	}
	if len(phrases) == 0 {
		if passed == 1 {
			return doctorpkg.StatusPass, "1 check passed"
		}
		return doctorpkg.StatusPass, fmt.Sprintf("%d checks passed", passed)
	}
	return doctorpkg.StatusPass, strings.Join(phrases, ", ")
}

func doctorLowerFirst(text string) string {
	runes := []rune(text)
	if len(runes) > 1 && unicode.IsUpper(runes[0]) && unicode.IsLower(runes[1]) {
		runes[0] = unicode.ToLower(runes[0])
	}
	return string(runes)
}

type doctorRow struct {
	area   string
	checks []doctorpkg.Check
}

// doctorRows groups the checks by area, areas with a failure first, then with a warning, then the rest in the
// fixed order.
func doctorRows(report doctorpkg.Report) []doctorRow {
	var rows []doctorRow
	for _, area := range doctorAreas {
		row := doctorRow{area: area}
		for _, check := range report.Checks {
			if doctorArea(report, check) != area {
				continue
			}
			if doctorUpdateSettling(check) {
				check.Status = doctorpkg.StatusPass // shown as a note on a healthy row
			}
			row.checks = append(row.checks, check)
		}
		if len(row.checks) == 0 {
			continue
		}
		slices.SortStableFunc(row.checks, func(a, b doctorpkg.Check) int { return doctorStatusRank(a.Status) - doctorStatusRank(b.Status) })
		rows = append(rows, row)
	}
	slices.SortStableFunc(rows, func(a, b doctorRow) int {
		return min(doctorStatusRank(a.checks[0].Status), 2) - min(doctorStatusRank(b.checks[0].Status), 2)
	})
	return rows
}

func writeDoctorReport(output io.Writer, report doctorpkg.Report) {
	renderDoctorReport(output, report, doctorRenderOptions{})
}

func renderDoctorReport(output io.Writer, report doctorpkg.Report, options doctorRenderOptions) {
	if report.StartedService {
		fmt.Fprintln(output, "Started the Paperboat background service (it was not running).")
	}
	fmt.Fprintln(output, doctorVerdict(report, options.colour))
	fmt.Fprintln(output)
	ownerStopped := slices.ContainsFunc(report.Checks, func(c doctorpkg.Check) bool {
		return c.Code == "daemon" && c.Summary == doctorOwnerStoppedSummary
	})
	symbols := map[string]bool{}
	for _, row := range doctorRows(report) {
		worst := row.checks[0].Status
		// With a machine named, this computer's healthy areas are not the question.
		if !options.verbose && report.Machine != nil && (row.area == doctorAreaComputer || row.area == doctorAreaNetwork) && doctorStatusRank(worst) > 2 {
			continue
		}
		if options.verbose {
			fmt.Fprintln(output, row.area)
			for _, check := range row.checks {
				symbols[check.Status] = true
				fmt.Fprintf(output, "  %s %-28s %s\n", doctorSymbol(check.Status, options.colour), check.Code, check.Summary)
				if line := doctorFixLine(check); line != "" && doctorProblem(check) {
					fmt.Fprintf(output, "      %s\n", line)
				}
			}
			continue
		}
		if doctorStatusRank(worst) > 2 {
			status, text := doctorHealthyRow(report, row.area, row.checks)
			symbols[status] = true
			fmt.Fprintf(output, "%s %-14s %s\n", doctorSymbol(status, options.colour), row.area, text)
			continue
		}
		label := row.area
		for _, check := range row.checks {
			if doctorStatusRank(check.Status) > 2 {
				break
			}
			// The verdict line already says the machine was stopped and how to start it.
			if ownerStopped && check.Code == "daemon" {
				continue
			}
			symbols[check.Status] = true
			fmt.Fprintf(output, "%s %-14s %s\n", doctorSymbol(check.Status, options.colour), label, check.Summary)
			if line := doctorFixLine(check); line != "" && doctorProblem(check) {
				fmt.Fprintf(output, "%17s%s\n", "", line)
			}
			label = ""
		}
	}
	fmt.Fprintln(output)
	if symbols[doctorpkg.StatusWarning] || symbols[doctorpkg.StatusFail] || symbols[doctorpkg.StatusPending] || symbols[doctorpkg.StatusUnavailable] {
		fmt.Fprintln(output, doctorLegend)
	}
	footer := []string{}
	if report.Version != "" {
		footer = append(footer, "pb "+report.Version)
	}
	if report.OS != "" {
		footer = append(footer, report.OS+"/"+report.Arch)
	}
	if host := doctorShortHost(options.host); host != "" {
		footer = append(footer, host)
	}
	if report.Server != "" {
		footer = append(footer, report.Server)
	}
	count := fmt.Sprintf("%d checks in %s", len(report.Checks), (time.Duration(report.DurationMS) * time.Millisecond).Round(100*time.Millisecond))
	if !options.verbose {
		count += " (pb doctor -v lists them)"
	}
	fmt.Fprintln(output, strings.Join(append(footer, count), " · "))
	if options.verbose {
		if report.Machine != nil {
			fmt.Fprintf(output, "Machine: %s (%s)\n", report.Machine.Alias, report.Machine.ID)
		}
		fmt.Fprintf(output, "Support reference: %s (pb bugreport attaches it)\n", report.CorrelationID)
	}
}

// doctorShortHost keeps the footer on one line: the first label of the host name, at most 32 characters.
func doctorShortHost(host string) string {
	host, _, _ = strings.Cut(host, ".")
	if runes := []rune(host); len(runes) > 32 {
		return string(runes[:31]) + "…"
	}
	return host
}

// doctorColour prepares a terminal for colour: only a TTY, and never with NO_COLOR (no-color.org).
func doctorColour(output io.Writer) (colour bool, restore func()) {
	file, ok := output.(*os.File)
	if !ok || !term.IsTerminal(int(file.Fd())) {
		return false, func() {}
	}
	restore = session.PrepareConsoleOutput() // a legacy Windows console needs VT processing and UTF-8
	return os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb", restore
}
