package database

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/installation"
)

const testPEM = "-----BEGIN OPENSSH PRIVATE KEY-----\nAAAA\n-----END OPENSSH PRIVATE KEY-----"

func hostKeyLine(kind string) string {
	blob := binary.BigEndian.AppendUint32(nil, uint32(len(kind)))
	return kind + " " + base64.StdEncoding.EncodeToString(append(append(blob, kind...), 1, 2, 3))
}

func values(prefix string, kv ...string) map[string]string {
	out := map[string]string{}
	for i := 0; i < len(kv); i += 2 {
		out[prefix+kv[i]] = kv[i+1]
	}
	return out
}

func merge(maps ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range maps {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func getter(m map[string]string) func(string) (string, error) {
	return func(name string) (string, error) { return m[name], nil }
}

const to, also = "PAPERBOAT_BACKUP_TO_", "PAPERBOAT_BACKUP_ALSO_TO_"

func s3Place(prefix string) map[string]string {
	return values(prefix, "TYPE", "s3", "ENDPOINT", "https://s3.example.test:9000/", "REGION", "eu-1", "BUCKET", "boat",
		"ACCESS_KEY", "key", "SECRET_KEY", "secret", "PATH_STYLE", "true")
}

func TestParseBackups(t *testing.T) {
	sftp := values(to, "TYPE", "sftp", "HOST", "nas.example.test", "PORT", "23", "USER", "u1", "PRIVATE_KEY", testPEM+"\n",
		"HOST_KEY", hostKeyLine("ssh-ed25519"), "PATH", "/boat/db")
	good := map[string]map[string]string{
		"nothing": {},
		"none":    values(to, "TYPE", "none"),
		"s3":      s3Place(to),
		"two":     merge(s3Place(to), values(also, "TYPE", "disk", "DIR", "/mnt/nas")),
		"sftp":    sftp,
		"azure":   values(to, "TYPE", "azure", "ACCOUNT", "acct1", "CONTAINER", "boat", "KEY", "a2V5"),
		"gcs":     merge(values(to, "TYPE", "gcs", "BUCKET", "boat", "KEY", "{\n\"type\":\"service_account\",\"private_key\":\"k\",\"client_email\":\"a@b\"}")),
	}
	for name, settings := range good {
		if _, err := ParseBackups(getter(settings)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	b, err := ParseBackups(getter(s3Place(to)))
	if err != nil || b.BackupPlan != installation.DefaultBackupPlan || b.Places[0].Fields["ENDPOINT"] != "s3.example.test:9000" {
		t.Fatalf("daily s3: %+v %v", b, err)
	}
	if b, err = ParseBackups(getter(values(to, "TYPE", "none"))); err != nil || b.Schedule != "" {
		t.Fatalf("no place means no backups: %+v %v", b, err)
	}

	bad := map[string]struct {
		settings map[string]string
		want     string
	}{
		"unknown type":      {values(to, "TYPE", "ftp"), "must be one of"},
		"missing bucket":    {merge(s3Place(to), map[string]string{to + "BUCKET": ""}), to + "BUCKET is missing"},
		"other type field":  {merge(s3Place(to), values(to, "DIR", "/mnt")), to + "DIR does not belong"},
		"none and a field":  {values(to, "TYPE", "none", "BUCKET", "x"), to + "BUCKET is set but"},
		"field, no type":    {merge(s3Place(to), values(also, "BUCKET", "x")), also + "BUCKET is set but"},
		"only second":       {s3Place(also), "is not"},
		"same twice":        {merge(s3Place(to), s3Place(also)), "same as the first"},
		"newline injection": {merge(s3Place(to), values(to, "SECRET_KEY", "a\nrepo1-type=posix")), "line break"},
		"http endpoint":     {merge(s3Place(to), values(to, "ENDPOINT", "http://s3.example.test")), "ENDPOINT"},
		"path escape":       {merge(s3Place(to), values(to, "PATH", "/a/../b")), "PATH"},
		"relative dir":      {values(to, "TYPE", "disk", "DIR", "mnt"), "DIR"},
		"bad host key":      {merge(sftp, values(to, "HOST_KEY", "ssh-ed25519 AAAA")), "HOST_KEY"},
		"bad private key":   {merge(sftp, values(to, "PRIVATE_KEY", "secret")), "PRIVATE_KEY"},
		"bad gcs":           {values(to, "TYPE", "gcs", "BUCKET", "boat", "KEY", "{}"), "KEY"},
	}
	for name, c := range bad {
		if _, err := ParseBackups(getter(c.settings)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
	}
	failing := func(string) (string, error) { return "", errors.New("unreadable file") }
	if _, err := ParseBackups(failing); err == nil {
		t.Error("a setting that cannot be read is not an empty one")
	}
}

func TestKnownBackupSetting(t *testing.T) {
	for name, want := range map[string]bool{to + "BUCKET": true, also + "HOST_KEY": true,
		to + "BUKET": false, "PAPERBOAT_BACKUP_SCHEDULE": false} {
		if KnownBackupSetting(name) != want {
			t.Errorf("KnownBackupSetting(%s) = %v", name, !want)
		}
	}
}

func TestPlaceOptions(t *testing.T) {
	b, err := ParseBackups(getter(merge(s3Place(to), values(also, "TYPE", "disk", "DIR", "/mnt/nas", "PATH", "/db"))))
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{
		"repo1-type=s3\nrepo1-s3-endpoint=s3.example.test:9000\nrepo1-s3-region=eu-1\nrepo1-s3-bucket=boat\nrepo1-s3-key=key\n" +
			"repo1-s3-key-secret=secret\nrepo1-s3-uri-style=path\nrepo1-path=/paperboat\n",
		"repo2-type=posix\nrepo2-path=/mnt/nas/db\n",
	} {
		if got, err := b.Places[i].options(i + 1); err != nil || got != want {
			t.Errorf("place %d:\n%s%v", i+1, got, err)
		}
	}
}

func TestPreferredHostKey(t *testing.T) {
	ed, ec := hostKeyLine("ssh-ed25519"), hostKeyLine("ecdsa-sha2-nistp256")
	scan := "# nas:22 SSH-2.0\nnas " + ed + "\nnas " + ec + "\n"
	if got := preferredHostKey(scan); got != ec {
		t.Errorf("libssh2 negotiates ECDSA first, got %q", got)
	}
	if got := preferredHostKey("nas " + ed); got != ed {
		t.Errorf("got %q", got)
	}
	if got := preferredHostKey("garbage"); got != "" {
		t.Errorf("got %q", got)
	}
}
