package service

import (
	"bytes"
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPaperboatdSystemdUnitGolden(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("testdata", "paperboatd.service"))
	if err != nil {
		t.Fatal(err)
	}
	got := PaperboatdSystemdUnitText()
	if !bytes.Equal(got, want) {
		t.Fatalf("unit text changed:\n%s\nwant:\n%s", got, want)
	}
	text := string(got)
	for _, line := range []string{"User=root", "ExecStart=/usr/lib/paperboat/pb daemon", "KillMode=process", "Restart=always", "RestartSec=2", "StartLimitIntervalSec=0",
		// A hung paperboatd is restarted (it pings every half of WatchdogSec); a hung stop is killed.
		"WatchdogSec=300s", "TimeoutStopSec=60s", "TimeoutAbortSec=10s",
		"EnvironmentFile=-/etc/default/paperboatd", "UMask=0077", "LimitCORE=0:infinity",
		// No login before the machine guard's rules: READY (Type=notify) comes once they are loaded.
		"Type=notify", "Before=systemd-user-sessions.service",
		// The guard's listening sockets outlive a restart or update in systemd's store; released when the unit stops.
		"FileDescriptorStoreMax=4096"} {
		if !strings.Contains(text, "\n"+line+"\n") {
			t.Errorf("unit lacks %q", line)
		}
	}
	// Ordered before logins, so it must not wait for the network (a machine booted offline would not let anyone in).
	if strings.Contains(text, "network-online") {
		t.Fatal("the unit waits for network-online.target and with it every login")
	}
	if strings.Contains(text, "FileDescriptorStorePreserve") {
		t.Fatal("a store kept past a stop crashes systemd 255.4 once uninstall removes the unit file")
	}
	// Terminals start below paperboatd: their users run sudo, see the machine's /tmp and their own files.
	for _, directive := range []string{"NoNewPrivileges", "PrivateTmp", "ProtectSystem", "ProtectHome"} {
		if strings.Contains(text, directive) {
			t.Fatalf("the one unit must not set %s", directive)
		}
	}
}

func TestPaperboatdLaunchdPlistGolden(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("testdata", "com.pinksaucepasta.paperboatd.plist"))
	if err != nil {
		t.Fatal(err)
	}
	got := PaperboatdLaunchdPlistText("/Library/Application Support/Paperboat/root/paperboatd.log")
	if !bytes.Equal(got, want) {
		t.Fatalf("plist changed:\n%s\nwant:\n%s", got, want)
	}
	decoder := xml.NewDecoder(bytes.NewReader(got))
	decoder.Strict = true
	for {
		if _, err := decoder.Token(); err != nil {
			if err.Error() == "EOF" {
				break
			}
			t.Fatalf("plist is not well-formed XML: %v", err)
		}
	}
	// RunAtLoad: launchd starts it at boot, before any login (launchd has no login ordering to state).
	for _, key := range []string{"<key>RunAtLoad</key>\n\t<true/>", "<key>KeepAlive</key>\n\t<true/>", "<key>AbandonProcessGroup</key>\n\t<true/>", "<key>UserName</key>\n\t<string>root</string>",
		"<key>Umask</key>\n\t<integer>63</integer>", "<key>SoftResourceLimits</key>\n\t<dict>\n\t\t<key>Core</key>\n\t\t<integer>0</integer>\n\t</dict>"} {
		if !strings.Contains(string(got), key) {
			t.Errorf("plist lacks %q", key)
		}
	}
}

func TestPaperboatdLaunchdPlistEscapesTheLogPath(t *testing.T) {
	got := string(PaperboatdLaunchdPlistText("/x/<a>&\"b\""))
	if !strings.Contains(got, "<string>/x/&lt;a&gt;&amp;&quot;b&quot;</string>") {
		t.Fatalf("log path not escaped:\n%s", got)
	}
}
