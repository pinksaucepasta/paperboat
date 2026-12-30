// Package servercmd is the paperboat-server command line. Each main package runs it with its edition.
package servercmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/app"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/installation"
	"github.com/pinksaucepasta/paperboat/server/internal/mintwithdrawal"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/signin"
	"github.com/pinksaucepasta/paperboat/server/internal/signinlinks"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/shared/logging"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// edition is what this build adds to the core; Main sets it before anything runs.
var edition app.Edition

func Main(e app.Edition) {
	edition = e
	err := run(os.Args, os.Stdout, os.Stderr)
	safego.Hold() // a goroutine's panic being reported ends the process with that panic, not with this exit
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) < 2 {
		printUsage(stdout)
		return nil
	}

	switch args[1] {
	case "version", "--version":
		revision := ""
		if buildinfo.Commit != "unknown" && buildinfo.Commit != "" {
			revision = " (revision " + buildinfo.Commit + ")"
		}
		_, err := fmt.Fprintf(stdout, "paperboat-server %s%s\n", buildinfo.Version, revision)
		return err
	case "serve":
		return runServe(args[2:], stdout, stderr)
	case "migrate":
		return runMigrate(args[2:], stdout, stderr)
	case "db-role-defaults":
		return runDBRoleDefaults(args[2:], stdout, stderr)
	case "schema":
		return runSchema(args[2:], stdout, stderr)
	case "settings":
		return runSettings(args[2:], stdout)
	case "admin":
		return runAdmin(args[2:], stdout, stderr)
	case "maintenance":
		return runMaintenance(args[2:], stdout, stderr)
	case "recovery":
		return runRecovery(args[2:], os.Stdin, stdout)
	case "help", "-h", "--help":
		printUsage(stdout)
		return nil
	default:
		for _, c := range edition.Commands {
			if c.Name == args[1] {
				return c.Run(args[2:], stdout, stderr)
			}
		}
		if args[1] == "enroll-node" { // what an operator of several servers types
			return errors.New("enroll-node: several server machines for one installation are not part of this server (server/ee has them); run Paperboat on one server")
		}
		return fmt.Errorf("unknown command %q", args[1])
	}
}

const adminUsage = "usage: paperboat-server admin mint-key withdraw [flags] | admin operator-setup-token [-config path] | admin link [-email address] [-reset-second-factor] [-config path] | admin machine-code -parts PARTS [-command] [-config path]"

// runAdminWithdrawMintKey takes a mint signing key out of service on every running server (F21-08).
func runAdminWithdrawMintKey(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("admin mint-key withdraw", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "path to JSON config file")
	actorID := fs.String("actor-user-id", "", "administrator user ID")
	keyID := fs.String("key-id", "", "mint signing key ID to withdraw")
	reason := fs.String("reason", "", "why the key is withdrawn")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("admin mint-key withdraw does not accept positional arguments")
	}
	cfg, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	store, err := db.Open(cfg.Database)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := mintwithdrawal.Withdraw(context.Background(), store.Pool(), *keyID, cfg.CLIAuth.MintActiveKeyID, *actorID, *reason); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "mint signing key %s withdrawn; running servers refuse it now\n", strings.TrimSpace(*keyID))
	return err
}

