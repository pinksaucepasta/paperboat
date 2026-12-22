package machineservices

import (
	"context"
	"strconv"
	"strings"
)

// ListenerNames names the programs LISTENing on ports, for a person choosing one of them. A port whose
// program cannot be read is left out.
func ListenerNames(ctx context.Context, ports []uint16) map[uint16]string {
	if len(ports) > maxListenerOwners {
		ports = ports[:maxListenerOwners]
	}
	return listenerNames(ctx, ports)
}

// parseLsofNames reads `lsof -Fcn`: a "c<command>" line, then an "n<host>:<port>" line per socket of it.
func parseLsofNames(data []byte) map[uint16]string {
	names := map[uint16]string{}
	program := ""
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		switch line[0] {
		case 'c':
			program = line[1:]
		case 'n':
			port, err := strconv.ParseUint(line[strings.LastIndex(line, ":")+1:], 10, 16)
			if err == nil && names[uint16(port)] == "" {
				names[uint16(port)] = program
			}
		}
	}
	return names
}
