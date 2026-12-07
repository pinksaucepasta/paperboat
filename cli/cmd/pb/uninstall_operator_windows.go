//go:build windows

package main

import "github.com/spf13/cobra"

// uninstallAccount: Windows removes the operator's files through its own elevated cleanup helper.
type uninstallAccount struct{}

func findUninstallOperator() *uninstallAccount { return nil }

func lookupUninstallAccount(int) *uninstallAccount { return nil }

func (uninstallAccount) enter() func() { return func() {} }

func removeServerRecordAsOperator(*cobra.Command, uninstallAccount) string { return "" }

func removeOperatorState(*cobra.Command, uninstallAccount, []string) error { return nil }
