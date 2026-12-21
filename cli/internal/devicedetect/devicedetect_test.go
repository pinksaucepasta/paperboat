package devicedetect

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/devicetype"
)

func TestDeviceDetectOnlyKnownIDs(t *testing.T) {
	if got := Detect(); got != "" && !devicetype.Valid(got) {
		t.Fatalf("Detect() = %q, want \"\" or a devicetype id", got)
	}
}

func TestDeviceDetectLinux(t *testing.T) {
	tests := []struct {
		name                                         string
		kernel, tree, chassis, vendor, product, want string
	}{
		{"raspberry pi with the file's trailing NUL", "6.1.0", "Raspberry Pi 4 Model B Rev 1.2\x00", "", "", "", devicetype.RaspberryPi},
		{"other single-board computer", "6.1.0", "Orange Pi 5 Plus\x00", "", "", "", devicetype.RaspberryPi},
		{"arm laptop device tree is not a board", "6.8.0", "Microsoft Surface Pro 11\x00", "10", "", "", devicetype.Laptop},
		{"wsl before dmi", "5.15.153.1-microsoft-standard-WSL2", "", "3", "Microsoft Corporation", "Virtual Machine", devicetype.Linux},
		{"hyper-v guest", "6.8.0", "", "3", "Microsoft Corporation", "Virtual Machine", devicetype.Cloud},
		{"qemu guest reports chassis other", "6.8.0", "", "1", "QEMU", "Standard PC (Q35 + ICH9, 2009)", devicetype.Cloud},
		{"ec2", "6.8.0", "", "1", "Amazon EC2", "t3.micro", devicetype.Cloud},
		{"gce", "6.8.0", "", "1", "Google", "Google Compute Engine", devicetype.Cloud},
		{"hetzner", "6.8.0", "", "1", "Hetzner", "vServer", devicetype.Cloud},
		{"laptop", "6.8.0", "", "10", "LENOVO", "21HD", devicetype.Laptop},
		{"surface is not a VM", "6.8.0", "", "9", "Microsoft Corporation", "Surface Laptop 5", devicetype.Laptop},
		{"tower", "6.8.0", "", "7\n", "Dell Inc.", "OptiPlex 7090", devicetype.Desktop},
		{"all in one", "6.8.0", "", "13", "HP", "EliteOne", devicetype.Desktop},
		{"rack server", "6.8.0", "", "23", "Supermicro", "SYS-1029P", devicetype.Server},
		{"mac mini running linux", "6.8.0", "", "", "Apple Inc.", "Macmini8,1", devicetype.MacMini},
		{"chassis other", "6.8.0", "", "1", "ACME", "box", ""},
		{"no information", "6.8.0", "", "", "", "", ""},
		{"not a number", "6.8.0", "", "Desktop", "ACME", "box", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := linuxKind(tt.kernel, tt.tree, tt.chassis, tt.vendor, tt.product); got != tt.want {
				t.Fatalf("linuxKind = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDeviceDetectMac(t *testing.T) {
	tests := []struct{ name, product, want string }{
		{"mac mini", "Mac mini", devicetype.MacMini},
		{"mac studio", "Mac Studio", devicetype.MacStudio},
		{"macbook air", "MacBook Air", devicetype.Laptop},
		{"intel hw.model macbook pro", "MacBookPro16,1", devicetype.Laptop},
		{"intel hw.model mini", "Macmini8,1", devicetype.MacMini},
		{"imac", "iMac20,1", devicetype.Desktop},
		{"mac pro", "MacPro7,1", devicetype.Desktop},
		{"apple silicon id says nothing", "Mac14,2", ""},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := appleKind(tt.product); got != tt.want {
				t.Fatalf("appleKind(%q) = %q, want %q", tt.product, got, tt.want)
			}
		})
	}
	out := "+-o product  <class IOPlatformExpertDevice>\n    {\n      \"product-name\" = <\"MacBook Air\">\n    }\n"
	if got := ioregProductName(out); got != "MacBook Air" {
		t.Fatalf("ioregProductName = %q", got)
	}
	if got := ioregProductName("no such node"); got != "" {
		t.Fatalf("ioregProductName(no match) = %q", got)
	}
}

func TestDeviceDetectWindows(t *testing.T) {
	tests := []struct {
		name                  string
		battery, productType  byte
		manufacturer, product string
		want                  string
	}{
		{"laptop on battery", 1, 1, "LENOVO", "21HD", devicetype.Laptop},
		{"laptop charging", 9, 1, "Dell Inc.", "XPS 13", devicetype.Laptop},
		{"desktop", 128, 1, "Dell Inc.", "OptiPlex", devicetype.Desktop},
		{"server sku", 128, 3, "Dell Inc.", "PowerEdge R650", devicetype.Server},
		{"domain controller", 128, 2, "HP", "ProLiant", devicetype.Server},
		{"unknown battery status", 255, 1, "ACME", "box", ""},
		{"hyper-v guest", 128, 1, "Microsoft Corporation", "Virtual Machine", devicetype.Cloud},
		{"vmware guest", 128, 3, "VMware, Inc.", "VMware7,1", devicetype.Cloud},
		{"surface is not a VM", 1, 1, "Microsoft Corporation", "Surface Laptop 5", devicetype.Laptop},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := windowsKind(tt.battery, tt.productType, tt.manufacturer, tt.product); got != tt.want {
				t.Fatalf("windowsKind = %q, want %q", got, tt.want)
			}
		})
	}
}
