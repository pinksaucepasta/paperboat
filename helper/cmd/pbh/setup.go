package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/database"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/shared/dnsrecords"
	"github.com/pinksaucepasta/paperboat/shared/dnsrecords/companies"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/prompt"
	"github.com/pinksaucepasta/paperboat/shared/selector"
)

// `pbh` without a command asks its questions one at a time and writes the answers into the settings file. With a file in place it
// starts at the summary, where every line can be changed.

// asker is the terminal; tests answer themselves.
type asker struct {
	choose func(title, about, selected string, rows []selector.Item) (string, error) // the row's ID
	text   func(title, about, initial string, good func(string) error) (string, error)
	secret func(title, about string) (string, error)
	out    io.Writer

	nameServers dnsrecords.NameServers
	testKey     func(ctx context.Context, company string, fields map[string]string, zone, domain string) error
	testPlace   func(context.Context, database.Backups) error
	hostKey     func(ctx context.Context, host string, port int) (key, fingerprint string, err error)
	tryDatabase func(ctx context.Context, value string) error
	addresses   func() []string // of this machine
}

func terminalAsker(ctx context.Context, out io.Writer) asker {
	resolver := net.DefaultResolver
	return asker{
		choose: func(title, about, selected string, rows []selector.Item) (string, error) {
			row, err := selector.Choose(selector.Options{Context: ctx, Title: title, Subtitle: about, Items: rows, Selected: selected, Output: out, Select: "choose", Back: "stop"})
			return row.ID, err
		},
		text: func(title, about, initial string, good func(string) error) (string, error) {
			return prompt.Text(prompt.TextOptions{Context: ctx, Title: title, Description: about, Initial: initial, Output: out, Validate: good})
		},
		secret: func(title, about string) (string, error) {
			value, err := prompt.Secret(prompt.SecretOptions{Context: ctx, Title: title, Description: about, Output: out, MaxBytes: containers.MaxServerSecretBytes})
			return strings.TrimSpace(string(value)), err
		},
		out:         out,
		nameServers: resolver.LookupNS,
		testKey: func(ctx context.Context, company string, fields map[string]string, zone, domain string) error {
			account, err := dnsrecords.Open(company, fields, nil)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
			defer cancel()
			return account.TestKey(ctx, zone, domain)
		},
		testPlace: tryPlace,
		hostKey:   database.HostKey,
		tryDatabase: func(ctx context.Context, value string) error {
			fmt.Fprintln(out, "Trying the database.")
			_, err := reachDatabase(ctx, value, true, func(string, []byte) (string, error) { return "", nil })
			return err
		},
		addresses: ownAddresses,
	}
}

const (
	setUpHere = "here"
	saveOnly  = "save"
)

// setupCommand is `pbh setup`, and `pbh` without a command. The installer starts it with the proxy of its shell, which setup offers.
func setupCommand(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.String("proxy-file", "", "a file with the web proxy to offer (the installer passes the one of its shell)")
	if done, err := parseFlags(fs, args, out); done {
		return err
	}
	if fs.NArg() != 0 {
		return usage("unexpected setup arguments")
	}
	if !isTerminal(os.Stdin) {
		return usage("pbh setup asks questions and needs a terminal; without one put the settings into " + settingsPath + " and run pbh apply")
	}
	if os.Geteuid() != 0 {
		return elevated(ctx, append([]string{"setup"}, args...), out)
	}
	proxy, err := lineProxy(fs)
	if err != nil {
		return err
	}
	if proxy != "" {
		shellProxy = proxy
	}
	return setup(ctx, out)
}

