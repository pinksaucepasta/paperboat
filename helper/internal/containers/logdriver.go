package containers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// One logging rule for every container of pbh's parts. Their logs must outlive a container, because every
// deploy recreates it, so they go to the host journal through Docker's journald driver. pbh sizes that journal from
// PAPERBOAT_LOG_MAX_SIZE and PAPERBOAT_LOG_KEEP_FREE: a size cap with the oldest lines dropped first and no age limit,
// and it never fills the disk past the free-space floor. Docker's json-file logs (NetBird's and Coolify's choice:
// infrastructure_files/docker-compose.yml.tmpl, app/Actions/Server/InstallDocker.php) are capped too, but they are
// deleted with the container. They are the fallback when the host has no journald.
var (
	journalSocket = "/run/systemd/journal/socket"
	journalDir    = "/var/log/journal"
	// JournalDropIn is pbh's journald setting. pbh install and update write it, and so does `pbh journal`. The 90
	// prefix puts it after the host's own drop-ins.
	JournalDropIn = "/etc/systemd/journald.conf.d/90-paperboat.conf"
	syslogRule    = "/etc/rsyslog.d/00-paperboat.conf"
)

const (
	MaxSizeEnv  = "PAPERBOAT_LOG_MAX_SIZE"
	KeepFreeEnv = "PAPERBOAT_LOG_KEEP_FREE"
	// A week of server logs was 27 GiB on 2026-11-30 (137,000 lines an hour, 1,274 bytes each in the journal).
	defaultMaxSize  = 32 << 30
	defaultKeepFree = 10 << 30
	minMaxSize      = 256 << 20
	// journald also keeps at most SystemMaxFiles files (default 100), and production rotated at about 56 MiB a file:
	// 100 files held 5 GiB, 2.2 days, under a 32 GiB cap (2026-12-14). One file per 8 MiB of cap lets the size bind.
	journalFileFloor = 8 << 20
)

// Components are the names whose logs pbh tags: the journal finds them with `journalctl -t paperboat-<name>`.
var Components = []string{"server", "console", "admin", "proxy", "storage", "relay", "edge"}

// Logging is a container's Docker logging, in the form compose.yaml takes it.
type Logging struct {
	Driver  string            `json:"driver"`
	Options map[string]string `json:"options"`
}

// ContainerLogging is the logging of the component's container: the journal when pbh set it up (journald), else
// rotated json files. The edge's stored capability is "tunnel".
func ContainerLogging(journald bool, component string) Logging {
	if component == "tunnel" {
		component = "edge"
	}
	if journald {
		return Logging{"journald", map[string]string{"tag": "paperboat-" + component}}
	}
	return Logging{"json-file", map[string]string{"max-size": "50m", "max-file": "5"}}
}

func (l Logging) dockerArgs() []string {
	args := []string{"--log-driver", l.Driver}
	keys := make([]string, 0, len(l.Options))
	for k := range l.Options {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "--log-opt", k+"="+l.Options[k])
	}
	return args
}

// journaldAvailable reports whether pbh set up the host journal, the host runs journald and the Docker daemon has
// the journald driver. Any doubt answers false, so the container falls back to json files and never fails to start
// over logging.
func journaldAvailable(ctx context.Context) bool {
	if _, err := os.Stat(JournalDropIn); err != nil {
		return false
	}
	if info, err := os.Stat(journalSocket); err != nil || info.Mode()&os.ModeSocket == 0 {
		return false
	}
	out, err := docker(ctx, "info", "--format", "{{json .Plugins.Log}}")
	return err == nil && strings.Contains(string(out), `"journald"`)
}

// JournalLimits are the journal's size cap and the free space it always leaves on its disk, in bytes.
type JournalLimits struct{ MaxSize, KeepFree uint64 }

// journalLimits takes each limit from its environment variable, else from pbh's previous drop-in (so a value set
// once survives every update, which runs `pbh install` without the operator's environment), else the default. The
// default floor is at most a fifth of a small disk, so a 10 GB host still installs.
func journalLimits(getenv func(string) string, previous string, diskSize uint64) (JournalLimits, error) {
	l := JournalLimits{MaxSize: defaultMaxSize, KeepFree: defaultKeepFree}
	if diskSize != 0 {
		l.KeepFree = min(l.KeepFree, diskSize/5)
	}
	for _, s := range []struct {
		env, key string
		value    *uint64
	}{{MaxSizeEnv, "SystemMaxUse", &l.MaxSize}, {KeepFreeEnv, "SystemKeepFree", &l.KeepFree}} {
		if kept, err := strconv.ParseUint(lastValue(previous, s.key), 10, 64); err == nil {
			*s.value = kept
		}
		if raw := getenv(s.env); raw != "" {
			n, err := parseSize(raw)
			if err != nil {
				return l, fmt.Errorf("%s=%q: %w", s.env, raw, err)
			}
			*s.value = n
		}
	}
	if l.MaxSize < minMaxSize {
		return l, fmt.Errorf("%s is %s, below the smallest log cap of %s", MaxSizeEnv, gib(l.MaxSize), gib(minMaxSize))
	}
	if l.KeepFree == 0 {
		return l, fmt.Errorf("%s is 0, which would let the journal fill the disk", KeepFreeEnv)
	}
	if diskSize != 0 && l.KeepFree >= diskSize {
		return l, fmt.Errorf("%s is %s, not below the %s disk that holds the journal", KeepFreeEnv, gib(l.KeepFree), gib(diskSize))
	}
	return l, nil
}

