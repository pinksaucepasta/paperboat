package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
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
	"github.com/pinksaucepasta/paperboat/helper/internal/steps"
	"github.com/pinksaucepasta/paperboat/shared/dnsrecords"
	"github.com/pinksaucepasta/paperboat/shared/dnsrecords/companies"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/prompt"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/pinksaucepasta/paperboat/shared/smtpmail"
	"github.com/spf13/cobra"
)

// `pbh` without a command asks its questions one at a time and writes the answers into the settings file. With a file in place it
// starts at the summary, where every line can be changed. Once something is installed it opens the home screen instead (home.go).

// asker is the terminal; tests answer themselves.
type asker struct {
	choose func(title, about, selected string, rows []selector.Item) (string, error) // the row's ID
	text   func(title, about, initial string, good func(string) error) (string, error)
	secret func(title, about, wrong string) (string, error) // wrong: what the last answer was refused for
	tick   func(title string, rows []selector.Item, ticked map[string]bool) error
	out    io.Writer

	nameServers dnsrecords.NameServers
	testKey     func(ctx context.Context, company string, fields map[string]string, zone, domain string) error
	testPlace   func(context.Context, database.Backups) error
	testStorage func(ctx context.Context, server map[string]string) error // the server's settings for the owner's S3
	testMail    func(ctx context.Context, answers map[string]string, password, to string) error
	hostKey     func(ctx context.Context, host string, port int) (key, fingerprint string, err error)
	tryDatabase func(ctx context.Context, value string) error
	addresses   func() []string // of this machine
	answered    *string         // the answers so far, shown above the next question
	esc         *string         // what Esc does, for the footer
	refused     *string         // why the last answer has to be given again, shown once by choose and text
}

