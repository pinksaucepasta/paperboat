package containers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// RegistryLogin may read private images. It is used for one pull at a time, from a Docker configuration of its own that is
// deleted after it: neither the machine's Docker login nor any other user of Docker ever has it.
type RegistryLogin struct{ User, Token string }

// ErrRegistryLogin is a registry that refused the login.
var ErrRegistryLogin = errors.New("the image registry refused the login")

const registryLoginDir = "pbh-registry-"

// RemoveStaleLogins deletes the login folders of a pbh that was killed, or lost power, during a pull. Another pbh may be pulling
// now, so only a folder older than any pull goes.
func RemoveStaleLogins() {
	left, _ := filepath.Glob(filepath.Join(os.TempDir(), registryLoginDir+"*"))
	for _, dir := range left {
		if info, err := os.Lstat(dir); err == nil && time.Since(info.ModTime()) > time.Hour {
			_ = os.RemoveAll(dir)
		}
	}
}

func (l *RegistryLogin) pull(ctx context.Context, image string) error {
	return l.run(ctx, image, "pull", image)
}

// run runs one docker command about image with this login.
func (l *RegistryLogin) run(ctx context.Context, image string, args ...string) error {
	if l == nil {
		_, err := dockerWithDeadline(ctx, args...)
		return err
	}
	config, err := os.MkdirTemp("", registryLoginDir) // 0700
	if err != nil {
		return err
	}
	defer os.RemoveAll(config)
	registry := imageRegistry(image)
	// The entry keeps docker login from choosing the machine's credential store: the login stays in this file.
	entry, err := json.Marshal(map[string]any{"auths": map[string]any{registry: struct{}{}}})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(config, "config.json"), entry, 0o600); err != nil {
		return err
	}
	login := exec.CommandContext(ctx, "docker", "--config", config, "login", "--username", l.User, "--password-stdin", registry)
	login.Stdin, login.Stdout, login.Stderr = strings.NewReader(l.Token), io.Discard, io.Discard
	login.WaitDelay = 2 * time.Second
	if err := login.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrRegistryLogin
	}
	_, err = dockerWithDeadline(ctx, append([]string{"--config", config}, args...)...)
	return err
}

// imageRegistry is the registry an image reference names, Docker Hub's when it names none.
func imageRegistry(image string) string {
	if first, _, ok := strings.Cut(image, "/"); ok && (strings.ContainsAny(first, ".:") || first == "localhost") {
		return first
	}
	return "docker.io"
}

// SameRegistry reports whether both images come from one registry.
func SameRegistry(a, b string) bool { return imageRegistry(a) == imageRegistry(b) }
