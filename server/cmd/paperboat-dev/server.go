package main

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/app"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/devstack"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/shared/logging"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// runServer is the core server with one difference to paperboat-server serve: without a key of a DNS company, the development
// authority issues the certificates. `up` starts it with its settings in the environment.
func runServer(ctx context.Context) error {
	cfg, err := config.Load(ctx, config.LoadOptions{Environment: os.Getenv("PAPERBOAT_ENV"), LookupEnv: os.LookupEnv, ReadFile: os.ReadFile})
	if err != nil {
		return err
	}
	if cfg.Environment == config.EnvironmentProduction {
		return errors.New("paperboat-dev is refused in production")
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	store, err := db.Open(cfg.Database)
	if err != nil {
		return err
	}
	defer store.Close()
	store.SetEncryptionKey(cfg.Secrets.EncryptionKey)
	if err := db.Migrate(ctx, store); err != nil {
		return fmt.Errorf("migrate the database: %w", err)
	}
	// As paperboat-server: error records also go to the error tracker.
	logBridge := logging.New(nil, logging.Options{Classify: []reporting.NodeClassifier{supportreport.ClassifyLogError}})
	defer logging.Install(logBridge)()
	defer logBridge.Close()
	options := app.Options{Config: cfg, Logger: slog.New(logging.Wrap(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel})))}
	slog.SetDefault(options.Logger)
	certificates := os.Getenv(certificatesEnv)
	if cfg.UsesDNS() {
		go func() { defer safego.Report(); keepPublicCertificate(ctx, store, cfg, certificates) }()
	} else {
		ca, err := devstack.OpenCA(certificates, cfg.Domain)
		if err != nil {
			return err
		}
		if err := reachOwnNames(cfg.Domain, filepath.Join(certificates, "ca.pem")); err != nil {
			return err
		}
		options.CertificateRuntime, err = devstack.CertificateRuntime(store, cfg, ca, tunnelcert.MemoryCAA{Result: tunnelcert.CAAResult{State: "not_applicable"}},
			tunnelcert.DerivedReferenceSource(cfg.Secrets.CertificateReferences))
		if err != nil {
			return err
		}
	}
	server, err := app.New(options)
	if err != nil {
		return err
	}
	logBridge.Attach(server.LogSink())
	if err := server.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err // also app.ErrRestart: `up` starts it again
	}
	return nil
}

// renewBefore is how long before its end a public certificate is ordered again.
const renewBefore = 30 * 24 * time.Hour

// keepPublicCertificate orders the certificate of the server's own names from the public issuer, with
// the production issuer and DNS records, and keeps it in directory over restarts: the issuer gives only a few a week.
func keepPublicCertificate(ctx context.Context, store *db.DB, cfg config.Config, directory string) {
	names := []string{"api." + cfg.Domain, "app." + cfg.Domain, "admin." + cfg.Domain, "s3." + cfg.Domain, "errors." + cfg.Domain}
	for {
		wait := 12 * time.Hour
		if !covers(filepath.Join(directory, publicCertificate), names, time.Now().Add(renewBefore)) {
			if err := orderPublicCertificate(ctx, store, cfg, directory, names); err != nil && ctx.Err() == nil {
				wait = 15 * time.Minute
				fmt.Fprintf(os.Stderr, "no certificate for %v yet, trying again in %s: %v\n", names, wait, err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func orderPublicCertificate(ctx context.Context, store *db.DB, cfg config.Config, directory string, names []string) error {
	records, err := app.NewDNSRecords(store, cfg)
	if err != nil {
		return err
	}
	settings := app.ACMEIssuerConfig(cfg, tunnelcert.DerivedReferenceSource(cfg.Secrets.CertificateReferences))
	settings.DNS = records
	issuer, err := tunnelcert.NewACMEIssuer(settings)
	if err != nil {
		return err
	}
	bundle, err := issuer.IssueDNS01Names(ctx, tunnelcert.Domain{ID: "development", AccountID: tunnelcert.PlatformAccountID,
		TargetKind: tunnelcert.TargetPlatformWildcard, Hostname: "*." + names[0], Generation: 1, Strategy: tunnelcert.StrategyPlatformDNS01}, names)
	if err != nil {
		return err
	}
	// One file, so the proxy never reads the certificate of one order with the key of another.
	file := filepath.Join(directory, publicCertificate)
	if err := os.WriteFile(file+".new", slices.Concat(bundle.PrivateKeyPEM, bundle.CertificatePEM), 0o600); err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}

// covers reports whether the certificate in file is for all names and still good at a time.
func covers(file string, names []string, at time.Time) bool {
	raw, err := os.ReadFile(file)
	if err != nil {
		return false
	}
	for block, rest := pem.Decode(raw); block != nil; block, rest = pem.Decode(rest) {
		if block.Type != "CERTIFICATE" {
			continue
		}
		leaf, err := x509.ParseCertificate(block.Bytes)
		return err == nil && at.Before(leaf.NotAfter) && !slices.ContainsFunc(names, func(name string) bool { return leaf.VerifyHostname(name) != nil })
	}
	return false
}