func terminalAsker(ctx context.Context, out io.Writer) asker {
	resolver, answered, esc, refused := net.DefaultResolver, new(string), new("stop"), new(string)
	boat := func() (header, short string) { // the boat stands above the first question, the answers above the others
		if *answered == "" && *esc == "stop" {
			return brand(""), "Paperboat " + version
		}
		return *answered, ""
	}
	return asker{
		choose: func(title, about, selected string, rows []selector.Item) (string, error) {
			problem := sentence(*refused)
			*refused = ""
			header, short := boat()
			row, err := selector.Choose(selector.Options{Context: ctx, Header: header, ShortHeader: short, Title: title, Subtitle: about, Items: rows, Selected: selected, Output: out, Select: "choose", Back: *esc, Problem: problem})
			return row.ID, err
		},
		text: func(title, about, initial string, good func(string) error) (string, error) {
			problem := sentence(*refused)
			*refused = ""
			return prompt.Text(prompt.TextOptions{Context: ctx, Problem: problem, Header: *answered, Back: *esc, Title: title, Description: about, Initial: initial, Output: out, Validate: func(v string) error {
				if err := good(v); err != nil {
					return errors.New(sentence(err.Error()))
				}
				return nil
			}})
		},
		tick: func(title string, rows []selector.Item, ticked map[string]bool) error {
			shown := func() []selector.Item {
				list := slices.Clone(rows)
				for i, row := range list {
					list[i].Ticks, list[i].Title = true, map[bool]string{true: "[x] ", false: "[ ] "}[ticked[row.ID]]+row.Title
				}
				return list
			}
			_, err := selector.Choose(selector.Options{Context: ctx, Header: *answered, Title: title, Subtitle: "Space ticks, Enter goes on.", Items: shown(), Output: out, Select: "go on", Back: *esc,
				Cycle: func(id string, _ int) []selector.Item { ticked[id] = !ticked[id]; return shown() }})
			return err
		},
		secret: func(title, about, wrong string) (string, error) {
			value, err := prompt.Secret(prompt.SecretOptions{Context: ctx, Header: *answered, Back: *esc, Problem: sentence(wrong), Title: title, Description: about, Output: out, MaxBytes: containers.MaxServerSecretBytes})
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
		testPlace:   tryPlace,
		testStorage: tryStorage,
		testMail:    tryMail,
		hostKey:     database.HostKey,
		tryDatabase: func(ctx context.Context, value string) error {
			fmt.Fprintln(out, "Checking the database")
			_, err := reachDatabase(ctx, value, true, func(string, []byte) (string, error) { return "", nil })
			return err
		},
		addresses: ownAddresses,
		answered:  answered,
		esc:       esc,
		refused:   refused,
	}
}

// show puts what is answered above the next question, never a secret (question.shown).
func (a asker) show(asked []question, file *settings.File) {
	if a.answered == nil {
		return
	}
	var lines []string
	for _, q := range asked {
		lines = append(lines, fmt.Sprintf("%-22s%s", q.title, q.shown(file)))
	}
	*a.answered = strings.Join(lines, "\n")
	a.goesBack(len(asked) > 0)
}

// goesBack says whether Esc goes back to something or stops, and answers what it did before.
func (a asker) goesBack(back bool) (before bool) {
	if a.esc != nil {
		before = *a.esc == "back"
		*a.esc = map[bool]string{true: "back", false: "stop"}[back]
	}
	return before
}

// sentence makes an error's text one that can stand alone.
func sentence(text string) string {
	if text == "" {
		return ""
	}
	text = strings.ReplaceAll(text, "\n", ". ") // errors.Join puts each on its line
	return strings.ToUpper(text[:1]) + strings.TrimSuffix(text[1:], ".") + "."
}

func (a asker) refuse(why string) {
	if a.refused != nil {
		*a.refused = why
	}
}

func leftWithEsc(err error) bool {
	return !errors.Is(err, prompt.ErrInterrupted) && (errors.Is(err, prompt.ErrCanceled) || errors.Is(err, selector.ErrCanceled))
}

const (
	setUpHere = "here"
	saveOnly  = "save"
)

// setupCommandC is `pbh setup`, and plain `pbh` without a command.
func setupCommandC() *cobra.Command {
	command := &cobra.Command{
		Use:   "setup",
		Short: "Set this machine up, or open the home screen where Paperboat runs (also plain pbh)",
		Long: `Ask what this machine becomes: your own Paperboat, one restored from a backup, or a part of one. The answers go into
/etc/paperboat/paperboat.env. Run it again to go on where you stopped. Where Paperboat runs already it opens the home
screen: what runs, updates, diagnostics, the admin sign-in link and the settings. Needs a terminal and root (it re-runs itself with sudo).`,
		Example: "  pbh setup",
		Args:    noArgsUsage("unexpected setup arguments"),
		RunE: func(cmd *cobra.Command, args []string) error {
			proxyFile, _ := cmd.Flags().GetString("proxy-file")
			return setupRun(cmd.Context(), proxyFile, cmd.OutOrStdout())
		},
	}
	command.Flags().String("proxy-file", "", "a file with the internet proxy to use (the installer passes the one of its shell)")
	return command
}

// setupRun is `pbh setup` once its flags are read. The installer starts it with the proxy of its shell, which setup takes over.
func setupRun(ctx context.Context, proxyFile string, out io.Writer) error {
	if !isTerminal(os.Stdin) {
		return usage("pbh setup asks questions and needs a terminal; without one put the settings into " + settingsPath + " and run pbh apply")
	}
	if os.Geteuid() != 0 {
		return elevatedHere(ctx, out)
	}
	proxy, err := lineProxy(proxyFile)
	if err != nil {
		return err
	}
	if proxy != "" {
		shellProxy = proxy
	}
	return setup(ctx, out)
}

func setup(ctx context.Context, out io.Writer) error {
	if installedHere(defaultState) {
		return home(ctx, defaultState, out)
	}
	if reportsToPaperboat() {
		fmt.Fprintln(out, "pbh sends its own errors to Paperboat, without names or addresses. Turn off: pbh setup --no-telemetry")
	}
	ask := terminalAsker(ctx, out)
	file, err := settings.Load(settingsPath)
	if errors.Is(err, os.ErrNotExist) {
		what, err := ask.start()
		if err != nil {
			return stopped(err)
		}
		switch what {
		case "restore":
			return restoreCommand(ctx, restoreOptions{}, out)
		case "pages":
			fmt.Fprintln(out, "Open Servers in the admin panel, choose Add server and run its command here.")
			return nil
		case "node":
			fmt.Fprintln(out, "Open Regions in the admin panel, choose a region, then Add node, and run its command here.")
			return nil
		case "account":
			fmt.Fprintln(out, "Open Network, your region, Add node in the console and run its command here.")
			return nil
		}
		if file, err = newSettings(what == "database"); err != nil {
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
		fmt.Fprintf(out, "Saved in %s. Set it up later: pbh apply\n", settingsPath)
		return nil
	}
	return applyOnScreen(ctx, out)
}

func applyOnScreen(ctx context.Context, out io.Writer) error {
	screen := steps.New(out)
	err := applyCommand(ctx, applyOptions{src: emptyFlags}, screen)
	screen.Close(err != nil)
	return err
}

// start asks what an empty machine becomes: "here", "restore", "account", or a part of an installation: "database", "pages", "node".
func (a asker) start() (string, error) {
	for {
		what, err := a.choose("What do you want to do?", "", "", []selector.Item{
			{ID: setUpHere, Title: "New installation"},
			{ID: "join", Title: "Join my existing installation", Description: "This machine runs one part of it"},
			{ID: "restore", Title: "Restore from a backup"},
			{ID: "account", Title: "Add a node to Paperboat Cloud", Description: "Your own relay and edge for our service"},
		})
		if err != nil || what != "join" {
			return what, err
		}
		a.goesBack(true)
		what, err = a.choose("What should this machine run?", "", "", []selector.Item{
			{ID: "database", Title: "Database", Description: "Set it up before the server"},
			{ID: "pages", Title: "Console, admin panel or watcher"},
			{ID: "node", Title: "Tunnels and relay"},
		})
		a.goesBack(false)
		if !leftWithEsc(err) {
			return what, err
		}
	}
}

// newSettings is the file of a first setup, with the proxy of the shell: only now, so that one that was taken out stays out.
func newSettings(onlyDatabase bool) (*settings.File, error) {
	file, err := settings.Parse("# My Paperboat. After a change by hand run: pbh apply\n")
	if err == nil && shellProxy != "" {
		err = setProxy(file, shellProxy)
	}
	if err == nil && onlyDatabase {
		err = file.Set(installation.PartsHere, string(installation.Database))
	}
	return file, err
}

// stopped is a question left with Esc or Ctrl+C: nothing was written.
func stopped(err error) error {
	if errors.Is(err, prompt.ErrCanceled) || errors.Is(err, selector.ErrCanceled) || errors.Is(err, selector.ErrInterrupted) {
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
	{"proxy", "Internet proxy", func(f *settings.File) bool {
		return shellProxy+f.Get(installation.HTTPProxy)+f.Get(installation.HTTPSProxy) != ""
	}, func(*settings.File) bool { return true }, shownProxy, asker.proxy}, // never asked, see setProxy
	{"parts", "What runs here", func(f *settings.File) bool { return f.Get(installation.ServerAddress) == "" }, has(installation.PartsHere), shownParts, asker.parts},
	{"domain", "Domain", serverIn, has("PAPERBOAT_DOMAIN"), value("PAPERBOAT_DOMAIN"), asker.domain},
	{"region_name", "Region", serverAndNodeIn, has(installation.RegionName), value(installation.RegionName), asker.regionName},
	{"region_id", "Region ID", serverAndNodeIn, has(installation.RegionID), value(installation.RegionID), asker.regionID},
	{"node_id", "Node ID", serverAndNodeIn, has(installation.NodeID), value(installation.NodeID), asker.nodeID},
	{"dns", "DNS", serverIn, has(installation.DNSProvider), shownDNS, asker.dns},
	{"email", "Email", serverIn, has("PAPERBOAT_OPERATOR_EMAIL"), value("PAPERBOAT_OPERATOR_EMAIL"), asker.email},
	{"database", "Database", serverIn, func(f *settings.File) bool {
		return databaseIn(f) || f.Get(databaseSetting)+f.Get(databaseSetting+"_FILE") != ""
	}, shownDatabase, asker.database},
	{"storage", "File storage", serverIn, func(f *settings.File) bool {
		return storageIn(f) || f.Get(installation.StorageToS3Prefix+"ENDPOINT") != ""
	}, shownStorage, asker.storage},
	{"address", "Address for the server", databaseAlone, has(installation.Address), value(installation.Address), asker.address},
	{"clients", "Server's machine", databaseAlone, has(installation.DatabaseClients), value(installation.DatabaseClients), asker.clients},
	{"backups", "Backups", databaseIn, has(installation.BackupSchedule), shownBackups, asker.backups},
	{"mail", "Mail server", serverIn, nil, shownMail, asker.mail},
	{"support", "Support address", serverIn, nil, shownSupport, asker.support},
}

func serverIn(file *settings.File) bool {
	here, err := partsHere(file)
	return err == nil && slices.Contains(here, installation.Server)
}

func serverAndNodeIn(file *settings.File) bool {
	here, err := partsHere(file)
	return err == nil && slices.Contains(here, installation.Server) && slices.Contains(here, installation.Node)
}

func has(name string) func(*settings.File) bool {
	return func(f *settings.File) bool { return f.Get(name) != "" }
}

func value(name string) func(*settings.File) string {
	return func(f *settings.File) string { return f.Get(name) }
}

// setup asks what the file does not say yet, then shows everything. apply is false for "save the file and stop".
func (a asker) setup(ctx context.Context, file *settings.File) (apply bool, err error) {
	fresh := file.Get(installation.PartsHere) == ""
	var asked []question
	again := "" // the question Esc went back to: it has an answer already
	for i := 0; i < len(questions); i++ {
		q := questions[i]
		if q.id != again && ((q.here != nil && !q.here(file)) || q.answered != nil && q.answered(file) || q.answered == nil && !fresh) {
			continue
		}
		a.show(asked, file)
		err := q.ask(a, ctx, file)
		if leftWithEsc(err) && len(asked) > 0 {
			last := asked[len(asked)-1]
			asked, again = asked[:len(asked)-1], last.id
			i = slices.IndexFunc(questions, func(q question) bool { return q.id == last.id }) - 1
			continue
		}
		if err != nil {
			return false, err
		}
		asked, again = append(asked, q), ""
	}
	a.show(nil, file)
	for {
		rows := []selector.Item{{ID: setUpHere, Title: "Install now", Action: true}, {ID: saveOnly, Title: "Save and finish later", Action: true}}
		for _, q := range questions {
			if q.here == nil || q.here(file) {
				rows = append(rows, selector.Item{ID: q.id, Title: q.title, Description: q.shown(file), Group: "Change an answer"})
			}
		}
		chosen, err := a.choose("Ready to install", "", setUpHere, rows)
		if err != nil {
			return false, err
		}
		if chosen == setUpHere || chosen == saveOnly {
			return chosen == setUpHere, nil
		}
		a.goesBack(true) // to the summary
		for _, q := range questions {
			// Another answer to where the parts run may need more: whatever is still open is asked too.
			if q.id == chosen || (q.here == nil || q.here(file)) && q.answered != nil && !q.answered(file) {
				if err := q.ask(a, ctx, file); err != nil && !leftWithEsc(err) {
					return false, err // Esc goes back to the summary
				}
			}
		}
		a.goesBack(false)
	}
}

// setProxy is what setup does with the proxy of the shell before the first question, which already needs the internet.
func setProxy(file *settings.File, proxy string) error {
	return errors.Join(file.Set(installation.HTTPProxy, proxy), file.Set(installation.HTTPSProxy, proxy), useProxy(proxy))
}

func (a asker) proxy(_ context.Context, file *settings.File) error {
	now, about := file.Get(installation.HTTPSProxy), "Leave it empty if it needs none."
	if now != "" && now == shellProxy {
		about = "Found in your shell. " + about
	}
	answer, err := a.text("Which proxy does this machine need to reach the internet?", about, now, func(v string) error {
		if v = strings.TrimSpace(v); v != "" && !containers.ValidProxy(v) {
			return errors.New("write an address such as http://proxy.example.com:3128")
		}
		return nil
	})
	if err != nil {
		return err
	}
	return setProxy(file, strings.TrimSpace(answer))
}

func shownProxy(file *settings.File) string {
	if u, err := url.Parse(file.Get(installation.HTTPSProxy)); err == nil && u.Host != "" {
		return u.Host // never the password
	}
	return "none"
}

func (a asker) domain(_ context.Context, file *settings.File) error {
	answer, err := a.text("Which domain should Paperboat use?", "Everything gets a name under it, such as app.boat.example.com. A subdomain is fine.", file.Get("PAPERBOAT_DOMAIN"), func(v string) error {
		if !containers.ValidDomain(strings.TrimSpace(v)) {
			return errors.New("write a name in lowercase, such as boat.example.com")
		}
		return nil
	})
	if err != nil {
		return err
	}
	return file.Set("PAPERBOAT_DOMAIN", strings.TrimSpace(answer))
}

func nodeDomainHint(file *settings.File) string {
	if domain := strings.TrimSpace(file.Get("PAPERBOAT_DOMAIN")); domain != "" {
		return domain
	}
	if u, err := url.Parse(file.Get(installation.ServerAddress)); err == nil && u.Hostname() != "" {
		if domain, ok := strings.CutPrefix(u.Hostname(), "api."); ok && domain != "" {
			return domain
		}
	}
	return "<domain>"
}

func (a asker) regionName(_ context.Context, file *settings.File) error {
	answer, err := a.text("What is this region called?", "Where the server is, for example Mumbai.", file.Get(installation.RegionName), func(v string) error {
		_, err := installation.ValidRegionName(v)
		return err
	})
	if err != nil {
		return err
	}
	name, _ := installation.ValidRegionName(answer)
	return file.Set(installation.RegionName, name)
}

func (a asker) regionID(_ context.Context, file *settings.File) error {
	suggestion := ""
	if name := file.Get(installation.RegionName); name != "" {
		suggestion = installation.SlugBase(name, installation.RegionPrefixMax)
	}
	initial := cmp.Or(file.Get(installation.RegionID), suggestion)
	tunnel := cmp.Or(strings.TrimSpace(file.Get("PAPERBOAT_TUNNEL_BASE_DOMAIN")), "tunnel."+nodeDomainHint(file))
	about := fmt.Sprintf("TCP and UDP tunnels: %s.%s. Can't be changed later.", cmp.Or(initial, "mumbai"), tunnel)
	answer, err := a.text("What is the region's ID?", about, initial, func(v string) error {
		id := strings.TrimSpace(v)
		if !installation.ValidNodeID(id) || len(id) > installation.NodeIDMax-2 {
			return fmt.Errorf("use lowercase letters, digits and dashes, starting with a letter, at most %d characters", installation.NodeIDMax-2)
		}
		return nil
	})
	if err != nil {
		return err
	}
	id := strings.TrimSpace(answer)
	if old := file.Get(installation.RegionID); old != "" && old != id {
		if err := file.Set(installation.NodeID, ""); err != nil {
			return err
		}
	}
	return file.Set(installation.RegionID, id)
}

func (a asker) nodeID(_ context.Context, file *settings.File) error {
	prefix := file.Get(installation.RegionID)
	suggestion := prefix + "-1"
	initial := file.Get(installation.NodeID)
	if !strings.HasPrefix(initial, prefix+"-") {
		initial = suggestion
	}
	about := fmt.Sprintf("This node: %s.%s", suggestion, nodeDomainHint(file))
	answer, err := a.text("What is this node's ID?", about, initial, func(v string) error {
		return installation.ValidateFullNodeID(prefix, strings.TrimSpace(v))
	})
	if err != nil {
		return err
	}
	return file.Set(installation.NodeID, strings.TrimSpace(answer))
}

func (a asker) email(_ context.Context, file *settings.File) error {
	answer, err := a.text("What is your email address?", "For the first admin account and the certificates.", file.Get("PAPERBOAT_OPERATOR_EMAIL"), func(v string) error {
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
		return withMessage("no name server answers for "+domain+": check the name, register the domain, or check this machine's network", err)
	}
	about, selected := "We could not tell. Choose your DNS company.", file.Get(installation.DNSProvider)
	if found, ok := companies.Find(servers); ok {
		about = "Found: " + found.Label
		if selected == "" {
			selected = found.Name
		}
	}
	var rows []selector.Item
	for _, c := range companies.All() {
		rows = append(rows, selector.Item{ID: c.Name, Title: c.Label})
	}
	typed, typedAt := map[string]string{}, "" // kept while the company stays: one wrong field is not all of them again
	for {
		name, err := a.choose("Where is the DNS of "+zone+" managed?", about, selected, rows)
		if err != nil {
			return err
		}
		company, _ := companies.Lookup(name)
		if name != typedAt {
			typed, typedAt = map[string]string{}, name
		}
		fields, kept := map[string]string{}, map[string]string{} // what the company gets, and what the settings file keeps
		for _, field := range company.Fields {
			answer, err := a.dnsField(company, field, zone, file, typed[field.Name])
			if err != nil {
				return err
			}
			typed[field.Name] = answer
			if answer == "" {
				continue
			}
			kept[dnsAnswer(field)], fields[field.Name] = answer, answer
			if field.File {
				content, err := settings.ReadBounded(answer) // dnsField read it already
				if err != nil {
					return err
				}
				fields[field.Name] = strings.TrimSpace(string(content))
			}
		}
		fmt.Fprintln(a.out, "Checking the DNS settings")
		if err = a.testKey(ctx, name, fields, zone, domain); err == nil {
			return keepDNS(file, name, kept)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		selected = name
		a.refuse("The DNS settings did not work: " + sentence(err.Error()) + " Check them and enter them again, or choose another company.")
	}
}

func dnsSetting(field string) string { return installation.DNSPrefix + strings.ToUpper(field) }

// dnsAnswer is the setting an answer is kept in: of a key file its path, which pbh reads again at every apply.
func dnsAnswer(field companies.Field) string {
	if field.File {
		return dnsSetting(field.Name) + "_FILE"
	}
	return dnsSetting(field.Name)
}

func (a asker) dnsField(company companies.Company, field companies.Field, zone string, file *settings.File, typed string) (string, error) {
	now, err := file.Value(dnsSetting(field.Name))
	if field.File {
		now = file.Get(dnsAnswer(field))
	}
	if err != nil || file.Get(installation.DNSProvider) != company.Name {
		now = ""
	}
	now = cmp.Or(typed, now)
	title := company.Label + " " + field.Label
	for {
		const usual = "Paperboat creates its DNS records with it."
		about, answer := usual, ""
		if !field.Required {
			about = "Leave it empty if you have none."
		}
		if field.Secret && !field.File && now != "" {
			about = "Leave it empty to keep the present one."
		}
		if field.Name == company.Fields[0].Name { // what the key must be allowed to do stands above the first question
			if about == usual {
				about = ""
			}
			about = strings.Join(strings.Fields("It must be allowed to read and change the DNS records of "+zone+". "+company.Note+" "+about), " ")
		}
		if field.File {
			answer, err = a.text(title, "The path of the file on this machine.", now, func(v string) error {
				_, err := settings.ReadBounded(strings.TrimSpace(v))
				return err
			})
		} else if field.Secret {
			if answer, err = a.secret(title, about, ""); answer == "" {
				answer = now
			}
		} else {
			answer, err = a.text(title, about, now, func(v string) error {
				if field.Required && strings.TrimSpace(v) == "" {
					return errors.New("this answer is needed")
				}
				return nil
			})
		}
		if answer = strings.TrimSpace(answer); err != nil || answer != "" || !field.Required {
			return answer, err
		}
	}
}

// keepDNS writes the company and its settings, and takes the fields of another company out.
func keepDNS(file *settings.File, company string, kept map[string]string) error {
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
	for name, value := range kept {
		if err := file.Set(name, value); err != nil {
			return err
		}
	}
	return nil
}

func shownDNS(file *settings.File) string {
	company, _ := companies.Lookup(file.Get(installation.DNSProvider))
	if on, err := strconv.ParseBool(file.Get("PAPERBOAT_CERTIFICATES_MANAGE_EDGE_WILDCARDS")); err == nil && !on {
		return company.Label + ", you add the records"
	}
	return company.Label
}

// partRows are the parts "Let me choose" lists.
var partRows = []selector.Item{{ID: string(installation.Console), Title: "Console"}, {ID: string(installation.Admin), Title: "Admin panel"}, {ID: string(installation.Database), Title: "Database"},
	{ID: string(installation.Storage), Title: "File storage"}, {ID: string(installation.Node), Title: "Tunnels and relay"},
	{ID: string(installation.Watcher), Title: "Watcher", Description: "Tells you when your server is down"}}

func (a asker) parts(ctx context.Context, file *settings.File) error {
	if databaseAlone(file) {
		return nil // it stays that
	}
	where, err := a.choose("What should run on this machine?", "", "", []selector.Item{
		{ID: "all", Title: "Everything", Description: "Server, console, admin panel, database and files"}, {ID: "some", Title: "Let me choose"}})
	if err != nil {
		return err
	}
	here := slices.Clone(installation.Parts)
	if where == "some" {
		if now, err := partsHere(file); err == nil {
			here = now
		}
		ticked := map[string]bool{}
		for _, part := range here {
			ticked[string(part)] = true
		}
		before := a.goesBack(true)
		err := a.tick("Which parts should run next to the server?", partRows, ticked)
		a.goesBack(before)
		if leftWithEsc(err) {
			return a.parts(ctx, file)
		}
		if err != nil {
			return err
		}
		ticked[string(installation.Server)] = true
		here = slices.DeleteFunc(slices.Clone(installation.Parts), func(part installation.Part) bool { return !ticked[string(part)] })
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
func (a asker) storage(ctx context.Context, file *settings.File) error {
	next, err := settings.Parse(file.Text()) // Esc in between changes nothing
	if err != nil {
		return err
	}
	if storageIn(file) {
		where, err := a.choose("Where should files be stored?", "", "here", []selector.Item{{ID: "here", Title: "On this machine"}, {ID: "elsewhere", Title: "In my own S3 storage"}})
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
	for {
		for _, field := range []database.PlaceField{
			{Name: "ENDPOINT", Needed: true, Help: "What is the S3 address?", Hint: "For example s3.eu-central-1.example.com."}, {Name: "REGION", Needed: true, Help: "Which region is the bucket in?"}, {Name: "BUCKET", Needed: true, Help: "What is the bucket called?"},
			{Name: "ACCESS_KEY", Needed: true, Secret: true, Help: "What is the access key ID?"}, {Name: "SECRET_KEY", Needed: true, Secret: true, Help: "What is the secret access key?"},
		} {
			if err := a.field(next, installation.StorageToS3Prefix, field); err != nil {
				return err
			}
		}
		if err := a.pathStyle(next, installation.StorageToS3Prefix); err != nil {
			return err
		}
		server, err := containers.OwnStorage(next.Value)
		if err == nil {
			fmt.Fprintln(a.out, "Checking the file storage")
			err = a.testStorage(ctx, server)
		}
		if err == nil {
			*file = *next
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		a.refuse("The file storage does not work: " + sentence(err.Error()) + " Check the answers.")
	}
}

func (a asker) pathStyle(file *settings.File, prefix string) error {
	selected := "no"
	if file.Get(prefix+"PATH_STYLE") == "true" {
		selected = "yes"
	}
	style, err := a.choose("Does your storage need the bucket name in the path?", "MinIO and Garage do. Most others don't.", selected, yesOrNo("Yes", "No"))
	if err != nil {
		return err
	}
	return file.Set(prefix+"PATH_STYLE", map[string]string{"yes": "true"}[style])
}

func shownParts(file *settings.File) string {
	here, err := partsHere(file)
	if err == nil && len(here) == len(installation.Parts) {
		return "everything"
	}
	if databaseAlone(file) {
		return "only the database"
	}
	return file.Get(installation.PartsHere)
}

func shownStorage(file *settings.File) string {
	if storageIn(file) {
		return "this machine"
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
		where, err := a.choose("Where is your database?", "", "here", []selector.Item{{ID: "here", Title: "On this machine"}, {ID: "elsewhere", Title: "Somewhere else"}})
		if err != nil || where == "here" {
			return err
		}
	}
	wrong := ""
	for {
		dsn, err := a.secret(databaseQuestion, databaseForm, wrong)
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
		wrong = err.Error()
	}
}

const (
	databaseQuestion = "What is your database's connection string?"
	databaseForm     = "It looks like postgres://user:password@host:5432/paperboat and needs PostgreSQL 17 or newer. Without sslmode in it, the connection is encrypted only if your database offers it. If pbh set the database up on another machine, paste the connection string it showed there."
)

func shownDatabase(file *settings.File) string {
	if databaseIn(file) {
		return "this machine"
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
	chosen, err := a.choose("Which address should the server use for this machine?", "A private address is best.", file.Get(installation.Address), rows)
	if err != nil {
		return err
	}
	return file.Set(installation.Address, chosen)
}

func (a asker) clients(_ context.Context, file *settings.File) error {
	answer, err := a.text("What is the address of the server's machine?", "The database lets only this address in.", file.Get(installation.DatabaseClients), func(v string) error {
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

// mailSettings are the settings of the mail server, in the order they are asked.
var mailSettings = []string{"PAPERBOAT_SMTP_HOST", "PAPERBOAT_SMTP_PORT", "PAPERBOAT_SMTP_USERNAME", "PAPERBOAT_SMTP_PASSWORD", "PAPERBOAT_MAIL_FROM"}

func (a asker) mail(ctx context.Context, file *settings.File) error {
	title, rows := "Do you want to add a mail server?", []selector.Item{{ID: "no", Title: "Skip for now"}, {ID: "yes", Title: "Add a mail server"}}
	if file.Get(mailSettings[0]) != "" {
		title, rows = "What about your mail server?", []selector.Item{{ID: "yes", Title: "Change it"}, {ID: "no", Title: "Remove it"}}
	}
	has, err := a.choose(title, "For invitations and password resets. Without one, you copy those links yourself.", "", rows)
	if err != nil {
		return err
	}
	password, err := file.Value(mailSettings[3])
	if err != nil {
		return commandError(err.Error())
	}
	answers := map[string]string{}
	for _, name := range mailSettings {
		answers[name] = file.Get(name)
	}
	for has == "yes" {
		if err := a.mailAnswers(answers, &password); err != nil {
			return err
		}
		fmt.Fprintln(a.out, "Sending a test email")
		err := a.testMail(ctx, answers, password, file.Get("PAPERBOAT_OPERATOR_EMAIL"))
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		a.refuse("The test email did not go out: " + sentence(err.Error()) + " Check the answers.")
	}
	for _, name := range mailSettings { // only now: Esc in between changes nothing
		value := answers[name]
		switch {
		case has != "yes":
			value = ""
		case name == mailSettings[3] && value == "":
			continue // still the one the file has, maybe as a path
		}
		if err := file.Set(name, value); err != nil {
			return err
		}
	}
	return nil
}

// mailAnswers asks for the mail server. The password's answer stays "" when the present one is kept.
func (a asker) mailAnswers(answers map[string]string, password *string) error {
	ask := func(name, title, about, wrong string, good func(string) bool) error {
		answer, err := a.text(title, about, answers[name], func(v string) error {
			if !good(strings.TrimSpace(v)) {
				return errors.New(wrong)
			}
			return nil
		})
		answers[name] = strings.TrimSpace(answer)
		return err
	}
	if err := ask(mailSettings[0], "What is your mail server's address?", "For example mail.example.com.", "write a name such as mail.example.com", func(v string) bool { return v != "" && !strings.ContainsAny(v, " :/") }); err != nil {
		return err
	}
	// The two ports that encrypt the password; the server takes no other.
	port, err := a.choose("Which port does it use?", "Paperboat sends email only over these two, both are encrypted.", cmp.Or(answers[mailSettings[1]], "587"), []selector.Item{{ID: "587", Title: "587", Description: "Most mail servers"}, {ID: "465", Title: "465"}})
	if err != nil {
		return err
	}
	answers[mailSettings[1]] = port
	if err := ask(mailSettings[2], "What is the username?", "Often the whole email address.", "this answer is needed", func(v string) bool { return v != "" }); err != nil {
		return err
	}
	about, wrong := "", ""
	if *password != "" {
		about = "Leave it empty to keep the present one."
	}
	for {
		typed, err := a.secret("What is the password?", about, wrong)
		if err != nil {
			return err
		}
		if typed != "" {
			*password, answers[mailSettings[3]] = typed, typed
		}
		if *password != "" {
			break
		}
		wrong = "this answer is needed"
	}
	return ask(mailSettings[4], "Which address should emails come from?", "For example paperboat@example.com.", "write an address such as you@example.com", containers.ValidEmail)
}

// tryMail sends the admin one email the way the server will send its own.
func tryMail(ctx context.Context, answers map[string]string, password, to string) error {
	port, err := strconv.Atoi(answers[mailSettings[1]])
	if err != nil {
		return err
	}
	_, err = smtpmail.Server{Host: answers[mailSettings[0]], Port: port, ImplicitTLS: port == 465, Username: answers[mailSettings[2]], Password: password}.Send(ctx, smtpmail.Message{
		ID: rand.Text(), Date: time.Now(), From: answers[mailSettings[4]], To: []string{to}, Subject: "Paperboat can send email", Text: "This is a test from pbh. Your mail server works."})
	return err
}

func (a asker) support(_ context.Context, file *settings.File) error {
	answer, err := a.text("Which email address should people write to for help?", "The console shows it to everyone, also before they sign in. Leave it empty to show none.", file.Get(installation.SupportEmail), func(v string) error {
		if v = strings.TrimSpace(v); v != "" && !containers.ValidEmail(v) {
			return errors.New("write an address such as help@example.com, or leave it empty")
		}
		return nil
	})
	if err != nil {
		return err
	}
	return file.Set(installation.SupportEmail, strings.TrimSpace(answer))
}

func shownSupport(file *settings.File) string {
	if address := file.Get(installation.SupportEmail); address != "" {
		return address
	}
	return "none"
}

func shownMail(file *settings.File) string {
	if host := file.Get("PAPERBOAT_SMTP_HOST"); host != "" {
		return host
	}
	return "none"
}
