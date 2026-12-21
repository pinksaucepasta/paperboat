package devicedetect

import "github.com/pinksaucepasta/paperboat/shared/devicetype"

const (
	batteryNone            = 128 // SYSTEM_POWER_STATUS.BatteryFlag: no system battery
	batteryUnknown         = 255 // status cannot be read
	productTypeWorkstation = 1   // OSVERSIONINFOEX.ProductType VER_NT_WORKSTATION; 2 and 3 are domain controller and server
)

// windowsKind decides from the BIOS strings under HKLM\HARDWARE\DESCRIPTION\System\BIOS (same markers as the
// other OSes: a VM first, its battery flag says nothing), GetSystemPowerStatus.BatteryFlag (a battery is a
// laptop), and RtlGetVersion's ProductType (a Server SKU is a server); any other machine with no battery is a desktop.
// shortcut: SMBIOS chassis type is not in the registry (only WMI Win32_SystemEnclosure has it, which needs
// PowerShell/WMI and flashes a console), so a laptop with its battery removed reads as desktop and a mini PC as
// desktop; upgrade when a syscall for the SMBIOS table is worth carrying.
func windowsKind(batteryFlag, productType byte, biosManufacturer, biosProduct string) string {
	switch {
	case isVM(biosManufacturer, biosProduct):
		return devicetype.Cloud
	case batteryFlag == batteryUnknown:
		return "" // cannot tell a laptop from a desktop
	case batteryFlag != batteryNone:
		return devicetype.Laptop
	case productType != productTypeWorkstation:
		return devicetype.Server
	}
	return devicetype.Desktop
}
