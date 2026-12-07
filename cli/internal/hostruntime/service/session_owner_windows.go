//go:build windows

package service

func windowsSessionOwnerController() (Controller, error) { return WindowsController{}, nil }

// WindowsSessionOwnerName is the SCM identity of one session owner generation.
func WindowsSessionOwnerName(generation string) (string, error) {
	return windowsGenerationServiceName("PaperboatSessionOwner-"+sessionOwnerInstance+"-", generation)
}

func windowsConfiguredServiceName(config Config) string {
	switch config.Kind {
	case SessionOwnerKind, CarrierKind, HostdKind:
		name, _ := windowsRoleName(config.Kind, config.Generation)
		return name
	}
	return windowsServiceName(config.Kind, config.Instance)
}

// windowsRoleName is the SCM name of a role's installed service: the generational roles (hostd, carrier,
// session owner) name their generation, every other role has one fixed name and no generation.
func windowsRoleName(kind, generation string) (string, error) {
	switch kind {
	case SessionOwnerKind:
		return WindowsSessionOwnerName(generation)
	case CarrierKind:
		return WindowsCarrierName(generation)
	case HostdKind:
		return WindowsHostdName(generation)
	}
	name := windowsServiceBaseNameForKind(kind)
	if name == "" || generation != "" {
		return "", ErrInvalidDefinition
	}
	return name, nil
}

func OwnedWindowsSessionOwnerExecutable(generation string) (WindowsExecutableIdentity, error) {
	return OwnedWindowsRoleExecutable(SessionOwnerKind, generation)
}
func VerifyOwnedWindowsSessionOwnerExecutable(generation, path string) (WindowsExecutableIdentity, error) {
	return VerifyOwnedWindowsRoleExecutable(SessionOwnerKind, generation, path)
}
