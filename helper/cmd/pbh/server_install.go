package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/term"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/relay/selfhost"
)

// Official helper packages receive the server-mode images at build time, like the relay and edge images.
var defaultServerImage, defaultProxyImage string

// serverSecretInput is one secret `pbh install --server` takes as --NAME, --NAME-file or a hidden prompt. It is
// stored owner-only in the secrets directory and reaches the server by path.
type serverSecretInput struct {
	flag, file, label string
	prompt            bool // asked on a terminal when a fresh install lacks it
	visible           bool // not secret: echo the answer
}

var serverSecretInputs = []serverSecretInput{
	{"workos-client-id", containers.SecretWorkOSClientID, "WorkOS client ID", true, true},
	{"workos-api-key", containers.SecretWorkOSAPIKey, "WorkOS API key", true, false},
	{"dns-token", containers.SecretDNSToken, "Cloudflare API token with Zone DNS edit on the zones", true, false},
	{"database-url", containers.SecretDatabaseURL, "PostgreSQL URL of the server's database", true, false},
	{"diagnostics-access-key", containers.SecretDiagAccessKey, "object store access key for support diagnostics", true, false},
	{"diagnostics-secret-key", containers.SecretDiagSecretKey, "object store secret key for support diagnostics", true, false},
	{"stripe-api-key", containers.SecretStripeAPIKey, "Stripe secret API key (optional billing)", false, false},
	{"stripe-webhook-secret", containers.SecretStripeWebhook, "Stripe webhook signing secret", false, false},
	{"resend-api-key", containers.SecretResendAPIKey, "Resend API key (optional email sending)", false, false},
}

// serverSettings are the plain settings. A rerun keeps the domain and email (existingServerConfig refuses a
// different one); the others take a new value when given.
var serverSettings = []struct{ flag, help string }{
	{"domain", "base domain; the API answers on api.<domain>, which must resolve to this host"},
	{"email", "email for Let's Encrypt and the first operator account"},
	{"tls", "acme: Let's Encrypt certificates (api.<domain> and get.<domain> must resolve here, ports 80 and 443 open to the internet); internal: the proxy's own CA, for private or LAN installs (default acme)"},
	{"dns-zone-id", "Cloudflare zone ID the server issues its certificates in with DNS-01 (required, with --dns-token-file)"},
	{"public-dns-zone-id", "Cloudflare zone ID of the preview and tunnel names, when it is not the --dns-zone-id zone"},
	{"diagnostics-bucket", "bucket for support diagnostics in an S3-compatible object store (required; with --diagnostics-access-key-file and --diagnostics-secret-key-file)"},
	{"diagnostics-region", "region of that bucket (default us-east-1)"},
	{"diagnostics-endpoint", "https origin of that store (required, no path), such as https://s3.example.com or https://minio.internal:9000"},
	{"mail-from", "sender address for email (with --resend-api-key)"},
}

// serverMode reports whether install should take the server path: --server was given, or the state directory
// already holds a server installation (a rerun or a self-update runs plain `pbh install`).
func serverMode(args []string) bool {
	dir := defaultState
	for i, arg := range args {
		name, value, hasValue := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		switch {
		case name == "server" && (!hasValue || value == "true") && strings.HasPrefix(arg, "-"):
			return true
		case name == "state-dir" && hasValue:
			dir = value
		case name == "state-dir" && i+1 < len(args):
			dir = args[i+1]
		}
	}
	return containers.ServerInstalled(dir)
}