func setup(ctx context.Context, out io.Writer) error {
	if reportsToPaperboat() {
		fmt.Fprintln(out, "pbh reports its own errors to Paperboat: what failed, where in pbh, and a random number for this machine, never names, addresses or settings. To switch that off run: pbh setup --no-telemetry")
	}
	ask := terminalAsker(ctx, out)
	file, err := settings.Load(settingsPath)
	if errors.Is(err, os.ErrNotExist) {
		what, err := ask.choose("What do you want to do?", "", "", []selector.Item{
			{ID: setUpHere, Title: "Set up my own Paperboat"},
			{ID: "machine", Title: "Add this machine to a Paperboat I already run"},
			{ID: "restore", Title: "Restore my Paperboat from a backup"},
			{ID: "account", Title: "Add this machine to my account on Paperboat's own service"},
		})
		if err != nil {
			return stopped(err)
		}
		switch what {
		case "restore":
			return restoreCommand(ctx, nil, out)
		case "machine":
			fmt.Fprintln(out, "In its admin panel open Main servers and choose Add a machine. Run the command it shows here.")
			return nil
		case "account":
			fmt.Fprintln(out, "In the console open Network, your region, and choose Add node. Run the command it shows here.")
			return nil
		}
		if file, err = settings.Parse("# My Paperboat. After a change by hand run: pbh apply\n"); err != nil {
			return err
		}
	} else if err != nil {
		return commandError(err.Error())
	}
	apply, err := ask.setup(ctx, file)
	if err != nil {
		return stopped(err)
	}
	if err := errors.Join(keepNoTelemetry(file), file.Save(settingsPath)); err != nil {
		return withMessage("the settings could not be written to "+settingsPath, err)
	}
	if !apply {
		fmt.Fprintf(out, "Saved to %s. Nothing else changed; pbh apply sets it up.\n", settingsPath)
		return nil
	}
	return applyCommand(ctx, nil, out)
}

// stopped is a question left with Esc: nothing was written.
func stopped(err error) error {
	if errors.Is(err, prompt.ErrCanceled) || errors.Is(err, selector.ErrCanceled) {
		return commandError("Stopped. Nothing was changed.")
	}
	return err
}

// question is one line of the summary: it is asked when a value is missing, and again when the line is chosen.
type question struct {
	id, title string
	here      func(*settings.File) bool // nil: on every machine
	answered  func(*settings.File) bool
	shown     func(*settings.File) string
	ask       func(asker, context.Context, *settings.File) error
}

var questions = []question{
	{"proxy", "Web proxy", nil, func(f *settings.File) bool {
		return shellProxy == "" || f.Get(installation.HTTPProxy)+f.Get(installation.HTTPSProxy) != ""
	}, shownProxy, asker.proxy},
	{"parts", "On this machine", func(f *settings.File) bool { return f.Get(installation.ServerAddress) == "" }, has(installation.PartsHere), value(installation.PartsHere), asker.parts},
	{"domain", "Domain", serverIn, has("PAPERBOAT_DOMAIN"), value("PAPERBOAT_DOMAIN"), asker.domain},
	{"dns", "DNS", serverIn, has(installation.DNSProvider), shownDNS, asker.dns},
	{"email", "First admin", serverIn, has("PAPERBOAT_OPERATOR_EMAIL"), value("PAPERBOAT_OPERATOR_EMAIL"), asker.email},
	{"database", "Database", serverIn, func(f *settings.File) bool {
		return databaseIn(f) || f.Get(databaseSetting)+f.Get(databaseSetting+"_FILE") != ""
	}, shownDatabase, asker.database},
	{"storage", "File storage", serverIn, func(f *settings.File) bool {
		return storageIn(f) || f.Get(installation.StorageToS3Prefix+"ENDPOINT") != ""
	}, shownStorage, asker.storage},
	{"address", "Address for the server", databaseAlone, has(installation.Address), value(installation.Address), asker.address},
	{"clients", "The server's machine", databaseAlone, has(installation.DatabaseClients), value(installation.DatabaseClients), asker.clients},
	{"backups", "Database backup", databaseIn, has(installation.BackupSchedule), shownBackups, asker.backups},
	{"mail", "Mail", serverIn, nil, shownMail, asker.mail},
}

func serverIn(file *settings.File) bool {
	here, err := partsHere(file)
	return err == nil && slices.Contains(here, installation.Server)
}

func has(name string) func(*settings.File) bool {
	return func(f *settings.File) bool { return f.Get(name) != "" }
}

func value(name string) func(*settings.File) string {
	return func(f *settings.File) string { return f.Get(name) }
}

