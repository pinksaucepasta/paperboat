package windowsopenssh

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

// InstallationClass is the disposition of SSH state found before Paperboat acts.
// Inventory is read-only; no classification authorizes changes to the system sshd service (provision only puts back
// what the OpenSSH package installer changed in it, keepServices).
type InstallationClass string

const (
	InstallationMissing           InstallationClass = "missing"
	InstallationPaperboatApproved InstallationClass = "paperboat_approved_winget"
	InstallationWindowsCapability InstallationClass = "windows_capability"
	InstallationDifferentWinget   InstallationClass = "different_winget_version"
	InstallationThirdParty        InstallationClass = "third_party"
	InstallationUntrusted         InstallationClass = "untrusted"
	InstallationConflicting       InstallationClass = "conflicting"
)

type BinaryRecord struct {
	Path           string `json:"path"`
	Exists         bool   `json:"exists"`
	Regular        bool   `json:"regular"`
	ReparsePoint   bool   `json:"reparse_point"`
	SignatureValid bool   `json:"signature_valid"`
	Publisher      string `json:"publisher"`
	Version        string `json:"version"`
	Architecture   string `json:"architecture"`
}

type ServiceRecord struct {
	Name      string `json:"name"`
	Exists    bool   `json:"exists"`
	State     string `json:"state"`
	ProcessID uint32 `json:"process_id"`
	PathName  string `json:"path_name"`
	StartName string `json:"start_name"`
}

type InventoryRecord struct {
	WingetRegistered  bool          `json:"winget_registered"`
	WingetVersion     string        `json:"winget_version"`
	CapabilityPresent bool          `json:"capability_present"`
	SystemSSHD        BinaryRecord  `json:"system_sshd"`
	ProgramFilesSSHD  BinaryRecord  `json:"program_files_sshd"`
	SystemService     ServiceRecord `json:"system_service"`
	PaperboatService  ServiceRecord `json:"paperboat_service"`
}

type InstallationInventory struct {
	Class             InstallationClass `json:"class"`
	Record            InventoryRecord   `json:"record"`
	SystemSSHDManaged bool              `json:"system_sshd_managed"`
}

// collectInventoryFunc collects inventory; a variable for tests (like loopbackHealth in setup.go),
// because the platform collector is a stub off Windows and Repair's refusals must be testable there.
var collectInventoryFunc = collectInventory

// Inventory reports installed OpenSSH state without changing services, firewall rules,
// binaries, keys, or configuration.
func Inventory(ctx context.Context, config Config) (InstallationInventory, error) {
	if err := validate(config); err != nil {
		return InstallationInventory{}, err
	}
	if config.Platform != "windows" {
		return InstallationInventory{}, ErrInstallerUnavailable
	}
	record, err := collectInventoryFunc(ctx, config)
	if err != nil {
		return InstallationInventory{}, err
	}
	return ClassifyInventory(record, config), nil
}

func ClassifyInventory(record InventoryRecord, config Config) InstallationInventory {
	result := InstallationInventory{Record: record, SystemSSHDManaged: record.SystemService.Exists}
	if paperboatServiceConflicts(record.PaperboatService, config) {
		result.Class = InstallationConflicting
		return result
	}
	program := record.ProgramFilesSSHD
	if program.Exists {
		if !trustedBinary(program, config) {
			result.Class = InstallationUntrusted
			return result
		}
		if record.WingetRegistered {
			if versionMatches(record.WingetVersion, config.ApprovedVersion) && versionMatches(program.Version, config.ApprovedVersion) {
				result.Class = InstallationPaperboatApproved
			} else {
				result.Class = InstallationDifferentWinget
			}
			return result
		}
		// An approved, Microsoft-signed tree that winget does not list to LocalSystem (installed by a user, or
		// before a winget list failure) is the package itself: reuse it instead of downloading it again.
		if versionMatches(program.Version, config.ApprovedVersion) {
			result.Class = InstallationPaperboatApproved
			return result
		}
		result.Class = InstallationThirdParty
		return result
	}
	if record.WingetRegistered {
		result.Class = InstallationConflicting
		return result
	}
	if record.CapabilityPresent || record.SystemSSHD.Exists {
		result.Class = InstallationWindowsCapability
		return result
	}
	result.Class = InstallationMissing
	return result
}

func trustedBinary(record BinaryRecord, config Config) bool {
	architectureOK := config.Architecture == "" || record.Architecture == config.Architecture
	return record.Exists && record.Regular && !record.ReparsePoint && record.SignatureValid && architectureOK &&
		strings.Contains(strings.ToLower(record.Publisher), strings.ToLower(config.ExpectedPublisher)) &&
		filepath.IsAbs(record.Path)
}

func versionMatches(found, expected string) bool {
	found = strings.TrimSpace(found)
	expected = strings.TrimSpace(expected)
	return found != "" && expected != "" && (found == expected || strings.HasPrefix(found, expected+"."))
}

func paperboatServiceConflicts(service ServiceRecord, config Config) bool {
	if !service.Exists {
		return false
	}
	return !ownedServiceImage(service.PathName, service.StartName, config.ServiceExecutable)
}

// refuseForeignService stops setup and repair before they write anything when PaperboatSshd is registered with an
// image that is not Paperboat's own (ownedServiceImage); pb uninstall refuses to delete such a service too.
func refuseForeignService(inventory InstallationInventory, config Config) error {
	service := inventory.Record.PaperboatService
	if !paperboatServiceConflicts(service, config) {
		return nil
	}
	// Paths print as %s inside quotes: %q would double every backslash of a Windows path.
	return fmt.Errorf("%w: the %s service runs \"%s\" as \"%s\", not Paperboat's \"%s\" as LocalSystem; "+
		"an administrator must delete that service (sc.exe delete %s), then run the command again",
		ErrServiceOwnership, config.ServiceName, service.PathName, service.StartName, config.ServiceExecutable, config.ServiceName)
}

// wingetListArgs queries only the winget source, never msstore, with its agreement accepted, not prompted for.
func wingetListArgs() []string {
	return []string{"list", "--exact", "--id", PackageID, "--source", "winget", "--accept-source-agreements", "--disable-interactivity"}
}
