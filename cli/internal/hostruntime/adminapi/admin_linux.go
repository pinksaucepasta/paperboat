//go:build linux

package adminapi

// platformInAdminGroup: Linux has no group that means administrator to Paperboat; only root is.
func platformInAdminGroup(int) bool { return false }
