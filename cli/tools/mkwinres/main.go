// Command mkwinres writes the Windows resource objects linked into pb.exe and the menu bar app Paperboat.exe: the
// long-path manifest and the version information that Windows shows in permission and system dialogs ("Paperboat",
// not "pb"); for the app also its icon and per-monitor DPI awareness, so the notification area icon is drawn sharp at
// every scale instead of a stretched 16 px one.
// Reference: tailscale cmd/mkmanifest (winres), netbird release.yml goversioninfo step.
package main

import (
	"flag"
	"fmt"
	"image"
	"io"
	"os"

	"github.com/tc-hib/winres"
	"github.com/tc-hib/winres/version"

	"github.com/pinksaucepasta/paperboat/cli/internal/tray"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

const product = "Paperboat"

var numericVersion = lazyre.New(`^[0-9]+(\.[0-9]+){0,3}$`)

// executable names one resource object's program.
type executable struct {
	internal, original string
	tray               bool // the menu bar app: icon and DPI awareness
}

var (
	pbExecutable   = executable{internal: "pb", original: "pb.exe"}
	trayExecutable = executable{internal: "Paperboat", original: "Paperboat.exe", tray: true}
)

func resources(release string, program executable) (*winres.ResourceSet, error) {
	var vi version.Info
	// Dev builds ("dev-abc123") have no numeric version; the string fields still carry it.
	fileVersion := "0.0.0.0"
	if numericVersion.MatchString(release) {
		fileVersion = release
	}
	vi.SetFileVersion(fileVersion)
	vi.SetProductVersion(fileVersion)
	for key, value := range map[string]string{
		version.FileDescription:  product,
		version.ProductName:      product,
		version.CompanyName:      product,
		version.InternalName:     program.internal,
		version.OriginalFilename: program.original,
		version.ProductVersion:   release,
	} {
		if err := vi.Set(version.LangDefault, key, value); err != nil {
			return nil, fmt.Errorf("set version field %s: %w", key, err)
		}
	}
	rs := &winres.ResourceSet{}
	manifest := winres.AppManifest{LongPathAware: true}
	if program.tray {
		manifest.DPIAwareness = winres.DPIPerMonitorV2
		var images []image.Image
		for _, size := range []int{16, 20, 24, 32, 40, 48, 64, 256} {
			images = append(images, tray.AppIcon(size))
		}
		icon, err := winres.NewIconFromImages(images)
		if err != nil {
			return nil, fmt.Errorf("make the app icon: %w", err)
		}
		if err := rs.SetIcon(winres.ID(1), icon); err != nil {
			return nil, fmt.Errorf("set the app icon: %w", err)
		}
	}
	rs.SetManifest(manifest)
	rs.SetVersionInfo(vi)
	return rs, nil
}

func write(w io.Writer, release string, arch winres.Arch) error {
	return writeFor(w, release, arch, pbExecutable)
}

func writeFor(w io.Writer, release string, arch winres.Arch, program executable) error {
	rs, err := resources(release, program)
	if err != nil {
		return err
	}
	return rs.WriteObject(w, arch)
}

func main() {
	release := flag.String("version", "", "release version, e.g. 2026.11.09.7 (empty: 0.0.0.0)")
	arch := flag.String("arch", "", "amd64 or arm64")
	out := flag.String("out", "", "output .syso path")
	forTray := flag.Bool("tray", false, "the menu bar app (Paperboat.exe) instead of pb.exe")
	flag.Parse()
	program := pbExecutable
	if *forTray {
		program = trayExecutable
	}
	archs := map[string]winres.Arch{"amd64": winres.ArchAMD64, "arm64": winres.ArchARM64}
	a, ok := archs[*arch]
	if !ok || *out == "" {
		fmt.Fprintln(os.Stderr, "usage: mkwinres [-tray] -arch amd64|arm64 -out FILE [-version VERSION]")
		os.Exit(2)
	}
	f, err := os.Create(*out)
	if err == nil {
		err = writeFor(f, *release, a, program)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "mkwinres:", err)
		os.Exit(1)
	}
}
