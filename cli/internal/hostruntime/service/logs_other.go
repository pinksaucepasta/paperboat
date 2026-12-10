//go:build !darwin

package service

func prepareNativeServiceLogs(Config, []byte) error { return nil }

func RemoveRetiredGenerationLog(string, int) error { return nil }