func installServer(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError) // the install help paragraph covers --server
	fs.Bool("server", false, "install the Paperboat server (control plane and its HTTPS proxy) against an existing PostgreSQL")
	for _, name := range []string{"relay", "edge", "both"} { // defined only to refuse them with a reason
		fs.Bool(name, false, "not on a server host: run it on a separate host")
	}
	for _, s := range serverSettings {
		fs.String(s.flag, "", s.help)
	}
	for _, s := range serverSecretInputs {
		// A secret never goes on the command line (ps, and sudo's log of the elevated re-run); only its file does.
		if s.visible {
			fs.String(s.flag, "", s.label)
		}
		fs.String(s.flag+"-file", "", "file holding the "+s.label)
	}
	addSentryFlags(fs)
	addEnvFileFlags(fs)
	addUpgradeFlags(fs)
	dir := fs.String("state-dir", defaultState, "protected installation directory")
	noService := fs.Bool("no-service", false, "write the configuration without starting anything (isolated testing)")
	images := containers.ServerImages{}
	fs.StringVar(&images.Server, "server-image", defaultServerImage, "server container image")
	fs.StringVar(&images.Proxy, "proxy-image", defaultProxyImage, "Caddy container image")
	if done, err := parseFlags(fs, args, out); done {
		return err
	}
	if fs.NArg() != 0 {
		return usage("unexpected install arguments")
	}
	for _, name := range []string{"relay", "edge", "both"} {
		if fs.Lookup(name).Value.String() == "true" {
			return commandError("this host runs the Paperboat server (one systemd service, one state directory, and port 443 with its HTTPS proxy): install --" + name + " on a separate host")
		}
	}
	if err := containers.CheckHost(); err != nil {
		return fmt.Errorf("%w: %w", commandError("unsupported self-host operating system"), err)
	}
	if !*noService && os.Geteuid() != 0 {
		return elevated(ctx, append([]string{"install"}, args...), out)
	}
	if !*noService && *dir != defaultState {
		return commandError("system service requires default state directory")
	}
	if !*noService {
		if err := servicePackageReady(filepath.Join(defaultBinaries, "pbh")); err != nil {
			return err
		}
	}
	if _, err := selfhost.ReadConfig(*dir); err == nil {
		return commandError("this host already runs a relay or edge; install the server on its own host (both need port 443)")
	}
	secrets, err := serverSecretsFromFlags(fs)
	if err != nil {
		return err
	}
	sentry, err := sentryFromFlags(fs)
	if err != nil {
		return err
	}
	envFile, err := envFileFromFlags(fs)
	if err != nil {
		return err
	}
	upgrade, err := upgradeFromFlags(fs)
	if err != nil {
		return err
	}
	previous, existing, err := existingServerConfig(*dir, fs)
	if err != nil {
		return err
	}
	c := serverConfigFromFlags(fs, previous, existing, images)
	if !existing {
		if err := promptServerInputs(*dir, &c, secrets, os.Stdin, out, isTerminal(os.Stdin)); err != nil {
			return err
		}
	}
	return applyServerInstall(ctx, serverInstall{dir: *dir, config: c, previous: previous, existing: existing, secrets: secrets, sentry: sentry, envFile: envFile,
		upgrade: upgrade, schemaSkewOK: fs.Lookup("schema-skew-ok").Value.String() == "true"}, *noService, out)
}

// serverSecretsFromFlags reads every secret given as --NAME-file (--NAME for the one that is no secret; both is refused).
func serverSecretsFromFlags(fs *flag.FlagSet) (map[string]string, error) {
	secrets := map[string]string{}
	for _, s := range serverSecretInputs {
		value, path := "", fs.Lookup(s.flag+"-file").Value.String()
		if plain := fs.Lookup(s.flag); plain != nil {
			value = plain.Value.String()
		}
		if value != "" && path != "" {
			return nil, usage("give --" + s.flag + " or --" + s.flag + "-file, not both")
		}
		if path != "" {
			data, err := readTrustFile(trustFile{label: s.label}, path)
			if err != nil {
				return nil, err
			}
			value = string(data)
		}
		if value = strings.TrimSpace(value); value != "" {
			if strings.ContainsAny(value, "\r\n\x00") {
				return nil, commandError("the " + s.label + " must be a single line")
			}
			secrets[s.file] = value
		}
	}
	return secrets, nil
}