// setup asks what the file does not say yet, then shows everything. apply is false for "save the file and stop".
func (a asker) setup(ctx context.Context, file *settings.File) (apply bool, err error) {
	fresh := len(file.All()) == 0
	for _, q := range questions {
		if (q.here == nil || q.here(file)) && (q.answered != nil && !q.answered(file) || q.answered == nil && fresh) {
			if err := q.ask(a, ctx, file); err != nil {
				return false, err
			}
		}
	}
	for {
		rows := []selector.Item{{ID: setUpHere, Title: "Set it up", Action: true}, {ID: saveOnly, Title: "Save the file and stop", Action: true}}
		for _, q := range questions {
			if q.here == nil || q.here(file) {
				rows = append(rows, selector.Item{ID: q.id, Title: q.title, Description: q.shown(file), Group: "Choose a line to change it"})
			}
		}
		chosen, err := a.choose("This is what you get", "", setUpHere, rows)
		if err != nil {
			return false, err
		}
		if chosen == setUpHere || chosen == saveOnly {
			return chosen == setUpHere, nil
		}
		for _, q := range questions {
			// Another answer to where the parts run may need more: whatever is still open is asked too.
			if q.id == chosen || (q.here == nil || q.here(file)) && q.answered != nil && !q.answered(file) {
				if err := q.ask(a, ctx, file); err != nil && !errors.Is(err, prompt.ErrCanceled) && !errors.Is(err, selector.ErrCanceled) {
					return false, err // Esc goes back to the summary
				}
			}
		}
	}
}

// proxy comes first: the next questions already need the internet.
func (a asker) proxy(_ context.Context, file *settings.File) error {
	now := file.Get(installation.HTTPSProxy)
	if now == "" {
		now = shellProxy
	}
	answer, err := a.text("Does this machine reach the internet through a web proxy?", "Such as http://proxy.example.com:3128. Leave it empty if not.", now, func(v string) error {
		if v = strings.TrimSpace(v); v != "" && !containers.ValidProxy(v) {
			return errors.New("write an address such as http://proxy.example.com:3128")
		}
		return nil
	})
	if err != nil {
		return err
	}
	answer = strings.TrimSpace(answer)
	return errors.Join(file.Set(installation.HTTPProxy, answer), file.Set(installation.HTTPSProxy, answer), useProxy(answer))
}

func shownProxy(file *settings.File) string {
	if u, err := url.Parse(file.Get(installation.HTTPSProxy)); err == nil && u.Host != "" {
		return u.Host // never the password
	}
	return "none"
}

func (a asker) domain(_ context.Context, file *settings.File) error {
	answer, err := a.text("Which domain should Paperboat use?", "A part of your domain is fine, such as boat.example.com: your website keeps its own.", file.Get("PAPERBOAT_DOMAIN"), func(v string) error {
		if !containers.ValidDomain(strings.TrimSpace(v)) {
			return errors.New("write a name such as boat.example.com, in small letters")
		}
		return nil
	})
	if err != nil {
		return err
	}
	return file.Set("PAPERBOAT_DOMAIN", strings.TrimSpace(answer))
}

func (a asker) email(_ context.Context, file *settings.File) error {
	answer, err := a.text("Your e-mail", "For the first admin and the certificates. Nothing is sent to it.", file.Get("PAPERBOAT_OPERATOR_EMAIL"), func(v string) error {
		if !containers.ValidEmail(strings.TrimSpace(v)) {
			return errors.New("write an address such as you@example.com")
		}
		return nil
	})
	if err != nil {
		return err
	}
	return file.Set("PAPERBOAT_OPERATOR_EMAIL", strings.TrimSpace(answer))
}

