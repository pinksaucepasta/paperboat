package database

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
	"time"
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

func schedule(v string) map[string]string {
	return map[string]string{"PAPERBOAT_BACKUP_SCHEDULE": v}
}

func TestParseBackups(t *testing.T) {
	sftp := values(to, "TYPE", "sftp", "HOST", "nas.example.test", "PORT", "23", "USER", "u1", "PRIVATE_KEY", testPEM+"\n",
		"HOST_KEY", hostKeyLine("ssh-ed25519"), "PATH", "/boat/db")
	good := map[string]map[string]string{
		"nothing":      {},
		"none":         schedule("none"),
		"s3":           merge(schedule("daily"), s3Place(to)),
		"two":          merge(schedule("hourly"), s3Place(to), values(also, "TYPE", "disk", "DIR", "/mnt/nas")),
		"sftp":         merge(schedule("*/30 * * * *"), sftp),
		"azure":        merge(schedule("weekly"), values(to, "TYPE", "azure", "ACCOUNT", "acct1", "CONTAINER", "boat", "KEY", "a2V5")),
		"gcs":          merge(schedule("daily"), values(to, "TYPE", "gcs", "BUCKET", "boat", "KEY", "{\n\"type\":\"service_account\",\"private_key\":\"k\",\"client_email\":\"a@b\"}")),
		"off w/ place": s3Place(to),
	}
	for name, settings := range good {
		if _, err := ParseBackups(getter(settings)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	b, err := ParseBackups(getter(merge(schedule("daily"), s3Place(to))))
	if err != nil || b.Schedule != "0 1 * * *" || b.KeepDays != 14 || b.AnySecond || b.Places[0].Fields["ENDPOINT"] != "s3.example.test:9000" {
		t.Fatalf("daily s3: %+v %v", b, err)
	}
	b, err = ParseBackups(getter(merge(schedule("daily"), s3Place(to), map[string]string{"PAPERBOAT_BACKUP_ANY_SECOND": "true"})))
	if err != nil || b.KeepDays != 28 {
		t.Fatalf("any second keeps 28 days: %+v %v", b, err)
	}

	bad := map[string]struct {
		settings map[string]string
		want     string
	}{
		"no place":          {schedule("daily"), "PAPERBOAT_BACKUP_TO_TYPE"},
		"unknown type":      {merge(schedule("daily"), values(to, "TYPE", "ftp")), "must be one of"},
		"missing bucket":    {merge(schedule("daily"), s3Place(to), map[string]string{to + "BUCKET": ""}), to + "BUCKET is missing"},
		"other type field":  {merge(schedule("daily"), s3Place(to), values(to, "DIR", "/mnt")), to + "DIR does not belong"},
		"field, no type":    {merge(schedule("daily"), s3Place(to), values(also, "BUCKET", "x")), also + "BUCKET is set but"},
		"only second":       {s3Place(also), "is not"},
		"same twice":        {merge(schedule("daily"), s3Place(to), s3Place(also)), "same as the first"},
		"newline injection": {merge(schedule("daily"), s3Place(to), values(to, "SECRET_KEY", "a\nrepo1-type=posix")), "line break"},
		"http endpoint":     {merge(schedule("daily"), s3Place(to), values(to, "ENDPOINT", "http://s3.example.test")), "ENDPOINT"},
		"path escape":       {merge(schedule("daily"), s3Place(to), values(to, "PATH", "/a/../b")), "PATH"},
		"relative dir":      {merge(schedule("daily"), values(to, "TYPE", "disk", "DIR", "mnt")), "DIR"},
		"bad host key":      {merge(schedule("daily"), sftp, values(to, "HOST_KEY", "ssh-ed25519 AAAA")), "HOST_KEY"},
		"bad private key":   {merge(schedule("daily"), sftp, values(to, "PRIVATE_KEY", "secret")), "PRIVATE_KEY"},
		"bad gcs":           {merge(schedule("daily"), values(to, "TYPE", "gcs", "BUCKET", "boat", "KEY", "{}")), "KEY"},
		"second off":        {map[string]string{"PAPERBOAT_BACKUP_ANY_SECOND": "true"}, "needs a schedule"},
		"any second yes":    {map[string]string{"PAPERBOAT_BACKUP_ANY_SECOND": "yes"}, "true or false"},
		"keep zero":         {map[string]string{"PAPERBOAT_BACKUP_KEEP_DAYS": "0"}, "1 to 3650"},
		"keep huge":         {map[string]string{"PAPERBOAT_BACKUP_KEEP_DAYS": "3651"}, "1 to 3650"},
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

func TestParseSchedule(t *testing.T) {
	for v, want := range map[string]time.Duration{
		"hourly": time.Hour, "daily": 24 * time.Hour, "weekly": 7 * 24 * time.Hour, "*/15 * * * *": 15 * time.Minute,
		"0 1,13 * * *": 12 * time.Hour, "0 2 * * 1-5": 72 * time.Hour, "0 2 1 * *": 31 * 24 * time.Hour, "0 0 * * 7": 7 * 24 * time.Hour,
		"0 9-17/4 * * *": 16 * time.Hour,
	} {
		line, err := parseSchedule(v)
		if err != nil {
			t.Errorf("%s: %v", v, err)
			continue
		}
		c, _ := parseCron(line)
		if got := c.interval(); got != want {
			t.Errorf("%s: interval %v, want %v", v, got, want)
		}
	}
	for _, v := range []string{"yearly", "* * * *", "* * * * * root", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *",
		"* * * * 8", "5/2 * * * *", "*/0 * * * *", "5-1 * * * *", "* * * * mon", "@daily", "0 1 * * *\n* * * * * root x",
		"0 1 * * *\t", "%", "0 0 30 2 *"} {
		if line, err := parseSchedule(v); err == nil {
			t.Errorf("%q was taken as %q", v, line)
		}
	}
}

func TestKnownBackupSetting(t *testing.T) {
	for name, want := range map[string]bool{"PAPERBOAT_BACKUP_SCHEDULE": true, to + "BUCKET": true, also + "HOST_KEY": true,
		to + "BUKET": false, "PAPERBOAT_BACKUP_TYPO": false} {
		if KnownBackupSetting(name) != want {
			t.Errorf("KnownBackupSetting(%s) = %v", name, !want)
		}
	}
}

func TestPlaceOptions(t *testing.T) {
	b, err := ParseBackups(getter(merge(schedule("daily"), s3Place(to), values(also, "TYPE", "disk", "DIR", "/mnt/nas", "PATH", "/db"))))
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