// existingServerConfig loads the installation a rerun upgrades. Its identity (domain, email) is kept: a differing
// flag is refused before anything changes. Other settings and secrets given again replace theirs.
func existingServerConfig(dir string, fs *flag.FlagSet) (containers.ServerConfig, bool, error) {
	c, err := containers.LoadServerConfig(dir)
	if errors.Is(err, os.ErrNotExist) {
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	stored := map[string]string{"domain": c.Domain, "email": c.Email}
	fs.Visit(func(f *flag.Flag) {
		if want, ok := stored[f.Name]; ok && err == nil && strings.ToLower(strings.TrimSuffix(strings.TrimSpace(f.Value.String()), ".")) != want {
			err = commandError(fmt.Sprintf("existing --%s is %s; omit that flag to keep the installation's settings", f.Name, want))
		}
	})
	return c, true, err
}

// serverConfigFromFlags merges the flags over the stored configuration (none on a fresh install). Images always
// come from the flags: their defaults are this pbh release's own, so a rerun after a self-update upgrades.
func serverConfigFromFlags(fs *flag.FlagSet, c containers.ServerConfig, existing bool, images containers.ServerImages) containers.ServerConfig {
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	for name, target := range map[string]*string{"domain": &c.Domain, "email": &c.Email, "tls": &c.TLS, "dns-zone-id": &c.DNSZoneID, "public-dns-zone-id": &c.PublicDNSZoneID, "mail-from": &c.MailFrom, "diagnostics-bucket": &c.DiagnosticsBucket, "diagnostics-region": &c.DiagnosticsRegion, "diagnostics-endpoint": &c.DiagnosticsEndpoint} {
		if given[name] || !existing {
			*target = strings.TrimSpace(fs.Lookup(name).Value.String())
		}
	}
	c.Domain = strings.ToLower(strings.TrimSuffix(c.Domain, "."))
	if c.TLS == "" {
		c.TLS = containers.TLSACME
	}
	if c.DiagnosticsRegion == "" {
		c.DiagnosticsRegion = "us-east-1"
	}
	c.Images = images
	return c
}

// promptServerInputs asks on a terminal for what a fresh install still lacks. Without a terminal it names the flags.
func promptServerInputs(dir string, c *containers.ServerConfig, secrets map[string]string, in io.Reader, out io.Writer, terminal bool) error {
	reader := bufio.NewReader(in)
	var missing []string
	ask := func(label string, hidden bool) string {
		fmt.Fprintf(out, "%s: ", label)
		if hidden {
			if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
				answer, _ := term.ReadPassword(int(f.Fd()))
				fmt.Fprintln(out)
				return strings.TrimSpace(string(answer))
			}
		}
		answer, _ := reader.ReadString('\n')
		return strings.TrimSpace(answer)
	}
	for _, field := range []struct {
		flag, label string
		target      *string
	}{{"domain", "Base domain (the server answers on api.<domain>)", &c.Domain}, {"email", "Email for certificates and the first operator", &c.Email},
		{"diagnostics-bucket", "Object store bucket for support diagnostics", &c.DiagnosticsBucket},
		{"diagnostics-endpoint", "Object store https endpoint, such as https://s3.example.com", &c.DiagnosticsEndpoint},
		{"dns-zone-id", "Cloudflare zone ID for the server's certificates", &c.DNSZoneID}} {
		if *field.target == "" && terminal {
			*field.target = ask(field.label, false)
		}
		if *field.target == "" {
			missing = append(missing, "--"+field.flag)
		}
	}
	c.Domain = strings.ToLower(strings.TrimSuffix(c.Domain, "."))
	for _, s := range serverSecretInputs {
		if stored, _ := containers.ReadServerSecret(dir, s.file); !s.prompt || secrets[s.file] != "" || stored != "" {
			continue // given now, or kept from an install that failed before it served
		}
		if terminal {
			if answer := ask(s.label, !s.visible); answer != "" && !strings.ContainsAny(answer, "\r\n\x00") {
				secrets[s.file] = answer
				continue
			}
		}
		if s.visible {
			missing = append(missing, "--"+s.flag)
		} else {
			missing = append(missing, "--"+s.flag+"-file")
		}
	}
	if len(missing) > 0 {
		return usage("missing " + strings.Join(missing, ", ") + " (pbh install --server asks for them on a terminal)")
	}
	return nil
}

// checkServerSecrets refuses a configuration whose secrets do not add up, before anything is written.
func checkServerSecrets(dir string, c containers.ServerConfig, secrets map[string]string) error {
	have := func(name string) bool {
		if secrets[name] != "" {
			return true
		}
		stored, err := containers.ReadServerSecret(dir, name)
		return err == nil && stored != ""
	}
	for _, s := range serverSecretInputs {
		if s.prompt && !have(s.file) {
			return usage("missing --" + s.flag + "-file")
		}
	}
	if have(containers.SecretStripeAPIKey) != have(containers.SecretStripeWebhook) {
		return usage("Stripe billing needs both --stripe-api-key-file and --stripe-webhook-secret-file")
	}
	if have(containers.SecretResendAPIKey) && c.MailFrom == "" {
		return usage("email sending needs --mail-from with --resend-api-key-file")
	}
	return nil
}

// writeServerSecrets stores the secrets given to this run, each owner-only.
func writeServerSecrets(dir string, secrets map[string]string) error {
	for name, value := range secrets {
		if err := containers.WriteServerSecret(dir, name, value); err != nil {
			return commandError(err.Error())
		}
	}
	return nil
}
