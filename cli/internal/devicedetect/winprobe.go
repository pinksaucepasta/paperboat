package devicedetect

import "github.com/pinksaucepasta/paperboat/shared/devicetype"

const (
	batteryNone            = 128 // SYSTEM_POWER_STATUS.BatteryFlag: no system battery
	batteryUnknown         = 255 // status cannot be read
	productTypeWorkstation = 1   // OSVERSIONINFOEX.ProductType VER_NT_WORKSTATION; 2 and 3 are domain controller and server
)

// windowsKind decides from the BIOS strings in the registry (a VM first, its battery flag says
// nothing), the battery flag (a battery is a laptop) and ProductType (a Server SKU is a server); any
// other machine without a battery is a desktop. The SMBIOS chassis type is only in WMI, so a laptop
// with its battery removed and a mini PC both read as desktop.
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
