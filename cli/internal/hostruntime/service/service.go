package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const (
	Label         = "com.pinksaucepasta.paperboat.runtime-host"
	ConfigLabel   = "com.pinksaucepasta.paperboat.runtime-config"
	ConfigUnit    = "paperboat-runtime-config.service"
	DaemonLabel   = "com.pinksaucepasta.paperboatd"
	ConfigKind    = "config"
	DaemonKind    = "daemon"
	UpgradeReload = "reload_only"
)

var (
	ErrInvalidDefinition   = errors.New("invalid service definition")
	ErrUnsupportedPlatform = errors.New("unsupported service platform")
)

type Controller interface {
	Apply(context.Context, string, bool) error
	Remove(context.Context, string) error
}
type Config struct {
	Platform    string
	Kind        string
	ConfigRoot  string
	Executable  string
	User        string
	Group       string
	Arguments   []string
	Environment map[string]string
	// AccountReadableDefinition permits the enrolled account to verify its
	// nonsecret declaration while retaining root-only publication authority.
	AccountReadableDefinition bool
	// UpgradeMode controls only service-definition activation: with UpgradeReload a rewritten
	// declaration does not restart the running service. The empty value preserves the
	// restart-on-upgrade behavior.
	UpgradeMode string
	Controller  Controller
}

type Installer struct {
	config         Config
	definitionPath string
}

func New(config Config) (*Installer, error) {
	if config.Kind != ConfigKind && config.Kind != DaemonKind {
		return nil, ErrInvalidDefinition
	}
	if config.AccountReadableDefinition && config.Platform == "windows" {
		return nil, ErrInvalidDefinition
	}
	if config.Controller == nil || !filepath.IsAbs(config.ConfigRoot) || !filepath.IsAbs(config.Executable) || len(config.Arguments) == 0 || !safeAccount(config.User) || !safeAccount(config.Group) {
		return nil, ErrInvalidDefinition
	}
	if err := safeExecutableForInstall(config.Executable); err != nil {
		return nil, err
	}
	if !safeValues([]string{config.Executable}) {
		return nil, ErrInvalidDefinition
	}
	if !safeValues(config.Arguments) || !safeEnvironment(config.Environment) || config.UpgradeMode != "" && config.UpgradeMode != UpgradeReload {
		return nil, ErrInvalidDefinition
	}
	var path string
	switch config.Platform {
	case "darwin":
		label := ConfigLabel
		if config.Kind == DaemonKind {
			label = DaemonLabel
		}
		path = filepath.Join(config.ConfigRoot, "Library", "LaunchDaemons", label+".plist")
	case "linux":
		unit := ConfigUnit
		if config.Kind == DaemonKind {
			unit = "paperboatd.service"
		}
		path = filepath.Join(config.ConfigRoot, "etc", "systemd", "system", unit)
		// Without systemd (a container) the operator's own process runs the declaration (DetachedController), so it
		// is written under that account's home, where the account can write it.
		if _, detached := config.Controller.(interface{ detachedDeclaration() }); detached {
			path = filepath.Join(config.ConfigRoot, ".config", "systemd", "user", unit)
		}
	default:
		return nil, ErrUnsupportedPlatform
	}
	return &Installer{config: config, definitionPath: path}, nil
}

func safeExecutableForInstall(path string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o111 == 0 || info.Mode().Perm()&0o022 != 0 {
		return ErrInvalidDefinition
	}
	return nil
}

func (i *Installer) DefinitionPath() string { return i.definitionPath }

func safeExecutable(path string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o111 == 0 || info.Mode().Perm()&0o022 != 0 {
		return ErrInvalidDefinition
	}
	return nil
}
func safeValues(values []string) bool {
	for _, value := range values {
		if value == "" || strings.ContainsAny(value, "\x00\r\n") {
			return false
		}
	}
	return true
}
func safeEnvironment(environment map[string]string) bool {
	for key, value := range environment {
		if !safeEnvironmentKey(key) || !safeValues([]string{value}) {
			return false
		}
	}
	return true
}

func safeEnvironmentKey(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		if !(char == '_' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9') {
			return false
		}
	}
	return true
}

func safeAccount(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for index, char := range value {
		if !(char == '_' || char == '-' || index > 0 && index < len(value)-1 && char == '.' && value[index-1] != '.' || char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9') {
			return false
		}
	}
	return true
}
