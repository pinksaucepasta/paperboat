package lanscan

import (
	"fmt"
	"net/netip"
	"os"
)

func defaultGateways() ([]netip.Addr, error) {
	file, err := os.Open("/proc/net/route")
	if err != nil {
		return nil, fmt.Errorf("open the route table: %w", err)
	}
	defer file.Close()
	return parseProcRoute(file), nil
}
