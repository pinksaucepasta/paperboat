//go:build darwin || linux || windows

package runtime

import (
	"context"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	// sshHostKeyQuiet is how long the key files stay unchanged before the host reads them: ssh-keygen -A
	// and package installs write them one after another, and a partial set would later conflict with the
	// complete one on the server.
	sshHostKeyQuiet = time.Second
)

// watchSSHHostKeys watches the sshd host public key files in /etc/ssh for the production reconciler.
func watchSSHHostKeys(ctx context.Context) (<-chan struct{}, error) {
	return watchHostKeyFiles(ctx, usermode.SSHHostKeyDir(), sshHostKeyQuiet)
}

// watchHostKeyFiles signals once, after quiet without further events, for each burst of changes to the
// ssh_host_*_key.pub files in dir. The channel is closed when the watch ends (the context, or the directory
// going away), which leaves the caller polling. The directory is watched, not the files, because key
// regeneration deletes and creates them.
func watchHostKeyFiles(ctx context.Context, dir string, quiet time.Duration) (<-chan struct{}, error) {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	if err := watcher.Add(dir); err != nil {
		_ = watcher.Close()
		return nil, err
	}
	signals := make(chan struct{}, 1)
	go func() {
		defer safego.Report()
		defer close(signals)
		defer watcher.Close()
		signalKeyBursts(ctx, dir, quiet, watcher.Events, watcher.Errors, signals)
	}()
	return signals, nil
}

// signalKeyBursts is watchHostKeyFiles' loop.
func signalKeyBursts(ctx context.Context, dir string, quiet time.Duration, events <-chan fsnotify.Event, watchErrors <-chan error, signals chan<- struct{}) {
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case event, open := <-events:
			if !open {
				return
			}
			if event.Name == dir && event.Has(fsnotify.Remove|fsnotify.Rename) {
				return // the watch is gone with the directory
			}
			if isSSHHostPublicKey(event.Name) {
				timer.Reset(quiet)
			}
		case _, open := <-watchErrors:
			if !open {
				return
			}
		case <-timer.C:
			select {
			case signals <- struct{}{}:
			default: // a signal is already waiting
			}
		}
	}
}

func isSSHHostPublicKey(path string) bool {
	name := filepath.Base(path)
	return strings.HasPrefix(name, "ssh_host_") && strings.HasSuffix(name, "_key.pub")
}
