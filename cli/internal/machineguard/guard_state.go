//go:build linux || darwin || windows

package machineguard

import (
	"errors"
	"io"
	"os"
	"time"
)

const (
	localCARenewalWindow = 30 * 24 * time.Hour
	maxGuardState        = 64 << 10
)

func readGuardState(path, name string, validate func(string, string, os.FileInfo) error) (data []byte, resultErr error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxGuardState {
		return nil, errors.New("unsafe machine guard state; preserved")
	}
	if err := validate(path, name, info); err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { resultErr = errors.Join(resultErr, file.Close()) }()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("machine guard state changed while opening; preserved")
	}
	data, err = io.ReadAll(io.LimitReader(file, maxGuardState+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxGuardState {
		return nil, errors.New("oversized machine guard state; preserved")
	}
	return data, nil
}
