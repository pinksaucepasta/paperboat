// Package servercmd is the paperboat-server command line. Each main package runs it with its edition.
package servercmd

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/app"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/mintwithdrawal"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/teaminbox"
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
	case "enroll-node":
		return runEnrollNode(args[2:], stdout, stderr)
	case "help", "-h", "--help":
		printUsage(stdout)
		return nil
	default:
		return fmt.Errorf("unknown command %q", args[1])
	}
}

const adminUsage = "usage: paperboat-server admin usage-key provision [flags] | admin mint-key withdraw [flags] | admin operator-setup-token [-config path]"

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
	if len(args) > 0 && args[0] == "operator-setup-token" {
		return runAdminOperatorSetupToken(args[1:], stdout, stderr)
	}
	if len(args) < 2 {
		return errors.New(adminUsage)
	}
	switch args[0] + " " + args[1] {
	case "usage-key provision":
		return runAdminProvisionUsageKey(args[2:], stdout, stderr)
	case "mint-key withdraw":
		return runAdminWithdrawMintKey(args[2:], stdout, stderr)
	default:
		return errors.New(adminUsage)
	}
}

// runAdminOperatorSetupToken prints what the first operator enters on the admin panel's sign-in page.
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
	token, err := (&operatorauth.Service{BootstrapEmail: cfg.OperatorBootstrapEmail, SecretKey: cfg.Secrets.EncryptionKey}).SetupToken()
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, token)
	return err
}

func runAdminProvisionUsageKey(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("admin usage-key provision", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "path to JSON config file")
	actorID := fs.String("actor-user-id", "", "administrator user ID")
	idempotencyKey := fs.String("idempotency-key", "", "unique operation key")
	keyID := fs.String("key-id", "", "usage signing key ID")
	nodeID := fs.String("edge-node-id", "", "edge node ID")
	publicKeyValue := fs.String("public-key", "", "base64url Ed25519 public key")
	notBeforeValue := fs.String("not-before", "", "RFC3339 validity start")
	expiresAtValue := fs.String("expires-at", "", "RFC3339 validity end")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("admin usage-key provision does not accept positional arguments")
	}
	publicKey, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(*publicKeyValue))
	if err != nil {
		return errors.New("public-key must be unpadded base64url")
	}
	notBefore, err := time.Parse(time.RFC3339, strings.TrimSpace(*notBeforeValue))
	if err != nil {
		return errors.New("not-before must be RFC3339")
	}
	expiresAt, err := time.Parse(time.RFC3339, strings.TrimSpace(*expiresAtValue))
	if err != nil {
		return errors.New("expires-at must be RFC3339")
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
	service := controlplane.NewEdgeService(store, cfg.Secrets.EdgeControlCredential)
	service.SetAuditWriter(audit.NewWriter(store))
	if err := service.ProvisionUsageKey(context.Background(), strings.TrimSpace(*actorID), strings.TrimSpace(*idempotencyKey), strings.TrimSpace(*keyID), strings.TrimSpace(*nodeID), publicKey, notBefore.UTC(), expiresAt.UTC()); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "usage verification key %s provisioned for %s\n", strings.TrimSpace(*keyID), strings.TrimSpace(*nodeID))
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

	var receiptSender teaminbox.ReceiptSender
	if cfg.Notifications.ReceiptEmailEndpoint != "" {
		receiptSender, err = teaminbox.NewHTTPReceiptSender(cfg.Notifications.ReceiptEmailEndpoint, cfg.Secrets.ReceiptEmailToken, cfg.Notifications.ReceiptEmailFrom, &http.Client{Timeout: cfg.HTTP.RequestTimeout})
		if err != nil {
			return fmt.Errorf("configure receipt email delivery: %w", err)
		}
	}
	server, err := app.New(app.Options{
		Config:             cfg,
		Edition:            edition,
		Logger:             logger,
		ReceiptEmailSender: receiptSender,
	})
	if err != nil {
		return err
	}
	logBridge.Attach(server.LogSink())
	if err := server.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `paperboat-server controls the Paperboat backend.

Usage:
  paperboat-server serve [-config path] [-dump-config]
  paperboat-server migrate [--pre-deploy] [-config path]
  paperboat-server db-role-defaults [-config path]
  paperboat-server schema [-config path]
  paperboat-server settings
  paperboat-server admin usage-key provision [flags]
  paperboat-server admin operator-setup-token [-config path]
  paperboat-server enroll-node -region R -instance slot-NN -host H -config-out PATH
`)
}
