// Package report is the health side of pbh on a machine of a self-hosted installation: it tells the server once a minute
// how the machine is, and on the watcher's machine says by mail when the server stops answering.
package report

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
	"github.com/pinksaucepasta/paperboat/shared/nodemetrics"
)

const (
	every          = time.Minute     // looks at the machine
	unchangedEvery = 5 * time.Minute // reports a machine nothing changed on; the server waits SilentReport for it
	volumesEvery   = 15 * time.Minute
	usageStep      = 10 // points of percent that are a change
	requestTimeout = 20 * time.Second
	answerLimit    = 64 << 10
)

// Options is a joined machine. The join owns the id, the key and the client that trusts the server.
type Options struct {
	MachineID string
	Key       ed25519.PrivateKey
	ServerURL string
	Address   string // where the server knows this machine
	Client    *http.Client
	Parts     []installation.Part
	Version   string
	// StateDir is pbh's state directory: the node installed there is named in the report, and the watcher keeps its file there.
	StateDir string
	// NodeDir is where the node's state is when that is not StateDir (make dev).
	NodeDir string
	Out     io.Writer
}

func (o Options) runs(part installation.Part) bool { return slices.Contains(o.Parts, part) }

// Run reports until ctx ends, and watches the server when the machine runs the watcher.
func Run(ctx context.Context, o Options) {
	watch := newWatcher(o)
	if o.runs(installation.Watcher) {
		go watch.run(ctx)
	}
	var sampler nodemetrics.HostSampler
	log := hourly{out: o.Out}
	sources := machineSources(o)
	var sent installation.Report
	var sentAt time.Time
	for {
		if report := collect(ctx, o, &sampler, sources, &log); time.Since(sentAt) >= unchangedEvery || changed(sent, report) {
			answer, err := send(ctx, o, report)
			if err != nil {
				log.print("report to the server failed: " + err.Error())
				sentAt = time.Time{}
			} else {
				sent, sentAt = report, time.Now()
			}
			if answer.Watch != nil {
				if err = watch.keep(*answer.Watch); err != nil {
					log.print("keep what the watcher needs: " + err.Error())
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// changed reports whether the server should hear of now before the next report is due. How full the machine is always moves a little.
func changed(sent, now installation.Report) bool {
	before, usageBefore := split(sent)
	after, usage := split(now)
	if len(usage) != len(usageBefore) || !reflect.DeepEqual(before, after) {
		return true
	}
	for name, percent := range usage {
		was, known := usageBefore[name]
		if !known || max(was-percent, percent-was) >= usageStep {
			return true
		}
	}
	return false
}

// split takes the usage out of a report, in percent.
func split(r installation.Report) (installation.Report, map[string]int) {
	usage := map[string]int{}
	share := func(name string, used, of uint64) {
		if of > 0 {
			usage[name] = int(100 * float64(used) / float64(of))
		}
	}
	share("memory", r.MemoryUsedBytes, r.MemoryBytes)
	if r.CPU != nil {
		usage["cpu"] = *r.CPU
	}
	if r.Files != nil {
		usage["files"] = *r.Files
	}
	for _, d := range r.Disks {
		share("disk:"+d.Path, d.UsedBytes, d.Bytes)
	}
	if r.Storage != nil {
		share("storage", r.Storage.UsedBytes, r.Storage.Bytes)
	}
	r.CPU, r.Files, r.MemoryUsedBytes, r.MemoryBytes, r.Disks, r.Storage = nil, nil, 0, 0, nil, nil
	return r, usage
}

// hourly prints a message when it is new, and then at most once an hour: a server that is away must not fill the journal.
type hourly struct {
	out  io.Writer
	last map[string]time.Time
}

func (h *hourly) print(message string) {
	if h.out == nil || time.Since(h.last[message]) < time.Hour {
		return
	}
	if h.last == nil || len(h.last) > 64 {
		h.last = map[string]time.Time{}
	}
	h.last[message] = time.Now()
	fmt.Fprintln(h.out, message)
}

// sources are the files a report reads.
type sources struct {
	backupFile   string
	certificates func(context.Context) ([]string, error) // the directories Caddy and proxycert keep certificates in
	storage      func(context.Context) (used, share uint64, err error)
}

func machineSources(o Options) sources {
	var volumes []string // Docker is asked rarely: the volumes stay where they are, the certificates in them are read each time
	var listed time.Time
	return sources{backupFile: installation.BackupStateFile, certificates: func(ctx context.Context) ([]string, error) {
		var err error
		if time.Since(listed) >= volumesEvery {
			if volumes, err = proxyCertificateDirs(ctx); err == nil {
				listed = time.Now()
			}
		}
		return append(slices.Clone(volumes), containers.ProxyCertificateDir(o.StateDir)), err
	},
		storage: func(ctx context.Context) (uint64, uint64, error) { return containers.StorageUse(ctx, o.StateDir) }}
}

// proxyCertificateDirs are the certificate directories of the Caddy volumes pbh made on this machine.
func proxyCertificateDirs(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "volume", "ls", "--quiet", "--filter", "name=^paperboat-pbh-.*-proxy$").Output()
	if err != nil {
		return nil, fmt.Errorf("list the proxy volumes: %w", err)
	}
	var dirs []string
	for _, volume := range strings.Fields(string(out)) {
		path, err := exec.CommandContext(ctx, "docker", "volume", "inspect", "--format", "{{.Mountpoint}}", volume).Output()
		if err != nil {
			return nil, fmt.Errorf("find the proxy volume %s: %w", volume, err)
		}
		dirs = append(dirs, filepath.Join(strings.TrimSpace(string(path)), "caddy", "certificates"))
	}
	return dirs, nil
}

// certificates reads what Caddy holds under each dir as <issuer>/<name>/<name>.crt, and what proxycert keeps there. A name with certificates of two issuers
// counts with the one that lasts longest; over the limit, the ones that run out first are kept.
func certificates(dirs []string) ([]installation.Certificate, error) {
	newest := map[string]installation.Certificate{}
	var problems []error
	for _, dir := range dirs {
		files, err := filepath.Glob(filepath.Join(dir, "*", "*", "*.crt"))
		if err != nil {
			return nil, err
		}
		if kept := filepath.Join(dir, containers.ProxyCertificateFile); fileExists(kept) {
			files = append(files, kept)
		}
		for _, file := range files {
			raw, err := os.ReadFile(file)
			if err != nil {
				problems = append(problems, err)
				continue
			}
			block, _ := pem.Decode(raw)
			if block == nil {
				problems = append(problems, fmt.Errorf("%s holds no certificate", file))
				continue
			}
			leaf, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				problems = append(problems, fmt.Errorf("read %s: %w", file, err))
				continue
			}
			names := leaf.DNSNames
			if len(names) == 0 {
				names = []string{strings.TrimSuffix(filepath.Base(file), ".crt")}
			}
			for _, name := range names {
				if known, ok := newest[name]; !ok || leaf.NotAfter.After(known.ExpiresAt) {
					newest[name] = installation.Certificate{Name: name, IssuedAt: leaf.NotBefore.UTC(), ExpiresAt: leaf.NotAfter.UTC()}
				}
			}
		}
	}
	out := slices.SortedFunc(maps.Values(newest), func(a, b installation.Certificate) int {
		if c := a.ExpiresAt.Compare(b.ExpiresAt); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out[:min(len(out), installation.MaxCertificates)], errors.Join(problems...)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// backup is what the database's backups left behind; nil while there is none.
func backup(path string) (*installation.Backup, error) {
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var out installation.Backup
	if err = json.NewDecoder(io.LimitReader(file, answerLimit)).Decode(&out); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	// A long error of the backup tool must not get the whole report refused.
	out.Message = oneLine(out.Message, 400)
	for check, problem := range out.Problems {
		out.Problems[check] = oneLine(problem, 300)
	}
	return &out, nil
}

// oneLine is s without line breaks and at most limit bytes of whole characters.
func oneLine(s string, limit int) string {
	s = strings.Join(strings.FieldsFunc(s, unicode.IsControl), " ")
	if len(s) > limit {
		s = s[:limit]
	}
	return strings.ToValidUTF8(s, "")
}

// address is the address this machine reaches the server from; nothing is sent to find it.
func address(serverURL string) string {
	u, err := url.Parse(serverURL)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	connection, err := net.DialTimeout("udp", net.JoinHostPort(u.Hostname(), "443"), 5*time.Second)
	if err != nil {
		return ""
	}
	defer connection.Close()
	host, _, err := net.SplitHostPort(connection.LocalAddr().String())
	if err != nil {
		return ""
	}
	return host
}

// reached is where others reach this machine: local, but known where a provider translates a public address to a private one,
// which is then all the machine sees of itself, and where known is a name.
func reached(known, local string) string {
	if known == "" {
		return local
	}
	was, err := netip.ParseAddr(known)
	if err != nil {
		return known
	}
	now, err := netip.ParseAddr(local)
	if err != nil {
		return known
	}
	_, wasPrivate := lanaddr.PublicOnly(was)
	if _, private := lanaddr.PublicOnly(now); private && !wasPrivate {
		return known
	}
	return local
}

// collect reads the machine. What cannot be read is left out and said; the rest is still sent.
func collect(ctx context.Context, o Options, sampler *nodemetrics.HostSampler, from sources, log *hourly) installation.Report {
	out := installation.Report{Version: o.Version, Address: reached(o.Address, address(o.ServerURL)), Nodes: containers.NodeIDs(cmp.Or(o.NodeDir, o.StateDir))}
	usage, err := sampler.Sample()
	if err != nil {
		log.print("machine usage could not be read: " + err.Error())
	}
	out.CPU, out.MemoryUsedBytes, out.MemoryBytes = usage.CPU, usage.MemoryUsed, usage.MemoryTotal
	if usage.MemoryTotal > 0 {
		out.Files = &usage.Files
	}
	for _, path := range slices.Sorted(maps.Keys(usage.DiskBytes)) {
		out.Disks = append(out.Disks, installation.Disk{Path: path, UsedBytes: usage.DiskBytes[path].Used, Bytes: usage.DiskBytes[path].Total})
	}
	dirs, err := from.certificates(ctx)
	if err == nil {
		out.Certificates, err = certificates(dirs)
	}
	if err != nil {
		log.print("certificates could not be read: " + err.Error())
	}
	if o.runs(installation.Database) {
		if out.Backup, err = backup(from.backupFile); err != nil {
			log.print("the backup state could not be read: " + err.Error())
		}
	}
	if o.runs(installation.Storage) {
		out.StorageFolder = containers.StorageFolder(o.StateDir)
		if used, share, err := from.storage(ctx); err != nil {
			log.print("how full the file storage is could not be read: " + err.Error())
		} else {
			out.Storage = &installation.StorageUse{UsedBytes: used, Bytes: share}
		}
	}
	return out
}

// send posts one signed report.
func send(ctx context.Context, o Options, report installation.Report) (installation.ReportAnswer, error) {
	var answer struct {
		Data  installation.ReportAnswer `json:"data"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	body, err := json.Marshal(report)
	if err != nil {
		return answer.Data, err
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(o.ServerURL, "/")+installation.ReportPath, bytes.NewReader(body))
	if err != nil {
		return answer.Data, err
	}
	req.Header.Set("Content-Type", "application/json")
	installation.Sign(req, o.MachineID, o.Key, body)
	response, err := o.Client.Do(req)
	if err != nil {
		return answer.Data, err
	}
	defer response.Body.Close()
	decodeErr := json.NewDecoder(io.LimitReader(response.Body, answerLimit)).Decode(&answer)
	if response.StatusCode != http.StatusOK {
		if answer.Error.Message == "" {
			return answer.Data, fmt.Errorf("the server answered HTTP %d", response.StatusCode)
		}
		return answer.Data, fmt.Errorf("the server answered HTTP %d: %s", response.StatusCode, answer.Error.Message)
	}
	if decodeErr != nil {
		return answer.Data, fmt.Errorf("the server's answer is not readable: %w", decodeErr)
	}
	return answer.Data, nil
}
