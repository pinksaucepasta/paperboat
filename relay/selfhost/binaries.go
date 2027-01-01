package selfhost

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
)

// RunBinaries is a node without Docker: the installation supervisor pbh runs, with the paperboat-edge and paperboat-relay in
// binaries as its children. It initializes the installation in dir, writes a claim code to claim.json until it is claimed, and
// runs until ctx ends. Started again on a claimed installation it only runs. The end-to-end tests and `make dev` start their
// node with it.
func RunBinaries(ctx context.Context, dir, binaries string, config Config, output io.Writer) error {
	if err := Initialize(dir, config); err != nil {
		return fmt.Errorf("initialize the node: %w", err)
	}
	ready, err := RuntimeReady(dir)
	if err != nil {
		return fmt.Errorf("check the node: %w", err)
	}
	if !ready {
		code, address, _, err := CreateCode(dir)
		if err != nil {
			return fmt.Errorf("create the claim code: %w", err)
		}
		raw, err := json.Marshal(map[string]string{"code": code, "address": address})
		if err != nil {
			return err
		}
		if err := writeFile(filepath.Join(dir, "claim.json"), raw); err != nil {
			return fmt.Errorf("write the claim code: %w", err)
		}
	}
	if err := RunWithLauncher(ctx, dir, binaryLauncher{directory: binaries}, output, nil, nil); err != nil && ctx.Err() == nil {
		return fmt.Errorf("run the node: %w", err)
	}
	return nil
}
