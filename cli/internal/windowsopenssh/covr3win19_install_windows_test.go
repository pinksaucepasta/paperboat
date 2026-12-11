//go:build windows

package windowsopenssh

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestCovR3Win19InstallServiceRefusesInvalidConfigBeforeOpeningSCM(t *testing.T) {
	dir := t.TempDir()
	absExe := filepath.Join(dir, "pb.exe")
	absSSHD := filepath.Join(dir, "sshd.exe")
	absConfig := filepath.Join(dir, "sshd_config")

	covR3win19SetInstalledOwner(t, covR3win19InstalledSID)
	if err := InstallService(nil, ServiceName, absExe, absSSHD, absConfig, covR3win19InstalledSID); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("nil ctx: err = %v, want ErrInvalidConfig", err)
	}

	cases := []struct {
		name        string
		serviceName string
		exe         string
		sshd        string
		config      string
		ownerSID    string
		want        error
	}{
		{name: "empty service name", serviceName: "", exe: absExe, sshd: absSSHD, config: absConfig, ownerSID: covR3win19InstalledSID, want: ErrInvalidConfig},
		{name: "relative service executable", serviceName: ServiceName, exe: "pb.exe", sshd: absSSHD, config: absConfig, ownerSID: covR3win19InstalledSID, want: ErrInvalidConfig},
		{name: "relative sshd path", serviceName: ServiceName, exe: absExe, sshd: "sshd.exe", config: absConfig, ownerSID: covR3win19InstalledSID, want: ErrInvalidConfig},
		{name: "relative config path", serviceName: ServiceName, exe: absExe, sshd: absSSHD, config: "sshd_config", ownerSID: covR3win19InstalledSID, want: ErrInvalidConfig},
		{name: "invalid owner SID", serviceName: ServiceName, exe: absExe, sshd: absSSHD, config: absConfig, ownerSID: "not-a-sid", want: ErrInvalidConfig},
		{name: "foreign service name", serviceName: "PbForeignService", exe: absExe, sshd: absSSHD, config: absConfig, ownerSID: covR3win19InstalledSID, want: ErrServiceOwnership},
		{name: "owner is not installed owner", serviceName: ServiceName, exe: absExe, sshd: absSSHD, config: absConfig, ownerSID: covR3win19OtherSID, want: ErrServiceOwnership},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := InstallService(context.Background(), tc.serviceName, tc.exe, tc.sshd, tc.config, tc.ownerSID)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want errors.Is(..., %v)", err, tc.want)
			}
		})
	}
}
