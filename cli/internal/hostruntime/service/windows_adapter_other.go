//go:build !windows

package service

func windowsConfiguredServiceName(config Config) string {
	switch config.Kind {
	case DaemonKind:
		return WindowsLocalDaemonName
	case ConfigKind:
		return "PaperboatRuntimeConfig"
	}
	return ""
}
