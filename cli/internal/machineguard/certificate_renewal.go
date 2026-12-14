//go:build linux || darwin || windows

package machineguard

import (
	"errors"
	"io"
	"os"
	"time"
)

const localCARenewalWindow = 30 * 24 * time.Hour

func readRenewalFile(path, name string, validate func(string, string, os.FileInfo) error) (data []byte, resultErr error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return nil, errors.New("unsafe local CA renewal state; preserved")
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
		return nil, errors.New("renewal state changed while opening; preserved")
	}
	data, err = io.ReadAll(io.LimitReader(file, (64<<10)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > 64<<10 {
		return nil, errors.New("oversized local CA renewal state; preserved")
	}
	return data, nil
}
