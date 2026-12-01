package protocol

import "testing"

func TestValidFileTransferID(t *testing.T) {
	for id, want := range map[string]bool{
		"transfer_0f8e2c1a-9b3d-4e5f-a617-28394a5b6c7d":  true,
		"self_0123456789abcdef":                          true,
		"transfer_0F8E2C1A-9B3D-4E5F-A617-28394A5B6C7D":  false,
		"transfer_0f8e2c1a-9b3d-1e5f-a617-28394a5b6c7d":  false,
		"transfer_0f8e2c1a-9b3d-4e5f-c617-28394a5b6c7d":  false,
		"transfer_0f8e2c1a9b3d4e5fa61728394a5b6c7d":      false,
		"transfer_0f8e2c1a-9b3d-4e5f-a617-28394a5b6c7d0": false,
		"self_0123456789abcde":                           false,
		"self_0123456789abcdeg":                          false,
		"x":                                              false, "": false, "ft_resume": false, "../x": false,
		"transfer_0f8e2c1a-9b3d-4e5f-a617-28394a5b6c7/": false,
	} {
		if got := ValidFileTransferID(id); got != want {
			t.Errorf("ValidFileTransferID(%q) = %v, want %v", id, got, want)
		}
	}
}
