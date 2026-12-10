//go:build windows

package service

func windowsController() (Controller, error) { return WindowsController{}, nil }

func windowsConfiguredServiceName(config Config) string {
	switch config.Kind {
	case CarrierKind, HostdKind:
		name, _ := windowsRoleName(config.Kind, config.Generation)
		return name
	}
	return windowsServiceName(config.Kind, config.Instance)
}

// windowsRoleName is the SCM name of a role's installed service: the generational roles (hostd, carrier) name
// their generation, every other role has one fixed name and no generation.
func windowsRoleName(kind, generation string) (string, error) {
	switch kind {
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
