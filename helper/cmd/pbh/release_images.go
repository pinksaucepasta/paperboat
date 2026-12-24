package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
)

// releaseImagesFile is this pbh's own image list, installed beside it from the signed package. A variable so tests use their own.
var releaseImagesFile = filepath.Join(defaultBinaries, releaseindex.ImagesFile)

// releaseImages fills every image that no flag named from this release's list, so what runs is exactly what the release signed.
// A pbh built without a package has no list: the caller refuses the image that is still missing.
func releaseImages(images map[string]*string) error {
	missing := false
	for _, image := range images {
		missing = missing || *image == ""
	}
	if !missing {
		return nil
	}
	list, err := readReleaseImages()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for part, image := range images {
		if *image == "" {
			*image = list.Images[part]
		}
	}
	return nil
}

func readReleaseImages() (releaseindex.Images, error) {
	data, err := os.ReadFile(releaseImagesFile)
	if err != nil {
		return releaseindex.Images{}, err
	}
	list, err := releaseindex.ParseImages(data, version)
	if err != nil {
		return releaseindex.Images{}, withMessage(err.Error()+"; install pbh again with the release installer, nothing was changed", err)
	}
	return list, nil
}

// namedServerImage is the image PAPERBOAT_SERVER_IMAGE names, at the content this release signed for it; "" without the
// setting. The setting has no version, so an update moves it with everything else.
func namedServerImage(name string) (string, error) {
	if name == "" {
		return "", nil
	}
	list, err := readReleaseImages()
	if err != nil {
		return "", withMessage("this pbh has no list of images; install it with the release installer", err)
	}
	for _, part := range []string{"server", "server-ee"} {
		if ref := list.Images[part]; ref != "" && imageName(ref) == name {
			return ref, nil
		}
	}
	return "", commandError(fmt.Sprintf("%s: %s is not a server image of release %s; give its name without a version", installation.ServerImage, name, version))
}

// imageName is an image reference without its tag and digest.
func imageName(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	if colon := strings.LastIndex(ref, ":"); colon > strings.LastIndex(ref, "/") {
		ref = ref[:colon]
	}
	return ref
}