// parseSize reads bytes with an optional K, M, G or T suffix (powers of 1024, as journald counts them).
func parseSize(raw string) (uint64, error) {
	s := strings.ToUpper(strings.TrimSpace(raw))
	shift := 0
	if i := strings.IndexAny(s, "KMGT"); i >= 0 && i == len(s)-1 {
		shift = 10 * (1 + strings.IndexByte("KMGT", s[i]))
		s = s[:i]
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil || n > (1<<63)>>shift {
		return 0, errors.New("want a size such as 32G, 500M or a number of bytes")
	}
	return n << shift, nil
}

// journalRoom is how much the journal may hold now: its cap, or less when holding more would take the disk below
// the floor. used is the journal's own size, free the rest of its disk's free space.
func journalRoom(l JournalLimits, used, free uint64) uint64 {
	if used+free <= l.KeepFree {
		return 0
	}
	return min(l.MaxSize, used+free-l.KeepFree)
}

// maxFiles is the SystemMaxFiles that keeps the file count from binding before the size cap.
func (l JournalLimits) maxFiles() uint64 { return max(100, l.MaxSize/journalFileFloor) }

func (l JournalLimits) dropIn() string {
	return fmt.Sprintf(`# Written by pbh from %s and %s (sizes in bytes); pbh install, update and pbh journal rewrite it.
[Journal]
Storage=persistent
SystemMaxUse=%d
SystemKeepFree=%d
SystemMaxFiles=%d
MaxRetentionSec=0
# Docker sends every container's lines, so they count against docker.service's rate; the server bursts far past
# journald's default 10,000 per 30 s.
RateLimitIntervalSec=30s
RateLimitBurst=100000
`, MaxSizeEnv, KeepFreeEnv, l.MaxSize, l.KeepFree, l.maxFiles())
}

// syslogRuleText keeps the tagged lines out of /var/log/syslog: journald forwards every line to rsyslog, which would
// store the server's a second time (about 1.2 GB a day on 2026-11-30) under its own, unrelated rotation.
func syslogRuleText() string {
	text := "# Written by pbh: the journal keeps these lines.\n"
	for _, c := range Components {
		text += fmt.Sprintf(":programname, isequal, \"paperboat-%s\" stop\n", c)
	}
	return text
}

func gib(n uint64) string { return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30)) }

// hostCommand runs one host command (systemctl, rsyslogd, systemd-analyze) and returns its combined output.
func hostCommand(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return string(out), err
}

// SetupJournal sizes the host journal that keeps the containers' logs, and reports whether they
// log to it. A host without journald, or one that refuses the setting, gets json files and a warning on
// out. Only an invalid limit is an error: it is the operator's explicit setting, so it is never silently replaced.
func SetupJournal(ctx context.Context, setting func(string) string, out io.Writer) (bool, error) {
	if info, err := os.Stat(journalSocket); err != nil || info.Mode()&os.ModeSocket == 0 {
		fmt.Fprintln(out, "Logs: this host runs no journald; containers keep rotated json files (50 MB x 5), lost when a container is recreated.")
		return false, nil
	}
	previous, _ := os.ReadFile(JournalDropIn)
	disk := journalDir
	if _, err := os.Stat(disk); err != nil {
		disk = filepath.Dir(disk)
	}
	total, free, err := diskSpace(disk)
	if err != nil {
		fmt.Fprintln(out, "Logs: could not read the free space of", disk+":", err)
	}
	limits, err := journalLimits(setting, string(previous), total)
	if err != nil {
		return false, err
	}
	if err := writeSyslogRule(ctx); err != nil {
		fmt.Fprintln(out, "Logs: WARNING:", err)
	}
	if want := limits.dropIn(); string(previous) != want {
		if err := writeJournalDropIn(ctx, want, previous); err != nil {
			fmt.Fprintf(out, "Logs: WARNING: %v; containers keep rotated json files.\n", err)
			return false, nil
		}
		// journald writes to /var/log/journal only after a flush request. systemd-journal-flush.service makes it at
		// boot, but on a host that had no persistent journal the restarted journald would stay in /run until a reboot.
		if text, err := hostCommand(ctx, "journalctl", "--flush"); err != nil {
			fmt.Fprintf(out, "Logs: WARNING: journalctl --flush failed, so the journal may stay in memory until a reboot: %s\n", strings.TrimSpace(text))
		}
	}
	if setting, _ := hostCommand(ctx, "systemd-analyze", "cat-config", "systemd/journald.conf"); setting != "" {
		for key, want := range map[string]uint64{"SystemMaxUse": limits.MaxSize, "SystemKeepFree": limits.KeepFree, "SystemMaxFiles": limits.maxFiles()} {
			if have := lastValue(setting, key); have != strconv.FormatUint(want, 10) {
				fmt.Fprintf(out, "Logs: WARNING: journald uses %s=%s, not pbh's %d: a later file in /etc/systemd/journald.conf.d or /run/systemd/journald.conf.d overrides it\n", key, have, want)
			}
		}
	}
	used := directorySize(journalDir)
	fmt.Fprintf(out, "Logs: host journal, capped at %s and never below %s free on its disk (now room for %s; set %s and %s to change).\n",
		gib(limits.MaxSize), gib(limits.KeepFree), gib(journalRoom(limits, used, free)), MaxSizeEnv, KeepFreeEnv)
	if !journaldAvailable(ctx) {
		fmt.Fprintln(out, "Logs: WARNING: the Docker daemon has no journald log driver; containers keep rotated json files, lost when a container is recreated.")
		return false, nil
	}
	return true, nil
}

