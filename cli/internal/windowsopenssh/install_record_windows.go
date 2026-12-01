package windowsopenssh

import (
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
)

// writeInstallRecord records that Paperboat installed OpenSSH. SYSTEM and Administrators own it; any local user may
// read it, so the unelevated pb uninstall can say OpenSSH was kept.
func writeInstallRecord(config Config) error {
	if config.InstallRecordPath == "" {
		return nil
	}
	body, err := encodeInstallRecord(InstallRecord{Schema: 1, Version: config.ApprovedVersion, InstallRoot: config.InstallRoot, InstalledAt: time.Now().UTC()})
	if err != nil {
		return err
	}
	return atomicfile.Write(config.InstallRecordPath, body, atomicfile.Options{Mode: 0o644, OwnerUID: -1, OwnerGID: -1, SecurityDescriptor: "O:SYD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FR;;;BU)"})
}
