package main

import (
	"errors"
	"os"
	"path/filepath"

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
	data, err := os.ReadFile(releaseImagesFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	list, err := releaseindex.ParseImages(data, version)
	if err != nil {
		return withMessage(err.Error()+"; install pbh again with the release installer, nothing was changed", err)
	}
	for part, image := range images {
		if *image == "" {
			*image = list.Images[part]
		}
	}
	return nil
}
