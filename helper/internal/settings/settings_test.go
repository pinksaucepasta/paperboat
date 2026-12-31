package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The owner's comments, order and spelling survive every change pbh makes.
func TestSetKeepsTheOwnersFile(t *testing.T) {
	f, err := Parse("# my server\nPAPERBOAT_DOMAIN = 'boat.example.test'\r\n\n# the key\nPAPERBOAT_DNS_API_TOKEN_FILE=/root/token\nPAPERBOAT_PARTS=server\n")
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"PAPERBOAT_DNS_API_TOKEN": `"quoted"`, "PAPERBOAT_PARTS": "", "PAPERBOAT_DOMAIN": "boat.example.test"} {
		if err := f.Set(name, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Set("PAPERBOAT_REGION_NAME", " padded "); err != nil {
		t.Fatal(err)
	}
	want := "# my server\nPAPERBOAT_DOMAIN=boat.example.test\n\n# the key\nPAPERBOAT_DNS_API_TOKEN=\"\"quoted\"\"\nPAPERBOAT_REGION_NAME=\" padded \"\n"
	if f.Text() != want {
		t.Fatalf("got\n%s\nwant\n%s", f.Text(), want)
	}
	again, err := Parse(f.Text())
	if err != nil || again.Get("PAPERBOAT_DNS_API_TOKEN") != `"quoted"` || again.Get("PAPERBOAT_REGION_NAME") != " padded " {
		t.Fatalf("a written value reads differently: %v %v", again, err)
	}
	if f.Set("PAPERBOAT_DOMAIN", "a\nPAPERBOAT_EVIL=1") == nil {
		t.Fatal("a value with a line break was written")
	}
}

func TestParseNamesTheBadLine(t *testing.T) {
	for text, want := range map[string]string{
		"A=1\nnonsense": "line 2", "a=1": "line 1", "A=1\nA=2": "A is set twice", "A=1\nA_FILE=/x": "A is set twice", "A=x\x1by": "control character",
	} {
		if _, err := Parse(text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestTheFileIsPrivateAndSecretsMayBeFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "etc", "paperboat.env")
	secret := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(secret, []byte("t0ken\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, _ := Parse("PAPERBOAT_DNS_API_TOKEN_FILE=" + secret + "\nPAPERBOAT_NONE_FILE=/does/not/exist\n")
	if err := f.Save(path); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", info.Mode(), err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := loaded.Value("PAPERBOAT_DNS_API_TOKEN"); v != "t0ken" || err != nil {
		t.Fatalf("%q %v", v, err)
	}
	if _, err := loaded.Value("PAPERBOAT_NONE"); err == nil {
		t.Fatal("a missing secret file was read as empty")
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("a file others can read: %v", err)
	}
}
