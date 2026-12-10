package service

// validGeneration is a generation id: 32 lowercase hex characters.
func validGeneration(value string) bool {
	if len(value) != 32 {
		return false
	}
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// validateGenerationConfig requires a generation exactly for the generational units (generationalUnit).
func validateGenerationConfig(config Config) error {
	if generationalUnit(config) != (config.Generation != "") || config.Generation != "" && !validGeneration(config.Generation) {
		return ErrInvalidDefinition
	}
	return nil
}
