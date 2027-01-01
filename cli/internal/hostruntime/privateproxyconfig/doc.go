// Package privateproxyconfig deliberately configures only PAC autoconfiguration.
// It never enables WPAD or accepts a network PAC URL.
//
// On macOS it updates every active networksetup service and preserves each
// service's prior PAC URL and enabled state. On Windows the caller must provide
// a registry backend bound to the WinINET Internet Settings key of the account
// hostd runs as; machine-wide and SYSTEM-profile mutation is rejected.
// On Linux it needs a graphical session with a user D-Bus. It sets the GNOME
// setting, KDE's in a KDE session, and elsewhere a browser policy through the
// machine guard. Without a session it returns ErrUnsupported.
package privateproxyconfig
