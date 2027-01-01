package main

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/devstack"
)

// group is what is built from the same directories and restarted together.
type group struct {
	name     string
	modules  []string
	programs []program
	changed  func()
	built    uint64 // the state of the source of the last build
	waiting  uint64 // a newer state, built once it stays the same for one look
}

type program struct {
	module, pkg, file, flags string
	environment              []string
}

func (s *settings) groups() []*group {
	commit := strings.Repeat("0", 40)
	if out, err := exec.Command("git", "-C", s.root, "rev-parse", "HEAD").Output(); err == nil {
		commit = strings.TrimSpace(string(out))
	}
	pb := program{module: "cli", pkg: "./cmd/pb", file: "pb", flags: devstack.PBFlags(devVersion, commit, s.api())}
	pbs := []program{pb}
	if runtime.GOOS != "linux" {
		pb.file, pb.environment = "pb-linux", []string{"GOOS=linux"}
		pbs = append(pbs, pb)
	}
	// The server, edge and relay say the same version as pb and the machine's report.
	const server = "-X github.com/pinksaucepasta/paperboat/server/internal/buildinfo.Version=" + devVersion
	const node = "-X main.version=" + devVersion
	groups := []*group{
		{name: "server", modules: []string{"server", "shared"}, programs: []program{{module: "server", pkg: "./cmd/paperboat-dev", file: "paperboat-dev-server", flags: server}}},
		{name: "node", modules: []string{"edge", "relay", "helper", "shared"}, programs: []program{
			{module: "edge", pkg: "./cmd/paperboat-edge", file: "paperboat-edge", flags: node}, {module: "relay", pkg: "./cmd/paperboat-relay", file: "paperboat-relay", flags: node},
			{module: "helper", pkg: "./cmd/paperboat-dev-node", file: "paperboat-dev-node"}}},
		{name: "pb", modules: []string{"cli", "shared"}, programs: pbs},
		{name: "services", modules: []string{"helper", "shared"}, programs: []program{{module: "helper", pkg: "./cmd/paperboat-dev-services", file: "paperboat-dev-services"}}},
	}
	if s.built {
		for _, g := range groups {
			for i := range g.programs {
				g.programs[i].flags += " -s -w" // as the release builds
			}
		}
	}
	return groups
}

func (s *settings) bin(file string) string { return filepath.Join(s.dir, "bin", file) }

// build builds the group and puts the new programs in place, all or none. It reports whether one differs from before.
func (s *settings) build(ctx context.Context, g *group) (bool, error) {
	fresh := filepath.Join(s.dir, "bin", "new")
	if err := os.MkdirAll(fresh, 0o700); err != nil {
		return false, err
	}
	failed := make([]error, len(g.programs))
	var all sync.WaitGroup
	for i, p := range g.programs {
		all.Go(func() {
			failed[i] = devstack.Build(ctx, s.root, p.module, p.pkg, filepath.Join(fresh, p.file), p.flags, p.environment...)
		})
	}
	all.Wait()
	if err := errors.Join(failed...); err != nil {
		return false, err
	}
	changed := false
	for _, p := range g.programs {
		if fingerprint(filepath.Join(fresh, p.file)) == fingerprint(s.bin(p.file)) {
			continue
		}
		if err := os.Rename(filepath.Join(fresh, p.file), s.bin(p.file)); err != nil {
			return false, err
		}
		changed = true
	}
	return changed, nil
}

// buildPage builds the console or the admin panel, unless its last build is of the same source.
func (s *settings) buildPage(ctx context.Context, name string, modules ...string) error {
	now, err := s.source(&group{modules: append(modules, name, "packages", "bun.lock")})
	if err != nil {
		return err
	}
	source := fmt.Sprint(now)
	last := filepath.Join(s.root, name, ".next")
	stamp := filepath.Join(last, "paperboat-source")
	if built, err := os.ReadFile(stamp); err == nil && string(built) == source {
		return nil
	}
	if err := os.RemoveAll(last); err != nil { // types the build before left there can fail this one
		return err
	}
	began := time.Now()
	cmd := exec.CommandContext(ctx, "bun", "--bun", "run", "build") // with the console's WebAssembly (prebuild)
	cmd.Dir, cmd.Env = filepath.Join(s.root, name), environment("NEXT_TELEMETRY_DISABLED=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("build the %s: %w\n%s", name, err, out)
	}
	say(name, "built in %s", time.Since(began).Round(100*time.Millisecond))
	return os.WriteFile(stamp, []byte(source), 0o600)
}

// watch rebuilds a group when its source changes, until ctx ends.
func (s *settings) watch(ctx context.Context, groups []*group) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
		for _, g := range groups {
			now, err := s.source(g)
			if err != nil || now == g.built { // an error is a file that went while we looked
				g.waiting = g.built
				continue
			}
			if now != g.waiting {
				g.waiting = now
				continue
			}
			g.built = now
			began := time.Now()
			changed, err := s.build(ctx, g)
			switch {
			case ctx.Err() != nil:
				return
			case err != nil:
				say(g.name, "does not build; what ran before goes on running")
				say(g.name, "%v", err)
			case changed:
				say(g.name, "built again in %s", time.Since(began).Round(100*time.Millisecond))
				g.changed()
			}
		}
	}
}

// source is one number for the names, sizes and times of the files the group is built from.
func (s *settings) source(g *group) (uint64, error) {
	sum := fnv.New64a()
	for _, module := range g.modules {
		if err := filepath.WalkDir(filepath.Join(s.root, module), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if strings.HasPrefix(entry.Name(), ".") || slices.Contains([]string{"docs", "node_modules", "testdata"}, entry.Name()) {
					return filepath.SkipDir
				}
				return nil
			}
			made := []string{ // by the page builds
				"browserterminal.wasm", "environment-vault.wasm", "wasm_exec.js", "next-env.d.ts", "third-party-notices.txt", "third-party-notices-go.txt",
			}
			if strings.HasSuffix(path, "_test.go") || strings.HasPrefix(entry.Name(), ".") || slices.Contains(made, entry.Name()) {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(sum, path, info.Size(), info.ModTime().UnixNano())
			return err
		}); err != nil {
			return 0, err
		}
	}
	return sum.Sum64(), nil
}