// dns asks for the company and its key until the key does what Paperboat needs, or the owner stops.
func (a asker) dns(ctx context.Context, file *settings.File) error {
	domain := file.Get("PAPERBOAT_DOMAIN")
	lookup, cancel := context.WithTimeout(ctx, 20*time.Second)
	zone, servers, err := dnsrecords.Zone(lookup, a.nameServers, domain)
	cancel()
	if err != nil {
		return withMessage("nobody answers for the DNS of "+domain+": check the name, or register the domain first", err)
	}
	about, selected := "The name servers of "+zone+" are not known to Paperboat. Choose the company, or move the domain's DNS to one of these.", file.Get(installation.DNSProvider)
	if found, ok := companies.Find(servers); ok {
		about = "Found: " + found.Label + ". Press Enter, or choose another one."
		if selected == "" {
			selected = found.Name
		}
	}
	var rows []selector.Item
	for _, c := range companies.All() {
		rows = append(rows, selector.Item{ID: c.Name, Title: c.Label})
	}
	for {
		name, err := a.choose("Which company manages the DNS of "+zone+"?", about, selected, rows)
		if err != nil {
			return err
		}
		company, _ := companies.Lookup(name)
		fields := map[string]string{}
		for _, field := range company.Fields {
			if fields[field.Name], err = a.dnsField(company, field, file); err != nil {
				return err
			}
			if fields[field.Name] == "" {
				delete(fields, field.Name)
			}
		}
		fmt.Fprintf(a.out, "Trying the key: records are added below %s, read and deleted again.\n", domain)
		if err = a.testKey(ctx, name, fields, zone, domain); err == nil {
			return keepDNS(file, name, fields)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		about, selected = company.Label+" did not accept the key: "+err.Error()+". Try again, or choose another company.", name
	}
}

func dnsSetting(field string) string { return installation.DNSPrefix + strings.ToUpper(field) }

func (a asker) dnsField(company companies.Company, field companies.Field, file *settings.File) (string, error) {
	now, err := file.Value(dnsSetting(field.Name))
	if err != nil || file.Get(installation.DNSProvider) != company.Name {
		now = ""
	}
	title := company.Label + ": " + field.Label
	for {
		about, answer := "", ""
		if !field.Required {
			about = "Leave it empty if you do not have one."
		}
		if field.Secret {
			if now != "" {
				about = "Leave it empty to keep the present one."
			}
			if answer, err = a.secret(title, about); answer == "" {
				answer = now
			}
		} else {
			answer, err = a.text(title, about, now, func(v string) error {
				if field.Required && strings.TrimSpace(v) == "" {
					return errors.New("this one is needed")
				}
				return nil
			})
		}
		if answer = strings.TrimSpace(answer); err != nil || answer != "" || !field.Required {
			return answer, err
		}
	}
}

// keepDNS writes the company and its fields, and takes the fields of another company out.
func keepDNS(file *settings.File, company string, fields map[string]string) error {
	for _, s := range file.All() {
		if strings.HasPrefix(s.Name, installation.DNSPrefix) {
			if err := file.Set(s.Name, ""); err != nil {
				return err
			}
		}
	}
	if err := file.Set(installation.DNSProvider, company); err != nil {
		return err
	}
	for name, value := range fields {
		if err := file.Set(dnsSetting(name), value); err != nil {
			return err
		}
	}
	return nil
}

func shownDNS(file *settings.File) string {
	company, _ := companies.Lookup(file.Get(installation.DNSProvider))
	if on, err := strconv.ParseBool(file.Get("PAPERBOAT_CERTIFICATES_MANAGE_EDGE_WILDCARDS")); err == nil && !on {
		return company.Label + ", records made by you"
	}
	return company.Label + ", records made by Paperboat"
}

// partChoices are the parts "Let me choose" asks for; the server is what is being set up.
var partChoices = []struct {
	part  installation.Part
	title string
}{{installation.Database, "The database"}, {installation.Storage, "The file storage"}, {installation.Console, "The console"}, {installation.Admin, "The admin panel"}, {installation.Node, "Tunnels and relay"}, {installation.Watcher, "The watcher"}}

// databaseOnly also takes out what belongs to the server: pbh apply refuses it here, and no question shows it any more.
func databaseOnly(file *settings.File) error {
	return errors.Join(file.Set(installation.PartsHere, string(installation.Database)), dropSettings(file, func(name string) bool {
		return !installation.PbhReads(strings.TrimSuffix(name, "_FILE")) && !errorTracker(name) ||
			strings.HasPrefix(name, installation.DNSPrefix) || strings.HasPrefix(name, installation.StorageToS3Prefix)
	}))
}

func (a asker) parts(_ context.Context, file *settings.File) error {
	here := []installation.Part{installation.Server}
	places := []selector.Item{{ID: "all", Title: "Everything on this machine"}, {ID: "some", Title: "Let me choose"}}
	if !containers.ServerInstalled(defaultState) { // it cannot leave, and its settings would be lost
		places = append(places, selector.Item{ID: "database", Title: "Only the database here, for a server on another machine"})
	}
	where, err := a.choose("Where should the parts run?", "", "", places)
	if err != nil {
		return err
	}
	if where == "database" {
		return databaseOnly(file)
	}
	for _, choice := range partChoices {
		answer := "yes"
		if where == "some" {
			if answer, err = a.choose(choice.title+" on this machine?", "", "yes", yesOrNo("Yes", "No")); err != nil {
				return err
			}
		}
		if answer == "yes" {
			here = append(here, choice.part)
		}
	}
	slices.SortFunc(here, inOrder)
	if slices.Contains(here, installation.Database) {
		if err := file.Set(databaseSetting, ""); err != nil {
			return err
		}
	} else if err := dropBackups(file); err != nil {
		return err
	}
	if slices.Contains(here, installation.Storage) {
		if err := dropStorage(file); err != nil {
			return err
		}
	}
	return file.Set(installation.PartsHere, partNames(here))
}

func storageIn(file *settings.File) bool {
	here, err := partsHere(file)
	return err == nil && slices.Contains(here, installation.Storage)
}

func dropStorage(file *settings.File) error {
	return dropSettings(file, func(name string) bool { return strings.HasPrefix(name, installation.StorageToS3Prefix) })
}

// storage asks for the owner's S3; the storage on this machine needs no answer.
func (a asker) storage(_ context.Context, file *settings.File) error {
	next, err := settings.Parse(file.Text()) // Esc in between changes nothing
	if err != nil {
		return err
	}
	if storageIn(file) {
		where, err := a.choose("Where are the files kept?", "", "here", []selector.Item{{ID: "here", Title: "On this machine"}, {ID: "elsewhere", Title: "In my own S3 storage"}})
		if err != nil || where == "here" {
			return err
		}
		here, err := partsHere(file)
		if err != nil {
			return err
		}
		here = slices.DeleteFunc(here, func(p installation.Part) bool { return p == installation.Storage })
		if err := next.Set(installation.PartsHere, partNames(here)); err != nil {
			return err
		}
	}
	about := "Recordings and files that wait for a computer go there."
	for {
		for _, field := range []database.PlaceField{
			{Name: "ENDPOINT", Needed: true, Help: "Address of your S3 storage"}, {Name: "REGION", Needed: true, Help: "Region of the bucket"}, {Name: "BUCKET", Needed: true, Help: "Name of the bucket"},
			{Name: "ACCESS_KEY", Needed: true, Secret: true, Help: "Access key ID"}, {Name: "SECRET_KEY", Needed: true, Secret: true, Help: "Secret access key"},
		} {
			if err := a.field(next, installation.StorageToS3Prefix, field, about); err != nil {
				return err
			}
			about = ""
		}
		style, selected := "", "no"
		if next.Get(installation.StorageToS3Prefix+"PATH_STYLE") == "true" {
			selected = "yes"
		}
		if style, err = a.choose("Does it want the bucket in the path?", "MinIO and Garage do, the large companies do not.", selected, yesOrNo("Yes", "No")); err != nil {
			return err
		}
		if err := next.Set(installation.StorageToS3Prefix+"PATH_STYLE", map[string]string{"yes": "true"}[style]); err != nil {
			return err
		}
		if _, err = containers.OwnStorage(next.Value); err == nil {
			*file = *next
			return nil
		}
		about = err.Error()
	}
}

func shownStorage(file *settings.File) string {
	if storageIn(file) {
		return "on this machine"
	}
	return fmt.Sprintf("S3 bucket %s at %s", file.Get(installation.StorageToS3Prefix+"BUCKET"), file.Get(installation.StorageToS3Prefix+"ENDPOINT"))
}

func databaseIn(file *settings.File) bool {
	here, err := partsHere(file)
	return err == nil && slices.Contains(here, installation.Database)
}

// database asks how to reach a database elsewhere; the one on this machine needs no answer.
func (a asker) database(ctx context.Context, file *settings.File) error {
	if databaseIn(file) {
		where, err := a.choose("Where is the database?", "", "here", []selector.Item{{ID: "here", Title: "On this machine"}, {ID: "elsewhere", Title: "I have one elsewhere"}})
		if err != nil || where == "here" {
			return err
		}
	}
	about := "PostgreSQL 17 or newer: postgres://user:password@host:5432/paperboat. Or the command that pbh printed on the database's machine."
	for {
		dsn, err := a.secret("How is your database reached?", about)
		if err != nil {
			return err
		}
		if err = a.tryDatabase(ctx, dsn); err == nil {
			var here []installation.Part
			if listed, err := partsHere(file); err == nil {
				here = slices.DeleteFunc(listed, func(p installation.Part) bool { return p == installation.Database })
			}
			return errors.Join(dropBackups(file), file.Set(databaseSetting, dsn), file.Set(installation.PartsHere, partNames(here)))
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		about = err.Error()
	}
}

func shownDatabase(file *settings.File) string {
	if databaseIn(file) {
		return "on this machine"
	}
	dsn, err := file.Value(databaseSetting)
	if code, coded, _ := readDatabaseCode(dsn); coded {
		dsn = code.Connection
	}
	if u, parse := url.Parse(dsn); err == nil && parse == nil && u.Host != "" {
		return "PostgreSQL at " + u.Host // never the password
	}
	return "not set"
}

// ownAddresses are the addresses of this machine that another one may reach.
func ownAddresses() []string {
	var own []string
	all, _ := net.InterfaceAddrs()
	for _, one := range all {
		if network, ok := one.(*net.IPNet); ok && network.IP.IsGlobalUnicast() {
			own = append(own, network.IP.String())
		}
	}
	return own
}

func (a asker) address(_ context.Context, file *settings.File) error {
	var rows []selector.Item
	for _, own := range a.addresses() {
		rows = append(rows, selector.Item{ID: own, Title: own})
	}
	if len(rows) == 0 {
		return commandError("this machine has no network address the server could reach")
	}
	chosen, err := a.choose("At which address does the server reach this machine?", "One in your own network is best.", file.Get(installation.Address), rows)
	if err != nil {
		return err
	}
	return file.Set(installation.Address, chosen)
}

func (a asker) clients(_ context.Context, file *settings.File) error {
	answer, err := a.text("Which address does the server's machine have?", "The database lets in only that one.", file.Get(installation.DatabaseClients), func(v string) error {
		for _, one := range strings.Split(v, ",") {
			if net.ParseIP(strings.TrimSpace(one)) == nil {
				return errors.New("write an address such as 10.0.0.5")
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return file.Set(installation.DatabaseClients, strings.TrimSpace(answer))
}

func (a asker) mail(_ context.Context, file *settings.File) error {
	has, err := a.choose("Do you have a mail server?", "Without one, invitation and reset links are shown to copy.", "", []selector.Item{{ID: "no", Title: "Skip"}, {ID: "yes", Title: "Yes"}})
	if err != nil {
		return err
	}
	names := []string{"PAPERBOAT_SMTP_HOST", "PAPERBOAT_SMTP_PORT", "PAPERBOAT_SMTP_USERNAME", "PAPERBOAT_SMTP_PASSWORD", "PAPERBOAT_MAIL_FROM"}
	answers := make([]string, len(names))
	if has == "yes" {
		for i, q := range []struct {
			title, initial string
			good           func(string) bool
		}{
			{"Mail server", "", func(v string) bool { return v != "" && !strings.ContainsAny(v, " :/") }},
			{"Port", "587", func(v string) bool { n, err := strconv.Atoi(v); return err == nil && n > 0 && n < 65536 }},
			{"User", "", func(string) bool { return true }},
			{},
			{"Sender", "", func(v string) bool { return containers.ValidEmail(v) }},
		} {
			if names[i] == "PAPERBOAT_SMTP_PASSWORD" {
				if answers[i], err = a.secret("Password", ""); err != nil {
					return err
				}
				continue
			}
			initial := file.Get(names[i])
			if initial == "" {
				initial = q.initial
			}
			if answers[i], err = a.text(q.title, "", initial, func(v string) error {
				if !q.good(strings.TrimSpace(v)) {
					return errors.New("this does not look right")
				}
				return nil
			}); err != nil {
				return err
			}
		}
	}
	for i, name := range names { // only now: Esc in between changes nothing
		if err := file.Set(name, strings.TrimSpace(answers[i])); err != nil {
			return err
		}
	}
	return nil
}

func shownMail(file *settings.File) string {
	if host := file.Get("PAPERBOAT_SMTP_HOST"); host != "" {
		return "sent through " + host
	}
	return "none; invitation and reset links are shown to copy"
}
