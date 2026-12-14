package service

// The one service (L9 contract): paperboatd runs as root, started by systemd or launchd, and is the only unit pb
// registers on Linux and macOS. The unit text is fixed: nothing in it comes from the installing account or its
// environment, so paperboatd never runs anything a login user could have chosen.

const (
	// PaperboatdBinary is the pb command on every PATH: a link to the binary the service runs.
	PaperboatdBinary = "/usr/local/bin/pb"
	// PaperboatdLinuxBinary is the binary systemd runs on Linux: below the distribution's root-only /usr/lib (FHS:
	// internal binaries). GitHub's Ubuntu image leaves /usr/local/bin and /opt mode 777, so a user could swap pb there.
	PaperboatdLinuxBinary = "/usr/lib/paperboat/pb"
	// PaperboatdDarwinBinary is the binary launchd runs on macOS: below folders only root can change (Homebrew makes
	// /usr/local/bin user-owned on Intel Macs, so a user could swap a file root runs there).
	PaperboatdDarwinBinary = "/Library/Application Support/Paperboat/bin/pb"
	// PaperboatdSystemdUnit is the Linux unit name.
	PaperboatdSystemdUnit = "paperboatd.service"
	// PaperboatdSystemdPath is the Linux unit file.
	PaperboatdSystemdPath = "/etc/systemd/system/paperboatd.service"
	// PaperboatdEnvironmentFile is the administrator's settings for the service on Linux (optional, root's 0600/0640).
	PaperboatdEnvironmentFile = "/etc/default/paperboatd"
	// PaperboatdLaunchdLabel is the macOS LaunchDaemon label (same value as DaemonLabel).
	PaperboatdLaunchdLabel = "com.pinksaucepasta.paperboatd"
	// PaperboatdLaunchdPath is the macOS LaunchDaemon property list.
	PaperboatdLaunchdPath = "/Library/LaunchDaemons/com.pinksaucepasta.paperboatd.plist"
)

// PaperboatdSystemdUnitText is the whole systemd unit. Type=notify with Before=systemd-user-sessions.service: no
// login starts before paperboatd's READY, sent once the machine guard's fail-closed rules are loaded (the old deny
// unit's guarantee). So paperboatd never waits for network-online (tailscaled.service's network-pre ordering): its
// children retry until the network is up. KillMode=process: paperboatd stops the host child itself and the sessions
// child must outlive a restart of the service. StartLimitIntervalSec=0: a short crash loop must never leave the unit
// failed for good (that would also defeat the updater's rollback). FileDescriptorStoreMax: the machine guard keeps its
// listening sockets in systemd's store, so a restart or an update hands them to the next paperboatd (machineguard
// lease_handoff_linux.go). The store is released when the unit stops (FileDescriptorStorePreserve's default), before
// uninstall removes the unit file: systemd 255.4 aborts in daemon-reload on a unit with stored descriptors and no file
// (systemd #35288). WatchdogSec: paperboatd pings systemd every half of it (hostruntimecmd paperboatd_watchdog.go),
// so a hung paperboatd is restarted, not only a crashed one (Restart=always acts on exit). TimeoutStopSec and
// TimeoutAbortSec bound a stop that hangs: SIGKILL after 60 s, and after 10 s more for a stuck abort.
//
// Hardening: EnvironmentFile is the administrator's (proxy policy, control CA; optional, root's to write).
// UMask=0077 keeps what paperboatd writes private; the children that run the user's programs set the usual login
// umask themselves (hostruntimecmd.UserUmask). LimitCORE=0:infinity: no core dump of root's memory, while a user can
// still allow dumps in a terminal. Not set, because terminals start below paperboatd: NoNewPrivileges (sudo),
// PrivateTmp (the machine's /tmp, as over ssh), ProtectSystem/ProtectHome (the user's files, package installs).
func PaperboatdSystemdUnitText() []byte {
	return []byte(`[Unit]
Description=Paperboat
Wants=network-pre.target
After=network-pre.target
Before=systemd-user-sessions.service
StartLimitIntervalSec=0

[Service]
Type=notify
User=root
EnvironmentFile=-` + PaperboatdEnvironmentFile + `
ExecStart=` + PaperboatdLinuxBinary + ` daemon
KillMode=process
Restart=always
RestartSec=2
WatchdogSec=300s
TimeoutStopSec=60s
TimeoutAbortSec=10s
UMask=0077
LimitCORE=0:infinity
FileDescriptorStoreMax=4096

[Install]
WantedBy=multi-user.target
`)
}

// PaperboatdLaunchdPlistText is the whole LaunchDaemon property list. AbandonProcessGroup keeps the sessions child
// (its own process group) alive when launchd stops or restarts paperboatd. Umask 63 (0077) and a Core soft limit of
// 0 are the systemd unit's UMask and LimitCORE; ProcessType Interactive: terminals run below it. logPath is paperboatd's own log, a fixed
// root-only path (statedir.RootDir()/paperboatd.log).
func PaperboatdLaunchdPlistText(logPath string) []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + PaperboatdLaunchdLabel + `</string>
	<key>ProgramArguments</key>
	<array>
		<string>` + xmlEscape(PaperboatdDarwinBinary) + `</string>
		<string>daemon</string>
	</array>
	<key>UserName</key>
	<string>root</string>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>AbandonProcessGroup</key>
	<true/>
	<key>ProcessType</key>
	<string>Interactive</string>
	<key>Umask</key>
	<integer>63</integer>
	<key>SoftResourceLimits</key>
	<dict>
		<key>Core</key>
		<integer>0</integer>
	</dict>
	<key>StandardOutPath</key>
	<string>` + xmlEscape(logPath) + `</string>
	<key>StandardErrorPath</key>
	<string>` + xmlEscape(logPath) + `</string>
</dict>
</plist>
`)
}

// PaperboatdServiceBinary is the binary the service runs on goos.
func PaperboatdServiceBinary(goos string) string {
	if goos == "darwin" {
		return PaperboatdDarwinBinary
	}
	return PaperboatdLinuxBinary
}

func xmlEscape(value string) string {
	out := make([]byte, 0, len(value))
	for i := 0; i < len(value); i++ {
		switch c := value[i]; c {
		case '&':
			out = append(out, "&amp;"...)
		case '<':
			out = append(out, "&lt;"...)
		case '>':
			out = append(out, "&gt;"...)
		case '"':
			out = append(out, "&quot;"...)
		default:
			out = append(out, c)
		}
	}
	return string(out)
}
