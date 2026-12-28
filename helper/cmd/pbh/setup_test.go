package main

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/database"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/shared/dnsrecords/companies"
	"github.com/pinksaucepasta/paperboat/shared/prompt"
	"github.com/pinksaucepasta/paperboat/shared/selector"
)

// answers plays the owner: the first unused answer whose key begins the title; the secrets are never asked for as plain text.
type answers struct {
	t       *testing.T
	given   [][2]string
	tested  int
	refuse  int
	company string

	places      []string
	refusePlace int

	mails      []string
	refuseMail int
}

func (a *answers) next(title string) (string, error) {
	for i, g := range a.given {
		if strings.HasPrefix(title, g[0]) {
			a.given = append(a.given[:i:i], a.given[i+1:]...)
			if g[1] == "ESC" {
				return "", prompt.ErrCanceled
			}
			return g[1], nil
		}
	}
	a.t.Fatalf("asked %q, for which there is no answer", title)
	return "", nil
}

func (a *answers) asker() asker {
	return asker{
		choose: func(title, about, selected string, rows []selector.Item) (string, error) {
			answer, err := a.next(title)
			if answer == "ENTER" {
				answer = selected
			}
			for _, row := range rows {
				if row.ID == answer {
					return answer, err
				}
				if strings.Contains(row.Description+about, "hidden") {
					a.t.Errorf("%q shows a secret", title)
				}
			}
			if err == nil {
				a.t.Errorf("%q has no row %q", title, answer)
			}
			return answer, err
		},
		text: func(title, _, initial string, good func(string) error) (string, error) {
			answer, err := a.next(title)
			if answer == "ENTER" {
				answer = initial
			}
			if err == nil {
				if strings.Contains(answer, "hidden") {
					a.t.Errorf("%q asks for a secret in plain sight", title)
				}
				err = good(answer)
			}
			return answer, err
		},
		secret: func(title, _, _ string) (string, error) { return a.next(title) },
		tick: func(title string, _ []selector.Item, ticked map[string]bool) error {
			answer, err := a.next(title)
			clear(ticked)
			for _, part := range strings.Split(answer, ",") {
				ticked[part] = true
			}
			return err
		},
		out: io.Discard,
		nameServers: func(_ context.Context, name string) ([]*net.NS, error) {
			if name == "example.com." {
				return []*net.NS{{Host: "ada.ns.cloudflare.com."}}, nil
			}
			return nil, &net.DNSError{IsNotFound: true}
		},
		testKey: func(_ context.Context, company string, _ map[string]string, zone, domain string) error {
			a.tested++
			a.company = company + " " + zone + " " + domain
			if a.refuse > 0 {
				a.refuse--
				return errors.New("the key was refused")
			}
			return nil
		},
		testPlace: func(_ context.Context, b database.Backups) error {
			a.places = append(a.places, b.Places[0].Describe())
			if a.refusePlace > 0 {
				a.refusePlace--
				return errors.New("no such folder")
			}
			return nil
		},
		testStorage: func(_ context.Context, server map[string]string) error {
			a.places = append(a.places, server["PAPERBOAT_DIAGNOSTICS_OBJECT_BUCKET"])
			if a.refusePlace > 0 {
				a.refusePlace--
				return errors.New("no such bucket")
			}
			return nil
		},
		testMail: func(_ context.Context, answers map[string]string, password, to string) error {
			a.mails = append(a.mails, answers["PAPERBOAT_SMTP_PORT"]+" "+password+" "+to)
			if a.refuseMail > 0 {
				a.refuseMail--
				return errors.New("sign-in refused")
			}
			return nil
		},
		hostKey: func(context.Context, string, int) (string, string, error) { return testHostKey, "SHA256:abc", nil },
		tryDatabase: func(_ context.Context, value string) error {
			if !strings.HasPrefix(value, "postgres://") {
				return errors.New("not a connection string")
			}
			return nil
		},
		addresses: func() []string { return []string{"10.0.0.4"} },
	}
}

