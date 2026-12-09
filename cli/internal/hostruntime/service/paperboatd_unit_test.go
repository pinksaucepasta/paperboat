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
	for _, line := range []string{"User=root", "ExecStart=/usr/local/bin/pb daemon", "KillMode=process", "Restart=always", "RestartSec=2", "StartLimitIntervalSec=0"} {
		if !strings.Contains(text, "\n"+line+"\n") {
			t.Errorf("unit lacks %q", line)
		}
	}
	// Terminals start below paperboatd and their users run sudo there.
	if strings.Contains(text, "NoNewPrivileges") {
		t.Fatal("the one unit must not set NoNewPrivileges")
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
	for _, key := range []string{"<key>KeepAlive</key>\n\t<true/>", "<key>AbandonProcessGroup</key>\n\t<true/>", "<key>UserName</key>\n\t<string>root</string>"} {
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
