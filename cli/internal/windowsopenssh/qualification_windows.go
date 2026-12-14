//go:build windows

package windowsopenssh

import (
	"golang.org/x/crypto/ssh"
)

const qualificationAddress = "127.0.0.1"

type qualificationCleanup struct {
	config         Config
	result         Result
	identity       string
	temporaryRoot  string
	privateKey     string
	knownHosts     string
	temporaryFiles []string
	remoteFiles    map[string]bool
	authenticated  bool
	enrollment     *authorizedKeysEnrollment
	protocolClient *ssh.Client
}
