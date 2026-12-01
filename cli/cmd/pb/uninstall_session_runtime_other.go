//go:build !linux

package main

func removeSessionOwnerRuntime(int, func(string) string, string) error { return nil }
