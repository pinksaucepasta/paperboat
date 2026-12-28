package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
)

// releaseImagesFile is this pbh's own image list, installed beside it from the signed package. A variable so tests use their own.
var releaseImagesFile = filepath.Join(defaultBinaries, releaseindex.ImagesFile)

// releaseImages fills every image that no flag named from this release's list, so what runs is exactly what the release signed.
// An image that a flag names must be named by its content too: nothing signed says what a tag is.
func releaseImages(images map[string]*string) error {
	missing := false
	for part, image := range images {
		if *image != "" && !containers.Pinned(*image) {
			return commandError(fmt.Sprintf("the %s image %s is named by a tag, which can be moved. Name its content: NAME@sha256:DIGEST (sudo docker buildx imagetools inspect %s shows it), or for an image that is only on this machine its ID (sudo docker image inspect --format '{{.Id}}' %s)", part, *image, *image, *image))
		}
		missing = missing || *image == ""
	}
	if !missing {
		return nil
	}
	list, err := readReleaseImages()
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
		return releaseindex.Images{}, withMessage("this pbh has no list of its images beside it ("+releaseImagesFile+"); install pbh again with the release installer, nothing was changed", err)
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
		return "", err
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