// testHostKey is a public key made for this test.
var testHostKey = "ssh-ed25519 " + base64.StdEncoding.EncodeToString(append([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20"), make([]byte, 32)...))

func TestSetupWritesTheAnswersIntoTheSettingsFile(t *testing.T) {
	file, err := settings.Parse("# mine\n")
	if err != nil {
		t.Fatal(err)
	}
	a := &answers{t: t, refuse: 1, given: [][2]string{
		{"Which domain", "boat.example.com"},
		{"Where is the DNS", "ENTER"}, {"Cloudflare API", "hidden-wrong"}, // refused by the company: asked again
		{"Where is the DNS", "ENTER"}, {"Cloudflare API", "hidden-key"},
		{"What is your email", "you@example.com"},
		{"What should run", "some"}, {"Which parts", "console,admin"},
		{"What is the S3", "s3.example.com"}, {"Which region", "eu"}, {"What is the bucket", "boat"}, {"What is the access", "hidden-id"}, {"What is the secret", "hidden-secret"}, {"Does your storage", "ENTER"},
		{"What is your database", "nonsense"}, {"What is your database", "postgres://u:hidden-pw@db.example.com/paperboat"},
		{"Do you want to add", "no"}, {"Which email address should", "help@example.com"},
		{"Ready to install", "parts"}, {"What should run", "all"}, {"What is this region called", "Mumbai"}, {"What is the region's ID", "ENTER"}, {"What is this node's ID", "ENTER"}, // database and node join, so backups and region/node are asked
		{"How often", "ENTER"}, {"Also save", "yes"}, {"How many days", "ENTER"}, {"Where should backups", "disk"}, {"Which folder", "/mnt/nas"}, {"Which subfolder", ""},
		{"Ready to install", "email"}, {"What is your email", "ESC"}, // back to the summary
		{"Ready to install", "ENTER"},
	}}
	apply, err := a.asker().setup(t.Context(), file)
	if err != nil || !apply {
		t.Fatal(apply, err)
	}
	if len(a.given) != 0 || a.tested != 2 || a.company != "cloudflare example.com boat.example.com" {
		t.Errorf("left %v, tried %d keys, last at %q", a.given, a.tested, a.company)
	}
	for name, want := range map[string]string{"PAPERBOAT_DOMAIN": "boat.example.com", "PAPERBOAT_REGION_NAME": "Mumbai", "PAPERBOAT_REGION_ID": "mumbai", "PAPERBOAT_NODE_ID": "mumbai-1", "PAPERBOAT_DNS_PROVIDER": "cloudflare", "PAPERBOAT_OPERATOR_EMAIL": "you@example.com", "PAPERBOAT_SUPPORT_EMAIL": "help@example.com",
		"PAPERBOAT_PARTS": "database,storage,server,console,admin,node,watcher", "PAPERBOAT_STORAGE_ENDPOINT": "", "PAPERBOAT_DATABASE_DSN": "", "PAPERBOAT_SMTP_HOST": "",
		"PAPERBOAT_BACKUP_SCHEDULE": "daily", "PAPERBOAT_BACKUP_ANY_SECOND": "true", "PAPERBOAT_BACKUP_KEEP_DAYS": "28", "PAPERBOAT_BACKUP_TO_DIR": "/mnt/nas"} {
		if got := file.Get(name); got != want {
			t.Errorf("%s is %q, not %q", name, got, want)
		}
	}
	if !strings.HasPrefix(file.Text(), "# mine\n") || !strings.Contains(file.Text(), "hidden-key") || strings.Contains(file.Text(), "hidden-wrong") {
		t.Error("the file lost its comment or has the wrong key")
	}

	// With everything answered it starts at the summary.
	again := &answers{t: t, given: [][2]string{{"Ready to install", "save"}}}
	if apply, err := again.asker().setup(t.Context(), file); err != nil || apply {
		t.Fatal(apply, err)
	}
}

func TestSetupStopsAtADomainNobodyServes(t *testing.T) {
	file, _ := settings.Parse("PAPERBOAT_PARTS=server")
	a := &answers{t: t, given: [][2]string{{"Which domain", "boat.nowhere.test"}}}
	if _, err := a.asker().setup(t.Context(), file); err == nil || !strings.Contains(err.Error(), "boat.nowhere.test") {
		t.Fatal(err)
	}
}

// The database of a server elsewhere is a part to join with, set up first; it stays that.
func TestJoinWithTheDatabase(t *testing.T) {
	a := &answers{t: t, given: [][2]string{{"What do you want", "join"}, {"What should this machine", "ESC"}, {"What do you want", "join"}, {"What should this machine", "database"}}}
	if what, err := a.asker().start(); err != nil || what != "database" || len(a.given) != 0 {
		t.Fatal(what, err)
	}
	file, err := newSettings(true)
	if err != nil {
		t.Fatal(err)
	}
	a = &answers{t: t, given: [][2]string{{"Which address", "10.0.0.4"}, {"What is the address of the server", "10.0.0.5"}, {"How often", "none"}, {"Ready to install", "parts"}, {"Ready to install", "ENTER"}}}
	ask := a.asker()
	ask.addresses = func() []string { return []string{"10.0.0.4"} }
	if apply, err := ask.setup(t.Context(), file); err != nil || !apply || !databaseAlone(file) || shownParts(file) != "only the database" || len(a.given) != 0 {
		t.Fatal(err, file.Text(), a.given)
	}
}

func TestNothingNextToTheServer(t *testing.T) {
	file, _ := settings.Parse("PAPERBOAT_PARTS=server,database,storage\n")
	a := &answers{t: t, given: [][2]string{{"What should run", "some"}, {"Which parts", ""}}}
	if err := a.asker().parts(t.Context(), file); err != nil || file.Get("PAPERBOAT_PARTS") != "server" {
		t.Fatal(err, file.Text())
	}
}

// Esc goes back to the question before, whose answer can change; on the first one it leaves.
func TestEscGoesBackOneQuestion(t *testing.T) {
	file, _ := settings.Parse("PAPERBOAT_PARTS=server,database,storage\nPAPERBOAT_DOMAIN=boat.example.com\nPAPERBOAT_BACKUP_SCHEDULE=none\n")
	a := &answers{t: t, given: [][2]string{{"Where is the DNS", "ENTER"}, {"Cloudflare API", "hidden-one"}, {"What is your email", "ESC"},
		{"Where is the DNS", "ENTER"}, {"Cloudflare API", "hidden-two"}, {"What is your email", "you@example.com"}, {"Ready to install", "save"}}}
	if _, err := a.asker().setup(t.Context(), file); err != nil || file.Get("PAPERBOAT_DNS_API_TOKEN") != "hidden-two" || len(a.given) != 0 {
		t.Fatal(err, a.given)
	}
	a = &answers{t: t, given: [][2]string{{"What should run", "some"}, {"Which parts", "ESC"}, {"What should run", "ESC"}}} // the list goes back to its own question
	file, _ = settings.Parse("")
	if _, err := a.asker().setup(t.Context(), file); !leftWithEsc(err) || len(a.given) != 0 {
		t.Fatal(err, a.given)
	}
	a = &answers{t: t, given: [][2]string{{"Which domain", "ESC"}}}
	file, _ = settings.Parse("PAPERBOAT_PARTS=server,database\n")
	if _, err := a.asker().setup(t.Context(), file); !leftWithEsc(err) {
		t.Fatal(err)
	}
}

// The proxy of the shell is never a question: it is a line of the summary, and one that was taken out stays out.
func TestSetupTakesTheProxyOfTheShell(t *testing.T) {
	const proxy = "http://user:hidden-pw@proxy.example.test:3128"
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "NO_PROXY", "no_proxy", "NODE_USE_ENV_PROXY"} {
		t.Setenv(name, "")
	}
	before := shellProxy
	t.Cleanup(func() { shellProxy = before })
	shellProxy = proxy
	first := [][2]string{{"What should run", "all"}, {"Which domain", "boat.example.com"}, {"What is this region called", "Mumbai"}, {"What is the region's ID", "ENTER"}, {"What is this node's ID", "ENTER"}, {"Where is the DNS", "ENTER"}, {"Cloudflare API", "hidden-key"},
		{"What is your email", "you@example.com"}, {"How often", "none"}, {"Do you want to add", "no"}, {"Which email address should", ""}}
	file, _ := newSettings(false)
	a := &answers{t: t, given: append(slices.Clone(first), [2]string{"Ready to install", "save"})}
	if _, err := a.asker().setup(t.Context(), file); err != nil || file.Get("PAPERBOAT_HTTPS_PROXY") != proxy || os.Getenv("HTTPS_PROXY") != proxy || shownProxy(file) != "proxy.example.test:3128" {
		t.Fatal(err, shownProxy(file))
	}
	file, _ = newSettings(false)
	a = &answers{t: t, given: append(slices.Clone(first), [][2]string{{"Ready to install", "proxy"}, {"Which proxy", ""}, {"Ready to install", "save"}}...)}
	if _, err := a.asker().setup(t.Context(), file); err != nil || strings.Contains(file.Text(), "PROXY") || os.Getenv("HTTPS_PROXY") != "" {
		t.Fatal(err, os.Getenv("HTTPS_PROXY") != "")
	}
	a = &answers{t: t, given: [][2]string{{"Ready to install", "save"}}} // the next pbh setup
	if _, err := a.asker().setup(t.Context(), file); err != nil || strings.Contains(file.Text(), "PROXY") {
		t.Fatal("the proxy came back", err)
	}
}

// The owner's S3 is tried, also with a proxy or without a database here, and asked again when it is refused.
func TestOwnStorageIsTried(t *testing.T) {
	s3 := func(bucket string) [][2]string {
		return [][2]string{{"What is the S3", "https://s3.example.com/"}, {"Which region", "eu"}, {"What is the bucket", bucket}, {"What is the access", "hidden-id"},
			{"What is the secret", "hidden-secret"}, {"Does your storage", "yes"}}
	}
	file, _ := settings.Parse("PAPERBOAT_PARTS=server,database,storage\n")
	a := &answers{t: t, refusePlace: 1, given: append(append([][2]string{{"Where should files", "elsewhere"}}, s3("wrong")...), s3("boat")...)}
	if err := a.asker().storage(t.Context(), file); err != nil || len(a.given) != 0 || file.Get("PAPERBOAT_STORAGE_BUCKET") != "boat" || file.Get("PAPERBOAT_PARTS") != "database,server" {
		t.Fatal(err, a.given)
	}
	if !slices.Equal(a.places, []string{"wrong", "boat"}) {
		t.Errorf("tried %q", a.places)
	}
	for _, other := range []string{"PAPERBOAT_PARTS=server,database\nPAPERBOAT_HTTPS_PROXY=http://proxy.example.test:3128\n", "PAPERBOAT_PARTS=server\n"} {
		a = &answers{t: t, given: s3("boat")}
		file, _ = settings.Parse(other)
		if err := a.asker().storage(t.Context(), file); err != nil || !slices.Equal(a.places, []string{"boat"}) {
			t.Fatal(other, err, a.places)
		}
	}
}

// A key file is named by its path: the company is tried with its content, and the settings keep the path.
func TestSetupTakesAKeyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(path, []byte("first line\nsecond line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, _ := settings.Parse("PAPERBOAT_PARTS=server,database,storage\nPAPERBOAT_DOMAIN=boat.example.com\nPAPERBOAT_BACKUP_SCHEDULE=none\n")
	a := &answers{t: t, given: [][2]string{{"Where is the DNS", "transip"}, {"TransIP User", "me"}, {"TransIP File", path}, {"What is your email", "you@example.com"}, {"Ready to install", "save"}}}
	ask := a.asker()
	ask.testKey = func(_ context.Context, _ string, fields map[string]string, _, _ string) error {
		if fields["private_key"] != "first line\nsecond line" {
			t.Errorf("tried with %q", fields["private_key"])
		}
		return nil
	}
	if _, err := ask.setup(t.Context(), file); err != nil || file.Get("PAPERBOAT_DNS_PRIVATE_KEY_FILE") != path || len(a.given) != 0 {
		t.Fatal(err, a.given, file.Text())
	}
}

// The mail server is tried before it is kept, a wrong password is asked for again, and a later change keeps or removes it.
func TestSetupTriesTheMailServer(t *testing.T) {
	file, err := settings.Parse("PAPERBOAT_OPERATOR_EMAIL=you@example.com\n")
	if err != nil {
		t.Fatal(err)
	}
	server := [][2]string{{"What is your mail server's", "mail.example.com"}, {"Which port", "465"}, {"What is the username", "me"}}
	a := &answers{t: t, refuseMail: 1, given: slices.Concat([][2]string{{"Do you want to add a mail", "yes"}}, server, [][2]string{{"What is the password", ""}, {"What is the password", "hidden-one"}, {"Which address should emails", "boat@example.com"}},
		server, [][2]string{{"What is the password", "hidden-two"}, {"Which address should emails", "ENTER"}})}
	if err := a.asker().mail(t.Context(), file); err != nil || len(a.given) != 0 {
		t.Fatal(err, a.given)
	}
	if !slices.Equal(a.mails, []string{"465 hidden-one you@example.com", "465 hidden-two you@example.com"}) || file.Get("PAPERBOAT_SMTP_PASSWORD") != "hidden-two" || file.Get("PAPERBOAT_MAIL_FROM") != "boat@example.com" {
		t.Fatalf("mails %q, file %q", a.mails, file.Text())
	}
	a = &answers{t: t, given: [][2]string{{"What about your mail server", "yes"}, {"What is your mail server's", "ENTER"}, {"Which port", "587"}, {"What is the username", "ENTER"}, {"What is the password", ""}, {"Which address should emails", "ENTER"}}}
	if err := a.asker().mail(t.Context(), file); err != nil || file.Get("PAPERBOAT_SMTP_PASSWORD") != "hidden-two" || file.Get("PAPERBOAT_SMTP_PORT") != "587" || !slices.Equal(a.mails, []string{"587 hidden-two you@example.com"}) {
		t.Fatalf("%v, mails %q, file %q", err, a.mails, file.Text())
	}
	a = &answers{t: t, given: [][2]string{{"What about your mail server", "no"}}}
	if err := a.asker().mail(t.Context(), file); err != nil || strings.Contains(file.Text(), "SMTP") {
		t.Fatalf("%v, file %q", err, file.Text())
	}
}

func TestSetupAsksRegionAndNodeIDOnlyOnServerWithNode(t *testing.T) {
	// Server without node: not asked.
	noNode, _ := settings.Parse("PAPERBOAT_PARTS=server,database,storage\nPAPERBOAT_DOMAIN=boat.example.com\nPAPERBOAT_DNS_PROVIDER=cloudflare\nPAPERBOAT_DNS_API_TOKEN=k\nPAPERBOAT_OPERATOR_EMAIL=you@example.com\nPAPERBOAT_BACKUP_SCHEDULE=none\n")
	a := &answers{t: t, given: [][2]string{{"Ready to install", "save"}}}
	if _, err := a.asker().setup(t.Context(), noNode); err != nil || noNode.Get("PAPERBOAT_REGION_ID")+noNode.Get("PAPERBOAT_NODE_ID") != "" {
		t.Fatalf("without node: %v, file=%q", err, noNode.Text())
	}

	// Further node machine without server: not asked (comes from the panel's command).
	nodeOnly, _ := settings.Parse("PAPERBOAT_PARTS=node\nPAPERBOAT_SERVER_URL=https://api.boat.example.com\n")
	a = &answers{t: t, given: [][2]string{{"Ready to install", "save"}}}
	if _, err := a.asker().setup(t.Context(), nodeOnly); err != nil || nodeOnly.Get("PAPERBOAT_REGION_ID")+nodeOnly.Get("PAPERBOAT_NODE_ID") != "" {
		t.Fatalf("node without server: %v, file=%q", err, nodeOnly.Text())
	}

	// Server with node: asks region name, region ID (slug suggestion + tunnel address), node ID (region-1 suggestion + node address).
	file, _ := settings.Parse("PAPERBOAT_PARTS=server,database,storage,node\nPAPERBOAT_DOMAIN=boat.example.com\nPAPERBOAT_TUNNEL_BASE_DOMAIN=tun.example.net\nPAPERBOAT_DNS_PROVIDER=cloudflare\nPAPERBOAT_DNS_API_TOKEN=k\nPAPERBOAT_OPERATOR_EMAIL=you@example.com\nPAPERBOAT_BACKUP_SCHEDULE=none\n")
	var asked []string
	var regionHint, nodeHint, nodeInit, regionInit string
	ask := (&answers{t: t, given: [][2]string{{"Ready to install", "save"}}}).asker()
	ask.text = func(title, about, initial string, good func(string) error) (string, error) {
		asked = append(asked, title)
		switch title {
		case "What is this region called?":
			if err := good("   "); err == nil {
				t.Errorf("blank region name accepted")
			}
			if err := good("Mumbai"); err != nil {
				t.Errorf("valid region name rejected: %v", err)
			}
			return "Mumbai", nil
		case "What is the region's ID?":
			regionHint, regionInit = about, initial
			if err := good("Mumbai"); err == nil {
				t.Errorf("uppercase region ID accepted")
			}
			if err := good(initial); err != nil {
				t.Errorf("suggested region ID rejected: %v", err)
			}
			return initial, nil
		case "What is this node's ID?":
			nodeHint, nodeInit = about, initial
			if err := good("1"); err == nil {
				t.Errorf("suffix without region prefix accepted")
			}
			if err := good("mumbai-Bad"); err == nil {
				t.Errorf("uppercase node ID accepted")
			}
			if err := good("mumbai-2"); err != nil {
				t.Errorf("valid node ID rejected: %v", err)
			}
			return initial, nil
		default:
			t.Fatalf("unexpected question %q", title)
			return "", nil
		}
	}
	if _, err := ask.setup(t.Context(), file); err != nil {
		t.Fatal(err)
	}
	wantAsked := []string{"What is this region called?", "What is the region's ID?", "What is this node's ID?"}
	if !slices.Equal(asked, wantAsked) || regionInit != "mumbai" || nodeInit != "mumbai-1" ||
		!strings.Contains(regionHint, "TCP and UDP tunnels: mumbai.tun.example.net") ||
		nodeHint != "This node: mumbai-1.boat.example.com" {
		t.Fatalf("asked=%v regionInit=%q regionHint=%q nodeInit=%q nodeHint=%q", asked, regionInit, regionHint, nodeInit, nodeHint)
	}
	if file.Get("PAPERBOAT_REGION_NAME") != "Mumbai" || file.Get("PAPERBOAT_REGION_ID") != "mumbai" || file.Get("PAPERBOAT_NODE_ID") != "mumbai-1" {
		t.Fatalf("stored: %s", file.Text())
	}
}

// Above a company's first key question stands what the key must be allowed to do, and nowhere again.
func TestTheFirstKeyQuestionSaysWhatTheKeyMayDo(t *testing.T) {
	file, err := settings.Parse("")
	if err != nil {
		t.Fatal(err)
	}
	var shown []string
	ask := asker{
		secret: func(title, about, _ string) (string, error) { shown = append(shown, title+"\n"+about); return "x", nil },
		text: func(title, about, _ string, _ func(string) error) (string, error) {
			shown = append(shown, title+"\n"+about)
			return "x", nil
		},
	}
	const may = "It must be allowed to read and change the DNS records of example.com."
	for name, want := range map[string][]string{
		"cloudflare": {"Cloudflare API token (Zone / DNS / Edit and Zone / Zone / Read)\n" + may},
		"hetzner":    {"Hetzner API token of the project in Hetzner Console\n" + may + " The token needs Read & Write."},
		"cloudns": {"ClouDNS API user ID, unless you use a sub-user\n" + may + " Leave it empty if you have none.",
			"ClouDNS API sub-user ID, when you use one\nLeave it empty if you have none.", "ClouDNS API password\nPaperboat creates its DNS records with it."},
	} {
		company, _ := companies.Lookup(name)
		shown = nil
		for _, field := range company.Fields {
			if _, err := ask.dnsField(company, field, "example.com", file, ""); err != nil {
				t.Fatal(err)
			}
		}
		if !slices.Equal(shown, want) {
			t.Errorf("%s shows %q, want %q", name, shown, want)
		}
	}
}