// RemoveJournalSetup undoes SetupJournal for pbh uninstall: it deletes pbh's journald drop-in and rsyslog rule and
// restarts what read them. Journal data already written stays, under journald's own defaults from then on.
func RemoveJournalSetup(ctx context.Context, out io.Writer) error {
	var errs []error
	for _, f := range []struct{ path, unit, verb string }{
		{JournalDropIn, "systemd-journald", "restart"}, {syslogRule, "rsyslog", "try-restart"},
	} {
		if err := os.Remove(f.path); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			errs = append(errs, fmt.Errorf("remove %s: %w", f.path, err))
			continue
		}
		if text, err := hostCommand(ctx, "systemctl", f.verb, f.unit); err != nil {
			errs = append(errs, fmt.Errorf("%s %s after removing %s: %s", f.verb, f.unit, f.path, strings.TrimSpace(text)))
			continue
		}
		fmt.Fprintln(out, "Removed", f.path+"; the logs already written stay.")
	}
	return errors.Join(errs...)
}

func writeSyslogRule(ctx context.Context) error {
	if _, err := exec.LookPath("rsyslogd"); err != nil {
		return nil
	}
	want := syslogRuleText()
	if have, _ := os.ReadFile(syslogRule); string(have) == want {
		return nil
	}
	if err := os.WriteFile(syslogRule, []byte(want), 0o644); err != nil {
		return fmt.Errorf("could not write %s, so rsyslog stores the logs a second time: %w", syslogRule, err)
	}
	if out, err := hostCommand(ctx, "rsyslogd", "-N1"); err != nil {
		os.Remove(syslogRule)
		return fmt.Errorf("rsyslog refused %s, removed it: %s", syslogRule, strings.TrimSpace(out))
	}
	if out, err := hostCommand(ctx, "systemctl", "try-restart", "rsyslog"); err != nil {
		return fmt.Errorf("restarting rsyslog for %s failed: %s", syslogRule, strings.TrimSpace(out))
	}
	return nil
}

// writeJournalDropIn applies text, and puts previous back (or nothing) when journald does not restart with it.
func writeJournalDropIn(ctx context.Context, text string, previous []byte) error {
	if err := os.MkdirAll(filepath.Dir(JournalDropIn), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(JournalDropIn, []byte(text), 0o644); err != nil {
		return fmt.Errorf("could not write %s: %w", JournalDropIn, err)
	}
	if out, err := hostCommand(ctx, "systemctl", "restart", "systemd-journald"); err != nil {
		if len(previous) == 0 {
			os.Remove(JournalDropIn)
		} else {
			os.WriteFile(JournalDropIn, previous, 0o644)
		}
		hostCommand(ctx, "systemctl", "restart", "systemd-journald")
		return fmt.Errorf("journald did not restart with the new %s, the previous setting is back: %s", JournalDropIn, strings.TrimSpace(out))
	}
	return nil
}

// lastValue is the setting journald uses: the last one across journald.conf and its drop-ins.
func lastValue(config, key string) string {
	value := ""
	for _, line := range strings.Split(config, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok && strings.TrimSpace(k) == key {
			value = strings.TrimSpace(v)
		}
	}
	return value
}

func directorySize(dir string) uint64 {
	var total uint64
	filepath.WalkDir(dir, func(_ string, entry os.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() {
			if info, err := entry.Info(); err == nil {
				total += uint64(info.Size())
			}
		}
		return nil
	})
	return total
}
