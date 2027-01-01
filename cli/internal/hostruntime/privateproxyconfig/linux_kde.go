package privateproxyconfig

import (
	"context"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/httptransport"
)

// KDE's ProxyType values in kioslaverc. Absent means none.
const (
	kdeNone = "0"
	kdePAC  = "2"
)

// kdeState is KDE's proxy setting. Version is the Plasma version, which names the tools that read and write it.
type kdeState struct{ Version, Type, Script string }

func (s kdeState) other() bool {
	return s.Type != kdeNone && !(s.Type == kdePAC && httptransport.IsOwnPAC(s.Script))
}

// kde runs KDE's own config tool on kioslaverc in ~/.config, the one place Chrome reads whatever XDG_CONFIG_HOME says.
func (a *LinuxAdapter) kde(ctx context.Context, bus, tool, version, key string, args ...string) (string, error) {
	out, err := a.runner.Run(ctx, envCommand, append([]string{"DBUS_SESSION_BUS_ADDRESS=" + bus, "-u", "XDG_CONFIG_HOME",
		"/usr/bin/" + tool + version, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", key}, args...)...)
	return strings.TrimSpace(string(out)), err
}

// findKDE is nil when the session's KDE has no config tool here.
func (a *LinuxAdapter) findKDE(ctx context.Context, bus, version string) (*kdeState, error) {
	if version != "5" {
		version = "6"
	}
	s, err := a.readKDE(ctx, bus, version)
	if ctxErr := proxyContextError(ctx); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		return nil, nil
	}
	return s, nil
}

func (a *LinuxAdapter) readKDE(ctx context.Context, bus, version string) (*kdeState, error) {
	s := kdeState{Version: version}
	var err error
	if s.Type, err = a.kde(ctx, bus, "kreadconfig", version, "ProxyType", "--default", kdeNone); err != nil {
		return nil, err
	}
	if s.Script, err = a.kde(ctx, bus, "kreadconfig", version, "Proxy Config Script"); err != nil {
		return nil, err
	}
	return &s, nil
}

// writeKDE also tells running KDE programs. Chrome watches the file itself.
func (a *LinuxAdapter) writeKDE(ctx context.Context, bus string, s kdeState) error {
	if _, err := a.kde(ctx, bus, "kwriteconfig", s.Version, "Proxy Config Script", s.Script); err != nil {
		return err
	}
	if _, err := a.kde(ctx, bus, "kwriteconfig", s.Version, "ProxyType", s.Type); err != nil {
		return err
	}
	_, _ = a.runner.Run(ctx, envCommand, "DBUS_SESSION_BUS_ADDRESS="+bus, "/usr/bin/dbus-send", "--session", "--type=signal",
		"/KIO/Scheduler", "org.kde.KIO.Scheduler.reparseSlaveConfiguration", "string:")
	return nil
}
