package api

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/url"
)

// UnreachableReason says in words why a request never got an answer, "" for an error that is an answer or none of the network's.
func UnreachableReason(err error) string {
	var request *url.Error
	if !errors.As(err, &request) {
		return ""
	}
	server := "the Paperboat server"
	if address, parseErr := url.Parse(request.URL); parseErr == nil && address.Hostname() != "" {
		server = address.Hostname()
	}
	var certificate *tls.CertificateVerificationError
	var name *net.DNSError
	var network net.Error
	switch {
	case UntrustedCertificate(err):
		return "this computer does not trust the certificate of " + server + ". A minimal container has no list of trusted authorities: install the package ca-certificates there. " +
			"If your network inspects HTTPS or the server has its own authority, add that CA certificate to this computer's trusted ones. Then run the command again"
	case errors.As(err, &certificate):
		return "the certificate of " + server + " is not valid here (" + certificate.Err.Error() + "). Check this computer's clock, then run the command again"
	case errors.As(err, &name):
		return "the name " + server + " was not found. Check this computer's DNS and network, then run the command again"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		return server + " did not answer in time. Check this computer's network, then run the command again"
	}
	return "no connection to " + server + " (" + request.Err.Error() + "). Check this computer's network, then run the command again"
}

// UntrustedCertificate reports whether the server's certificate comes from an authority this computer does not know.
func UntrustedCertificate(err error) bool {
	var unknown x509.UnknownAuthorityError
	var roots x509.SystemRootsError
	return errors.As(err, &unknown) || errors.As(err, &roots)
}
