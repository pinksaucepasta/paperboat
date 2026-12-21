//go:build windows

package devicedetect

import (
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// systemPowerStatus is SYSTEM_POWER_STATUS.
type systemPowerStatus struct {
	ACLineStatus        byte
	BatteryFlag         byte
	BatteryLifePercent  byte
	SystemStatusFlag    byte
	BatteryLifeTime     uint32
	BatteryFullLifeTime uint32
}

var procGetSystemPowerStatus = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetSystemPowerStatus")

func detect() string {
	flag := byte(batteryUnknown)
	var s systemPowerStatus
	if r, _, _ := procGetSystemPowerStatus.Call(uintptr(unsafe.Pointer(&s))); r != 0 {
		flag = s.BatteryFlag
	}
	manufacturer, product := biosStrings()
	return windowsKind(flag, windows.RtlGetVersion().ProductType, manufacturer, product)
}

// biosStrings reads the SMBIOS system manufacturer and product name Windows copies into the registry.
func biosStrings() (manufacturer, product string) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `HARDWARE\DESCRIPTION\System\BIOS`, registry.QUERY_VALUE)
	if err != nil {
		return "", ""
	}
	defer k.Close()
	manufacturer, _, _ = k.GetStringValue("SystemManufacturer")
	product, _, _ = k.GetStringValue("SystemProductName")
	return manufacturer, product
}
