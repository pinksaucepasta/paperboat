package managedssh

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/sshnames"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// maxKnownHostsSize bounds how much of a known_hosts file is read.
const maxKnownHostsSize = 16 << 20

// LANKnownHosts is what KnownHostsCommand answers for a LAN host: the keys the user already accepted for the same host
// under another ending, written for the name they typed. The keys stay in the user's own known_hosts; a name that has an
// entry of its own there gets nothing, OpenSSH reads that one. offered is the key the host presents (%K, "NONE" while
// OpenSSH only orders algorithms). changed names the entry whose key differs, for the message: OpenSSH refuses it.
// shortcut: only ~/.ssh/known_hosts and known_hosts2 are read, not a UserKnownHostsFile the user set (OpenSSH has no
// token for it); such a user is asked once per ending, as OpenSSH would alone.
func LANKnownHosts(home, name, typed string, port uint16, endings sshnames.Endings, offered string) (lines []byte, changed string, err error) {
	typed = strings.ToLower(typed)
	lookup := func(host string) string { return knownhosts.Normalize(net.JoinHostPort(host, strconv.Itoa(int(port)))) }
	var equivalents []string
	for _, host := range endings.Hosts(name) {
		if host != typed {
			equivalents = append(equivalents, lookup(host))
		}
	}
	var out bytes.Buffer
	var key ssh.PublicKey
	if blob, decodeErr := base64.StdEncoding.DecodeString(offered); decodeErr == nil {
		key, _ = ssh.ParsePublicKey(blob)
	}
	accepted := false
	for _, file := range []string{"known_hosts", "known_hosts2"} {
		value, readErr := readKnownHosts(filepath.Join(home, ".ssh", file))
		if readErr != nil {
			return nil, "", readErr
		}
		scanner := bufio.NewScanner(bytes.NewReader(value))
		scanner.Buffer(nil, 1<<20)
		for scanner.Scan() {
			marker, hosts, known, _, _, parseErr := ssh.ParseKnownHosts(scanner.Bytes())
			if parseErr != nil {
				continue // a comment, or a line OpenSSH reads and this library does not
			}
			if knownHostsName(hosts, lookup(typed)) {
				return nil, "", nil
			}
			index := slices.IndexFunc(equivalents, func(host string) bool { return knownHostsName(hosts, host) })
			if index < 0 {
				continue
			}
			if marker != "" {
				marker = "@" + marker + " "
			} else if key != nil && key.Type() == known.Type() {
				if bytes.Equal(key.Marshal(), known.Marshal()) {
					accepted = true
				} else {
					changed = equivalents[index]
				}
			}
			fmt.Fprintf(&out, "%s%s %s", marker, lookup(typed), ssh.MarshalAuthorizedKey(known))
		}
		if scanner.Err() != nil {
			return nil, "", scanner.Err()
		}
	}
	if accepted {
		changed = ""
	}
	return out.Bytes(), changed, nil
}

func readKnownHosts(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxKnownHostsSize {
		return nil, errors.Join(ErrKnownHosts, err)
	}
	return os.ReadFile(path)
}

// knownHostsName reports whether a known_hosts line's host list has exactly name, plain or hashed (HashKnownHosts). A
// wildcard the user wrote is theirs for the names it matches and is not carried to another ending.
func knownHostsName(hosts []string, name string) bool {
	return slices.ContainsFunc(hosts, func(host string) bool {
		if strings.EqualFold(host, name) {
			return true
		}
		parts := strings.Split(host, "|")
		if len(parts) != 4 || parts[0] != "" || parts[1] != "1" {
			return false
		}
		salt, saltErr := base64.StdEncoding.DecodeString(parts[2])
		want, wantErr := base64.StdEncoding.DecodeString(parts[3])
		mac := hmac.New(sha1.New, salt)
		mac.Write([]byte(name))
		return saltErr == nil && wantErr == nil && hmac.Equal(mac.Sum(nil), want)
	})
}
