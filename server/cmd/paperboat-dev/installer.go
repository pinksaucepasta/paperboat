package main

import (
	"context"
	_ "embed"
	"net/http"
	"slices"
	"strings"
	"sync"
)

var (
	//go:embed install.sh
	installSh string
	//go:embed install.ps1
	installPs1 string
)

// installer answers the install commands that the console, pb and recipes show: a checkout has no release, so they get its own pb.
type installer struct {
	address string
	binary  func(goos, goarch string) (string, error) // the path of pb for that platform
}

// serve reports whether the request, to the API's name, was for the installer. A browser at / gets the server's answer.
func (i *installer) serve(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if r.URL.Path == "/" {
		script, agent := installSh, r.UserAgent()
		if strings.Contains(agent, "PowerShell") {
			script = installPs1
		} else if !strings.HasPrefix(agent, "curl/") {
			return false
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(strings.ReplaceAll(script, "{{server}}", i.address)))
		return true
	}
	platform := strings.TrimPrefix(r.URL.Path, "/pb-")
	if !slices.Contains([]string{"linux-amd64", "linux-arm64", "darwin-arm64", "windows-amd64", "windows-arm64"}, platform) {
		return false
	}
	goos, goarch, _ := strings.Cut(platform, "-")
	file, err := i.binary(goos, goarch)
	if err != nil {
		say("pb", "%v", err)
		http.Error(w, "pb does not build for "+platform+": make dev-logs says why.", http.StatusInternalServerError)
		return true
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, file)
	return true
}

// pbFor builds pb for a platform when it is first asked for, and again once the source changed; make start keeps its build.
func (s *settings) pbFor(ctx context.Context) func(goos, goarch string) (string, error) {
	var building sync.Mutex // one build at a time
	built := map[string]uint64{}
	return func(goos, goarch string) (string, error) {
		building.Lock()
		defer building.Unlock()
		pb := *s.groups()[2]
		one := pb.programs[0]
		one.file, one.environment = "pb-"+goos+"-"+goarch, []string{"GOOS=" + goos, "GOARCH=" + goarch}
		pb.programs = []program{one}
		last, found := built[one.file]
		if found && s.built {
			return s.bin(one.file), nil
		}
		now, err := s.source(&pb)
		if err != nil {
			return "", err
		}
		if !found || now != last {
			if _, err := s.build(ctx, &pb); err != nil {
				return "", err
			}
			built[one.file] = now
		}
		return s.bin(one.file), nil
	}
}
