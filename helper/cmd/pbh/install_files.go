package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/helper/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// The service runs with ProtectHome=true, so operator files under /home cannot
// be read by pbh serve, and the edge container runs as root without
// CAP_DAC_OVERRIDE, so the source owner's mode cannot be relied on either.
// Install therefore copies every operator trust file into the protected state
// directory, owned by root and owner-only, and configures the copies.
type trustFile struct {
	kind        string // file name prefix in the state directory
	label       string // operator-facing name used in errors
	certificate bool   // source must contain a PEM certificate
}

var (
	controlCAFile = trustFile{kind: "control-ca", label: "control-plane CA certificate", certificate: true}
	// mainCAFile is the same certificate as a main machine keeps it: it outlives its node.
	mainCAFile = trustFile{kind: "main-ca", label: "control-plane CA certificate", certificate: true}
)

const maxTrustFileBytes = 1 << 20

// readTrustFile returns the bounded contents of an operator file. Every error
// names the file so the operator can fix that path and rerun.
func readTrustFile(file trustFile, src string) ([]byte, error) {
	f, err := os.Open(src)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", commandError(fmt.Sprintf("cannot read %s %q; check the path exists and is readable by root", file.label, src)), err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", commandError(fmt.Sprintf("cannot check %s %q; check the path", file.label, src)), err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxTrustFileBytes {
		return nil, commandError(fmt.Sprintf("%s %q must be a regular file of at most 1 MiB", file.label, src))
	}
	data, err := io.ReadAll(io.LimitReader(f, maxTrustFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", commandError(fmt.Sprintf("cannot read %s %q", file.label, src)), err)
	}
	if len(data) > maxTrustFileBytes {
		return nil, commandError(fmt.Sprintf("%s %q must be a regular file of at most 1 MiB", file.label, src))
	}
	if file.certificate && !x509.NewCertPool().AppendCertsFromPEM(data) {
		return nil, commandError(fmt.Sprintf("%s %q does not contain a PEM certificate", file.label, src))
	}
	return data, nil
}

// stagedTrustPath names the state-directory copy by content. A repeated install
// reuses the same copy, and a rollback keeps the previous copy in place.
func stagedTrustPath(dir string, file trustFile, data []byte) string {
	sum := sha256.Sum256(data)
	return filepath.Join(dir, fmt.Sprintf("%s-%x.pem", file.kind, sum[:8]))
}

// stageTrustFile copies src into the existing state directory dir and returns
// the copy's path.
func stageTrustFile(dir string, file trustFile, src string) (string, error) {
	data, err := readTrustFile(file, src)
	if err != nil {
		return "", err
	}
	path := stagedTrustPath(dir, file, data)
	if current, err := os.ReadFile(path); err == nil && bytes.Equal(current, data) {
		return path, nil
	}
	// os.CreateTemp makes the file owner-only; rename publishes it whole.
	tmp, err := os.CreateTemp(dir, "."+file.kind+"-*.tmp")
	if err != nil {
		return "", fmt.Errorf("%w: %w", commandError(fmt.Sprintf("cannot store %s in state directory %q; check free disk space and folder permissions", file.label, dir)), err)
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return "", fmt.Errorf("%w: %w", commandError(fmt.Sprintf("cannot store %s as %q; check free disk space, then run the command again", file.label, path)), err)
	}
	return path, nil
}

// matchStoredTrustFile accepts a repeated flag only when it names the content
// already staged for this installation.
func matchStoredTrustFile(dir string, file trustFile, flagName, src, stored string) error {
	data, err := readTrustFile(file, src)
	if err != nil {
		return err
	}
	if stored == "" || stagedTrustPath(dir, file, data) != stored {
		return commandError(fmt.Sprintf("existing --%s differs; omit that flag to preserve installation settings", flagName))
	}
	return nil
}

// stageInstallFiles copies the trust files given to a fresh install into the
// state directory and points the configuration at the copies.
func stageInstallFiles(dir string, src flagSource, c selfhost.Config) (selfhost.Config, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return c, err
	}
	var err error
	if ca := src.flagValue("control-ca"); ca != "" {
		if c.ControlCA, err = stageTrustFile(dir, controlCAFile, ca); err != nil {
			return c, err
		}
	}
	return c, nil
}

// discardFreshInstall removes what a first install wrote before its runtime
// started: identity and configuration, the image selection and the staged trust
// copies. Nothing can have been claimed yet, because claim codes are only issued
// after a successful install. Unrelated files are kept, and the directory is
// removed only when it is left empty.
func discardFreshInstall(dir string) error {
	var errs []error
	remove := func(path string) {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	for _, name := range []string{"selfhost.json", "images.json", "tls.crt", "tls.key", ".selfhost.lock", reporting.FloodStateFile, installationFile} {
		remove(filepath.Join(dir, name))
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	for _, entry := range entries {
		if name := entry.Name(); strings.HasPrefix(name, controlCAFile.kind+"-") && strings.HasSuffix(name, ".pem") {
			remove(filepath.Join(dir, name))
		}
	}
	if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTEMPTY) {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