func runAdmin(args []string, stdout, stderr io.Writer) error {
	if len(args) > 0 && args[0] == "machine-code" {
		return runAdminMachineCode(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "link" {
		return runAdminLink(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "operator-setup-token" {
		return runAdminOperatorSetupToken(args[1:], stdout, stderr)
	}
	if len(args) < 2 {
		return errors.New(adminUsage)
	}
	switch args[0] + " " + args[1] {
	case "mint-key withdraw":
		return runAdminWithdrawMintKey(args[2:], stdout, stderr)
	default:
		return errors.New(adminUsage)
	}
}

// runAdminMachineCode prints a code that adds a machine with these parts: pbh asks for one to add the server's own machine, before
// there is an admin. With -command it prints the whole install command for another machine (pbh admin machine).
func runAdminMachineCode(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("admin machine-code", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "path to JSON config file")
	parts := fs.String("parts", "", "the parts the machine runs, separated by commas")
	command := fs.Bool("command", false, "print the install command for another machine")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	store, err := db.Open(cfg.Database)
	if err != nil {
		return err
	}
	defer store.Close()
	machines := &installation.Machines{Store: store, Now: time.Now}
	maker := ""
	if *command {
		maker = installation.CommandLine
	}
	code, _, err := machines.CreateCode(context.Background(), maker, strings.Split(*parts, ","))
	if errors.Is(err, installation.ErrRunsElsewhere) {
		return errors.New("another machine already runs this part; remove it there first")
	}
	if err != nil {
		return err
	}
	if *command {
		code = installation.InstallCommand(cfg.ReleaseBaseURL, code, strings.TrimRight(config.NormalizeIssuer(cfg.HTTP.PublicBaseURL), "/"))
	}
	_, err = fmt.Fprintln(stdout, code)
	return err
}

// runAdminLink prints a one-time link into the admin panel (`pbh admin link`): for the first admin while there is none,
// otherwise a sign-in for an admin who is locked out. Whoever can run this has the server's machine, so it asks nothing.
func runAdminLink(args []string, stdout, stderr io.Writer) error {
	if edition.Parts != nil {
		if len(args) != 0 {
			return errors.New("this server's admins are not accounts of its own; admin link takes no option here")
		}
		used, err := setupTokenUsed()
		if err != nil {
			return err
		}
		if used {
			_, err = fmt.Fprintln(stdout, "There is an admin already, so the first admin's link no longer works. Sign in to the admin panel with that account.")
			return err
		}
		return runAdminOperatorSetupToken(nil, stdout, stderr)
	}
	fs := flag.NewFlagSet("admin link", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "path to JSON config file")
	email := fs.String("email", "", "the admin's address; PAPERBOAT_OPERATOR_EMAIL when left out")
	reset := fs.Bool("reset-second-factor", false, "also remove the admin's second factor; they set up a new one")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(adminUsage)
	}
	cfg, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	if err = cfg.Validate(); err != nil {
		return err
	}
	address := cmp.Or(strings.TrimSpace(*email), cfg.OperatorBootstrapEmail)
	if address == "" || cfg.HTTP.AdminOrigin == "" {
		return errors.New("name the admin with -email (or set PAPERBOAT_OPERATOR_EMAIL), and set PAPERBOAT_ADMIN_ORIGIN or PAPERBOAT_DOMAIN")
	}
	store, err := db.Open(cfg.Database)
	if err != nil {
		return err
	}
	defer store.Close()
	var link string
	var made signinlinks.Link
	err = store.InTx(context.Background(), func(ctx context.Context, tx *db.Tx) error {
		var err error
		if link, made, err = signin.AdminLinkTx(ctx, tx, cfg.HTTP.AdminOrigin, address, *reset); err != nil {
			return err
		}
		return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorType: audit.ActorSystem, EventType: "sign_in.admin_link_created", ResourceType: "sign_in", ResourceID: made.Kind})
	})
	if errors.Is(err, signin.ErrNotFound) {
		return fmt.Errorf("no admin has the address %s; name one with -email", address)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "%s\nIt works once, for one hour, from any address. Give it to nobody else.\n", link)
	return err
}

// setupTokenUsed reports whether the first operator is there: their setup uses the token up for good.
func setupTokenUsed() (used bool, err error) {
	cfg, err := loadConfig("")
	if err != nil {
		return false, err
	}
	store, err := db.Open(cfg.Database)
	if err != nil {
		return false, err
	}
	defer store.Close()
	err = store.Pool().QueryRow(context.Background(), `SELECT EXISTS(SELECT 1 FROM paperboat.operator_bootstrap)`).Scan(&used)
	return used, err
}

// runAdminOperatorSetupToken prints the link that makes the first operator.
func runAdminOperatorSetupToken(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("admin operator-setup-token", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "path to JSON config file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	if cfg.OperatorBootstrapEmail == "" || cfg.Secrets.EncryptionKey == "" {
		return errors.New("PAPERBOAT_OPERATOR_EMAIL and PAPERBOAT_ENCRYPTION_KEY must be set as they are for the running server")
	}
	if cfg.HTTP.AdminOrigin == "" {
		return errors.New("set PAPERBOAT_ADMIN_ORIGIN or PAPERBOAT_DOMAIN, so that the link leads to the admin panel")
	}
	link, err := (&operatorauth.Service{BootstrapEmail: cfg.OperatorBootstrapEmail, SecretKey: cfg.Secrets.EncryptionKey}).SetupLink(cfg.HTTP.AdminOrigin)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "%s\nIt makes the first admin, and works until there is one. Give it to nobody else.\n", link)
	return err
}

func runMigrate(args []string, stdout, stderr io.Writer) error {
	run := func(ctx context.Context, store *db.DB) error {
		if err := db.Migrate(ctx, store); err != nil {
			return err
		}
		return db.SealPlainRows(ctx, store)
	}
	if len(args) > 0 && args[0] == "--pre-deploy" { // the canary and rollout phase: post-deployment migrations wait for the promote
		run, args = db.MigratePreDeploy, args[1:]
	}
	cfg, err := loadCommandConfig(args, stderr)
	if err != nil {
		return err
	}
	store, err := db.Open(cfg.Database)
	if err != nil {
		return err
	}
	defer store.Close()
	store.SetEncryptionKey(cfg.Secrets.EncryptionKey)
	if err := run(context.Background(), store); err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, "database migrations applied")
	return err
}

