package control

import (
	"crypto/tls"
	"time"
)

const MaxProcessCarrierServerCertificateLifetime = 7 * 24 * time.Hour

type ProcessCarrierServerTrust struct {
	Certificate         tls.Certificate
	SPKISHA256          string
	CertificateChainPEM string
}
