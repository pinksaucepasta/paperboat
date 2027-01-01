// Package installation is the server's side of the machines that run parts of a self-hosted installation: the
// codes that add them, their certificates, the settings of their pages and the recovery of a lost one.
package installation

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/shared/certrenewal"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// CertificateIssuer is tunnelcert.ACMEIssuer.
type CertificateIssuer interface {
	IssueDNS01CSR(ctx context.Context, domain tunnelcert.Domain, names []string, csr []byte) (tunnelcert.CertificateBundle, error)
}

// Certificates orders one certificate for the HTTPS proxy of each machine, for exactly the names of the parts it runs. pbh makes
// the private key on the machine and sends a signing request; the server proves the names over DNS, which needs no open port and
// works for a private address, and renews with the same request. Run by the worker leader.
type Certificates struct {
	Store    *db.DB
	Machines *Machines
	Names    Names
	Issuer   CertificateIssuer
	Renewals *certrenewal.Schedule
}

// Names are the public names of the parts that have one.
type Names map[installation.Part]string

// Of are the names of a machine that runs parts, sorted.
func (n Names) Of(parts []string) []string {
	names := []string{}
	for _, part := range parts {
		if name := n[installation.Part(part)]; name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// orderAgain is the shortest time between two orders for one machine: a certificate authority limits how many a week it issues for
// the same names, and a machine that keeps losing its key must not use them up.
const orderAgain = time.Hour

// CertificateRequest carries the signing request (PEM), or nothing to only ask for the names.
type CertificateRequest struct {
	Request string `json:"request,omitempty"`
}

// Certificate is what a machine's proxy serves. CertificatePEM is empty until the certificate for this request is there.
type Certificate struct {
	Names          []string   `json:"names"`
	CertificatePEM string     `json:"certificate_pem,omitempty"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
}

// ErrCertificateNames is a signing request for other names than the machine's.
var ErrCertificateNames = errors.New("the signing request is not for this machine's names")

// Certificate takes the signing request of the machine that sent r and answers with its certificate.
func (c *Certificates) Certificate(ctx context.Context, r *http.Request, body []byte) (Certificate, error) {
	id, parts, err := c.Machines.Signer(ctx, r, body)
	if err != nil {
		return Certificate{}, err
	}
	out := Certificate{Names: c.Names.Of(parts)}
	var in CertificateRequest
	if json.Unmarshal(body, &in) != nil {
		return Certificate{}, ErrMachine
	}
	if in.Request == "" || len(out.Names) == 0 {
		return out, nil
	}
	request, err := signingRequest(in.Request, out.Names)
	if err != nil {
		return Certificate{}, err
	}
	// Other names are ordered at once; a new key for the same names waits for orderAgain and for the pause after a failed order.
	var issued []byte
	err = c.Store.Pool().QueryRow(ctx, `INSERT INTO paperboat.installation_certificates AS c (machine_id,request,names,next_attempt_at) VALUES($1,$2,$3,$4)
 ON CONFLICT (machine_id) DO UPDATE SET request=excluded.request,names=excluded.names,
  attempts=CASE WHEN c.names=excluded.names THEN c.attempts ELSE 0 END,
  next_attempt_at=CASE WHEN c.names=excluded.names THEN c.next_attempt_at ELSE excluded.next_attempt_at END RETURNING issued_request,certificate_pem,not_after`, id, request, out.Names, c.Machines.Now().UTC()).Scan(&issued, &out.CertificatePEM, &out.ExpiresAt)
	if err != nil {
		return Certificate{}, err
	}
	if !bytes.Equal(issued, request) { // that one belongs to a key the machine no longer uses
		out.CertificatePEM, out.ExpiresAt = "", nil
	}
	return out, nil
}

// signingRequest is the DER of a request signed by a P-256 key for exactly names.
func signingRequest(text string, names []string) ([]byte, error) {
	block, rest := pem.Decode([]byte(text))
	if block == nil || block.Type != "CERTIFICATE REQUEST" || len(bytes.TrimSpace(rest)) > 0 || len(block.Bytes) > 8192 {
		return nil, ErrMachine
	}
	request, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil || request.CheckSignature() != nil {
		return nil, ErrMachine
	}
	if key, ok := request.PublicKey.(*ecdsa.PublicKey); !ok || key.Curve != elliptic.P256() {
		return nil, ErrMachine
	}
	asked := slices.Sorted(slices.Values(request.DNSNames))
	if !slices.Equal(asked, names) || len(request.IPAddresses)+len(request.EmailAddresses)+len(request.URIs) > 0 || request.Subject.CommonName != "" {
		return nil, ErrCertificateNames
	}
	return block.Bytes, nil
}

type dueCertificate struct {
	machine         string
	parts, names    []string
	request, issued []byte
	certificate     string
	attempts        int
}

// Sync orders every certificate that is missing or due for renewal. One machine's failure does not stop the others.
func (c *Certificates) Sync(ctx context.Context) error {
	rows, err := c.Store.Pool().Query(ctx, `SELECT c.machine_id,m.parts,c.names,c.request,c.issued_request,c.certificate_pem,c.attempts FROM paperboat.installation_certificates c
 JOIN paperboat.installation_machines m USING (machine_id) WHERE c.next_attempt_at<=$1 ORDER BY c.next_attempt_at,c.machine_id`, c.Machines.Now().UTC())
	if err != nil {
		return err
	}
	due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (d dueCertificate, err error) {
		return d, row.Scan(&d.machine, &d.parts, &d.names, &d.request, &d.issued, &d.certificate, &d.attempts)
	})
	if err != nil {
		return err
	}
	var failed []error
	for _, d := range due {
		if err := c.order(ctx, d); err != nil {
			failed = append(failed, fmt.Errorf("certificate of %s: %w", d.machine, err))
		}
	}
	return errors.Join(failed...)
}

func (c *Certificates) order(ctx context.Context, d dueCertificate) error {
	now := c.Machines.Now().UTC()
	names := c.Names.Of(d.parts)
	if len(names) == 0 || !slices.Equal(d.names, names) {
		return nil // its parts changed: pbh sends a request for the new names
	}
	served, _ := certrenewal.Leaf([]byte(d.certificate))
	if served != nil && bytes.Equal(d.issued, d.request) && now.Before(c.Renewals.Plan(ctx, served, now).RenewAt) {
		return nil
	}
	bundle, err := c.Issuer.IssueDNS01CSR(ctx, tunnelcert.Domain{ID: "installation_" + d.machine, AccountID: tunnelcert.PlatformAccountID,
		TargetKind: tunnelcert.TargetPlatformWildcard, Hostname: "*." + names[0], Generation: 1, // each name is proven under itself
		Strategy: tunnelcert.StrategyPlatformDNS01, Replaces: served}, names, d.request)
	if len(bundle.CertificatePEM) == 0 {
		if err == nil {
			err = tunnelcert.ErrCertificateInvalid
		}
		_, storeErr := c.Store.Pool().Exec(ctx, `UPDATE paperboat.installation_certificates SET attempts=$2,next_attempt_at=$3 WHERE machine_id=$1 AND names=$4`,
			d.machine, d.attempts+1, now.Add(certrenewal.RetryDelay(d.attempts+1)), names)
		return errors.Join(err, storeErr)
	}
	// An error beside a certificate is a challenge record that was not removed; the sweep retries it.
	_, storeErr := c.Store.Pool().Exec(ctx, `UPDATE paperboat.installation_certificates SET certificate_pem=$2,issued_request=$3,not_after=$4,attempts=0,
 next_attempt_at=CASE WHEN names=$6 THEN $5 ELSE next_attempt_at END WHERE machine_id=$1`,
		d.machine, string(bundle.CertificatePEM), d.request, bundle.NotAfter.UTC(), now.Add(orderAgain), names)
	return errors.Join(err, storeErr)
}
