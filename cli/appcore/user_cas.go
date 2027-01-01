package appcore

import (
	"crypto/x509"
	"fmt"
	"os"
	"path/filepath"
)

// androidUserCAs is where Android keeps the CA certificates a person installed, for the Android user this app runs as.
// Go only reads the folder Android used before version 5.
func androidUserCAs() string {
	return fmt.Sprintf("/data/misc/user/%d/cacerts-added", os.Getuid()/100000)
}

// rootsWith is the system's CA certificates and those in dir, so a server with its own CA (`pbh --tls internal`) works once
// that CA is installed in Android's settings, as it does on a computer. nil, Go's own choice, when dir has none.
func rootsWith(dir string) *x509.CertPool {
	entries, _ := os.ReadDir(dir)
	var pool *x509.CertPool
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		installed, err := x509.ParseCertificate(raw) // Android writes DER
		if err != nil || !installed.IsCA {
			continue
		}
		if pool == nil {
			if pool, err = x509.SystemCertPool(); err != nil {
				return nil
			}
		}
		pool.AddCert(installed)
	}
	return pool
}