// runSchema validates the whole configuration as serve and migrate do, then prints, as JSON, the database's schema
// version, the newest one this binary knows and its post-deployment migrations. It changes nothing: pbh runs it with a
// candidate image and its settings before an upgrade touches anything, and with the serving image to tell whether a
// rollback would put a server onto a post-deployment migration it predates (refused without a passing schema-skew
// check: pbh's rule, helper/cmd/pbh/server_upgrade.go).
func runSchema(args []string, stdout, stderr io.Writer) error {
	cfg, err := loadCommandConfig(args, stderr)
	if err != nil {
		return err
	}
	image, postDeploy, err := db.ImageSchema()
	if err != nil {
		return err
	}
	store, err := db.Open(cfg.Database)
	if err != nil {
		return err
	}
	defer store.Close()
	database, err := db.DatabaseSchemaVersion(context.Background(), store)
	if err != nil {
		return fmt.Errorf("read the database schema version: %w", err)
	}
	return json.NewEncoder(stdout).Encode(struct {
		Database   int64   `json:"database"`
		Image      int64   `json:"image"`
		PostDeploy []int64 `json:"post_deploy"`
	}{database, image, append([]int64{}, postDeploy...)})
}

// runSettings prints, as JSON, the names this build reads and which of them are secret. pbh asks the image before it changes
// anything, so it needs no list of its own and refuses a name this server does not know. It reads no configuration.
func runSettings(args []string, stdout io.Writer) error {
	if len(args) != 0 {
		return errors.New("settings does not accept arguments")
	}
	var extension config.Extension
	if edition.Settings != nil {
		extension = edition.Settings()
	}
	names, err := config.Names(extension)
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(names)
}

// runDBRoleDefaults stores the session settings as defaults of the connecting role. Run it once as the application
// role before a deployment sets database.startup_params to false; it needs no migrations.
func runDBRoleDefaults(args []string, stdout, stderr io.Writer) error {
	cfg, err := loadCommandConfig(args, stderr)
	if err != nil {
		return err
	}
	store, err := db.Open(cfg.Database)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.SetRoleDefaults(context.Background(), cfg.Database); err != nil {
		return fmt.Errorf("set database role defaults: %w", err)
	}
	_, err = fmt.Fprintln(stdout, "database role defaults set for the connecting role: search_path, jit, statement_timeout, lock_timeout, idle_in_transaction_session_timeout")
	return err
}

func loadConfig(path string) (config.Config, error) {
	opts := config.LoadOptions{Environment: os.Getenv("PAPERBOAT_ENV"), FilePath: path, LookupEnv: os.LookupEnv, ReadFile: os.ReadFile}
	if edition.Settings != nil {
		opts.Extension = edition.Settings()
	}
	return config.Load(context.Background(), opts)
}

func loadCommandConfig(args []string, stderr io.Writer) (config.Config, error) {
	fs := flag.NewFlagSet("command", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "path to JSON config file")
	if err := fs.Parse(args); err != nil {
		return config.Config{}, err
	}
	cfg, err := loadConfig(*configPath)
	if err != nil {
		return config.Config{}, err
	}
	if err := cfg.Validate(); err != nil {
		return config.Config{}, err
	}
	return cfg, nil
}

func runServe(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "path to JSON config file")
	dumpConfig := fs.Bool("dump-config", false, "print redacted config and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	if *dumpConfig {
		_, err := fmt.Fprintln(stdout, cfg.RedactedJSON())
		return err
	}
	if edition.CheckServe != nil {
		if err := edition.CheckServe(cfg); err != nil {
			return err
		}
	}

	// Error records become Sentry events through the log bridge; the reporter is attached once app.New built it.
	logBridge := logging.New(nil, logging.Options{Classify: []reporting.NodeClassifier{supportreport.ClassifyLogError}})
	defer logging.Install(logBridge)()
	defer logBridge.Close()
	handler := logging.Wrap(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))
	logger := slog.New(handler)
	slog.SetDefault(logger)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	server, err := app.StartInMaintenance(ctx, cfg, logger, func() (*app.App, error) {
		return app.New(app.Options{Config: cfg, Edition: edition, Logger: logger})
	})
	if err != nil {
		return err
	}
	logBridge.Attach(server.LogSink())
	err = server.Run(ctx)
	if errors.Is(err, app.ErrRestart) {
		return startAgain()
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// startAgain replaces this process with a new one of the same program, arguments and environment, so whatever watches it
// (a container, pbh, systemd) sees one server that goes on running.
func startAgain() error {
	self, err := os.Executable()
	if err == nil {
		err = syscall.Exec(self, os.Args, os.Environ())
	}
	return fmt.Errorf("the server's keys changed and it could not start again by itself; start it: %w", err)
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `paperboat-server controls the Paperboat backend.

Usage:
  paperboat-server serve [-config path] [-dump-config]
  paperboat-server migrate [--pre-deploy] [-config path]
  paperboat-server db-role-defaults [-config path]
  paperboat-server schema [-config path]
  paperboat-server settings
  paperboat-server admin mint-key withdraw [flags]
  paperboat-server admin operator-setup-token [-config path]
  paperboat-server admin link [-email address] [-reset-second-factor] [-config path]
  paperboat-server admin machine-code -parts PARTS [-command] [-config path]
  paperboat-server maintenance on|off|status [-text TEXT] [-until TIME] [-config path]
  paperboat-server recovery save|show
`)
	for _, c := range edition.Commands {
		fmt.Fprintf(w, "  paperboat-server %s\n", c.Usage)
	}
}
