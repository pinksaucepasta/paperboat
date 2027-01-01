//go:build !windows

package main

import (
	"context"
	"os"
	"time"

	"github.com/spf13/cobra"
)

// runAccountStep runs the account step as the recorded login user; ran is false when this process is not root or root is
// that user.
var runAccountStep = func(command *cobra.Command) (output []byte, ran bool, err error) {
	account, ok := serverRecordLoginUser()
	if !ok {
		return nil, false, nil
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, true, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(command.Context()), time.Minute)
	defer cancel()
	child := loginUserStep(ctx, actionContext(command, nil), executable, account, accountStepName)
	environment, _ := accountEnvironment(command)
	child.Env = append(child.Env, environment...)
	child.WaitDelay = 2 * time.Second
	output, err = child.Output()
	return output, true, err
}
