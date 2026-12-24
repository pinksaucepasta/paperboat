package containers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// UpdateRefused is the server's answer to an update that cannot start: Code is update_running, update_not_ready or needs_short_stop.
type UpdateRefused struct{ Code, Message string }

func (e UpdateRefused) Error() string { return e.Message }

// AskUpdate tells the installation's server how this machine is and returns what it has to do now.
func (m Machine) AskUpdate(ctx context.Context, dir string, report installation.UpdateReport) (out installation.UpdateAnswer, err error) {
	return out, m.signed(ctx, dir, installation.UpdatePath, report, &out)
}

// StartUpdate starts the update of the whole installation, or reads how far it is when start.RunID is known already.
func (m Machine) StartUpdate(ctx context.Context, dir string, start installation.UpdateStart) (out installation.UpdateRun, err error) {
	return out, m.signed(ctx, dir, installation.UpdateStartPath, start, &out)
}

func (m Machine) signed(ctx context.Context, dir, path string, in, out any) error {
	client, err := m.Client(dir, 30*time.Second)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	payload, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(m.ServerURL, "/")+path, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	installation.Sign(req, m.ID, m.Key, payload)
	sent := sendReference(ctx, req)
	response, err := client.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20)) // a run names every machine
	if err != nil {
		return err
	}
	if response.StatusCode == http.StatusOK {
		if json.Unmarshal(body, &struct {
			Data any `json:"data"`
		}{out}) != nil {
			return errors.New("the server's answer about the update is invalid")
		}
		return nil
	}
	var refusal struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	_ = json.Unmarshal(body, &refusal)
	switch refusal.Error.Code {
	case "update_running", "update_not_ready", "needs_short_stop":
		return UpdateRefused{refusal.Error.Code, refusal.Error.Message}
	}
	return ResponseError{Step: "ask about the update", Status: response.StatusCode, SupportReference: answeredReference(response, sent), Message: refusal.Error.Message}
}

// What a second server needs beside what the present one uses: a new release may need more, and the machine must keep breathing.
const (
	memoryReserve = 200 << 20
	diskReserve   = 1 << 30
)

// ServerRoom measures whether a second server fits beside the serving one: its memory, and the disk for the new images.
func ServerRoom(ctx context.Context, dir string) (installation.Room, error) {
	var room installation.Room
	name := ServerContainer(dir, "server")
	used, err := docker(ctx, "stats", "--no-stream", "--format", "{{.MemUsage}}", name)
	if err != nil {
		return room, errors.New("read how much memory the server uses")
	}
	first, _, _ := strings.Cut(string(used), "/")
	memory, err := dockerSize(first)
	if err != nil {
		return room, err
	}
	room.MemoryNeeded = memory + memory/4 + memoryReserve
	info, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return room, err
	}
	for _, line := range strings.Split(string(info), "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "MemAvailable:" {
			kib, err := strconv.ParseUint(fields[1], 10, 54)
			if err != nil {
				return room, err
			}
			room.MemoryFree = kib << 10
		}
	}
	image, err := docker(ctx, "inspect", "--format", "{{.Image}}", name)
	if err != nil {
		return room, errors.New("find the server's image")
	}
	bytes, err := docker(ctx, "image", "inspect", "--format", "{{.Size}}", strings.TrimSpace(string(image)))
	if err != nil {
		return room, errors.New("read the size of the server's image")
	}
	size, err := strconv.ParseUint(strings.TrimSpace(string(bytes)), 10, 60)
	if err != nil {
		return room, errors.New("read the size of the server's image")
	}
	room.DiskNeeded = 2*size + diskReserve // what is downloaded and what is unpacked from it
	root, err := docker(ctx, "info", "--format", "{{.DockerRootDir}}")
	if err != nil {
		return room, errors.New("find where Docker keeps images")
	}
	_, room.DiskFree, err = diskSpace(strings.TrimSpace(string(root)))
	return room, err
}

// dockerSize reads a size as docker stats prints it, such as 123.4MiB.
func dockerSize(text string) (uint64, error) {
	text = strings.TrimSpace(text)
	number := strings.TrimRight(text, "BKMGTikmgt")
	value, err := strconv.ParseFloat(number, 64)
	unit, known := map[string]float64{"B": 1, "KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30, "TiB": 1 << 40}[text[len(number):]]
	if err != nil || !known || value < 0 {
		return 0, fmt.Errorf("docker gave a memory size that cannot be read: %q", text)
	}
	return uint64(value * unit), nil
}

// ImageOffered asks the registry whether it has image, without fetching it.
func ImageOffered(ctx context.Context, image string, login *RegistryLogin) error {
	return login.run(ctx, image, "manifest", "inspect", image)
}
