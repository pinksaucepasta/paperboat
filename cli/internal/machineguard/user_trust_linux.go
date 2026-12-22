package machineguard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// Only root can change a container's certificate list. A guard without root writes its own list instead, the system's
// plus its local CA, and paperboatd names it to every process it starts (terminals, pb exec: CABundleEnvironment), so
// https to machine names works there. A list that already holds the CA (put there by root in the image) is left alone.

var systemTrustBundles = []string{linuxSystemTrustBundle, "/etc/pki/tls/certs/ca-bundle.crt", "/etc/ssl/ca-bundle.pem", "/etc/ssl/cert.pem"}

// caBundleVariables are read by OpenSSL and Go, curl and Python requests, git, and Node (which adds to its own list).
var caBundleVariables = []string{"SSL_CERT_FILE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO", "NODE_EXTRA_CA_CERTS"}

func caBundlePath() string { return filepath.Join(stateDir(), "ca-certificates.crt") }

// writeCABundle writes the system's list plus root. Without a system list it writes none: a list of the local CA alone
// would end every other https connection of the programs that use it.
func writeCABundle(root []byte) error {
	for _, source := range systemTrustBundles {
		system, err := os.ReadFile(source)
		if err != nil || len(system) == 0 {
			continue
		}
		if err := protectedDirectory(stateDir(), 0o700); err != nil {
			return err
		}
		return atomicfile.Write(caBundlePath(), slices.Concat(system, []byte("\n"), root), atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1})
	}
	return errors.New("this container has no list of certificate authorities; install ca-certificates in the image")
}

// CABundleEnvironment is what a user-mode paperboatd adds to its children's environment, nil elsewhere and while there is
// no list. A variable the deployment set itself wins.
func CABundleEnvironment() []string {
	if !usermode.Enabled() {
		return nil
	}
	if _, err := os.Stat(caBundlePath()); err != nil {
		if writeCABundle(nil) != nil { // the children start before the guard has its CA, which it then adds
			return nil
		}
	}
	var environment []string
	for _, name := range caBundleVariables {
		value := os.Getenv(name)
		if value == "" {
			value = caBundlePath()
		}
		environment = append(environment, name+"="+value)
	}
	return environment
}

// installUserModeTrust is installLocalTrust without root.
func installUserModeTrust(ctx context.Context, certificatePEM []byte) error {
	certificate, err := parseLocalTrustRoot(certificatePEM)
	if err != nil {
		return err
	}
	for _, source := range systemTrustBundles {
		if linuxTrustBundleContains(source, certificate.Raw) {
			return nil
		}
	}
	if err := writeCABundle(certificatePEM); err != nil {
		return trustPending(ctx, err)
	}
	return trustPending(ctx, errors.New("only root can add the certificate to this container's list"))
}

// userModeCABundle is RuntimeStatus.CABundle.
func userModeCABundle() string {
	if usermode.Enabled() {
		if _, err := os.Stat(caBundlePath()); err == nil {
			return caBundlePath()
		}
	}
	return ""
}
