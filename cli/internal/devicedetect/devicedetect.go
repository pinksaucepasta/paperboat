// Package devicedetect names the kind of machine the daemon runs on (a shared/devicetype id), so the console
// and the app can draw the right icon without the user saying so. It never guesses: when the signals do not
// settle it, the answer is "" and the server shows the machine as unknown (the user can override it there).
//
// The decisions are pure functions over file contents or command output (below, and in winprobe.go) so each OS
// has fixture tests; detect_<os>.go only reads the host. No PowerShell/WMI and no console windows: Windows
// uses syscalls and the registry only.
//
// Prior art, copied: ~/ref/t3code/apps/server/src/environment/ServerEnvironmentMachine.ts (DMI_CHASSIS_KINDS,
// VIRTUALIZATION_MARKERS, machineKindFromAppleProductName, machineKindFromDmi, detectDarwinMachineKind,
// detectLinuxMachineKind: same tables, same order). Added here: single-board computers from the devicetree
// (tailscale hostinfo/hostinfo_linux.go deviceModelLinux reads the same file) and the Windows side.
package devicedetect

import (
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/devicetype"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

// Detect returns a devicetype id, or "" when the type is not known. Phone is never detected.
func Detect() string {
	if t := detect(); devicetype.Valid(t) {
		return t
	}
	return ""
}

// chassisKinds is SMBIOS 3.x System Enclosure types (table 17), as in T3 Code's DMI_CHASSIS_KINDS.
var chassisKinds = map[int]string{
	3: devicetype.Desktop, 4: devicetype.Desktop, 5: devicetype.Desktop, 6: devicetype.Desktop, 7: devicetype.Desktop,
	8: devicetype.Laptop, 9: devicetype.Laptop, 10: devicetype.Laptop, 13: devicetype.Desktop, 14: devicetype.Laptop,
	15: devicetype.Desktop, 16: devicetype.Desktop,
	17: devicetype.Server, 18: devicetype.Server, 19: devicetype.Server, 20: devicetype.Server, 21: devicetype.Server,
	22: devicetype.Server, 23: devicetype.Server, 24: devicetype.Server, 28: devicetype.Server,
	31: devicetype.Laptop, 32: devicetype.Laptop, 35: devicetype.Desktop,
}

// virtualizationMarkers are T3 Code's VIRTUALIZATION_MARKERS: VMs read as cloud regardless of chassis. Hyper-V is
// matched by its product ("virtual machine"), since Surface shares its vendor.
var virtualizationMarkers = []string{
	"qemu", "kvm", "bochs", "vmware", "virtualbox", "innotek", "xen", "parallels", "amazon ec2",
	"google compute engine", "digitalocean", "hetzner", "linode", "vultr", "scaleway", "openstack", "cloud",
	"virtual machine",
}

// isVM reports whether a vendor and product string (joined) name a hypervisor or cloud.
func isVM(vendor, product string) bool {
	s := strings.ToLower(vendor + " " + product)
	for _, m := range virtualizationMarkers {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

// appleKind is T3 Code's machineKindFromAppleProductName.
func appleKind(name string) string {
	n := strings.ToLower(strings.Join(strings.Fields(name), ""))
	switch {
	case strings.HasPrefix(n, "macmini"):
		return devicetype.MacMini
	case strings.HasPrefix(n, "macstudio"):
		return devicetype.MacStudio
	case strings.HasPrefix(n, "macbook"):
		return devicetype.Laptop
	case strings.HasPrefix(n, "imac"), strings.HasPrefix(n, "macpro"):
		return devicetype.Desktop
	}
	return ""
}

var ioregProductNameRE = lazyre.New(`"product-name"\s*=\s*<"([^"]+)">`)

// ioregProductName extracts the marketing name Apple silicon exposes in `ioreg -rd1 -n product`.
func ioregProductName(out string) string {
	if m := ioregProductNameRE.FindStringSubmatch(out); m != nil {
		return m[1]
	}
	return ""
}

// dmiKind is T3 Code's machineKindFromDmi: virtualization, then Apple product names, then the chassis type.
func dmiKind(chassisType, sysVendor, productName string) string {
	if isVM(sysVendor, productName) {
		return devicetype.Cloud
	}
	if k := appleKind(productName); k != "" {
		return k
	}
	n, err := strconv.Atoi(strings.TrimSpace(chassisType))
	if err != nil {
		return ""
	}
	return chassisKinds[n]
}

// linuxKind is T3 Code's detectLinuxMachineKind with single-board computers first: a Raspberry Pi has no DMI.
// WSL is "linux" before DMI, because WSL 2 presents as a Hyper-V VM there.
func linuxKind(kernelRelease, deviceTreeModel, chassisType, sysVendor, productName string) string {
	if isSBC(deviceTreeModel) {
		return devicetype.RaspberryPi
	}
	if strings.Contains(strings.ToLower(kernelRelease), "microsoft") {
		return devicetype.Linux
	}
	return dmiKind(chassisType, sysVendor, productName)
}

// sbcModels are lowercase parts of /proc/device-tree/model for single-board computers. The id list has one
// type for them (raspberry-pi), so every board here maps to it. A device tree alone is not enough: ARM laptops,
// phones and Apple Silicon Linux have one too.
var sbcModels = []string{
	"raspberry pi", "orange pi", "orangepi", "banana pi", "bananapi", "nanopi", "rock pi", "rock 5", "rockpro64",
	"radxa", "odroid", "beaglebone", "beagleboard", "beaglev", "jetson", "khadas", "pine64", "libre computer",
	"cubieboard", "milk-v", "visionfive",
}

// isSBC reads the model with the trailing NUL the real file has.
func isSBC(model string) bool {
	model = strings.ToLower(strings.Trim(model, "\x00\r\n\t "))
	for _, m := range sbcModels {
		if strings.Contains(model, m) {
			return true
		}
	}
	return false
}
