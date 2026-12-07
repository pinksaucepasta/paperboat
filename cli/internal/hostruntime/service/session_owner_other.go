//go:build !windows

package service

func windowsSessionOwnerController() (Controller, error) { return nil, ErrUnsupportedPlatform }

func windowsConfiguredServiceName(config Config) string {
	if config.Kind == SessionOwnerKind {
		return "PaperboatSessionOwner-" + config.Instance + "-" + config.Generation
	}
	if config.Kind == CarrierKind && config.Platform == "windows" {
		if config.Instance == "" {
			return "PaperboatCarrier-" + config.Generation
		}
		return "PaperboatCarrier-" + config.Instance + "-" + config.Generation
	}
	if config.Kind == HostdKind && config.Platform == "windows" {
		if config.Instance == "" {
			return "PaperboatHostd-" + config.Generation
		}
		return "PaperboatHostd-" + config.Instance + "-" + config.Generation
	}
	return windowsServiceName(config.Kind, config.Instance)
}
