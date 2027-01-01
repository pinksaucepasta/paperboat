//go:build darwin

package machineguard

import "errors"

func programAt(string, socketTuple) (programRun, error) { return programRun{}, errors.ErrUnsupported }

func connectionsOf(programRun) ([]openConnection, error) { return nil, errors.ErrUnsupported }

func endConnections([]openConnection) {}
