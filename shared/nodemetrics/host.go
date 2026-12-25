package nodemetrics

import (
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// HostUsage is what pbh says about the whole machine it runs on, in percent of the machine's capacity. Only machines
// Paperboat itself runs send it.
type HostUsage struct {
	CPU    *int           `json:"cpu,omitempty"` // none in a process's first sample: it is the change since the previous one
	Memory int            `json:"memory"`
	Files  int            `json:"files"`
	Disks  map[string]int `json:"disks"`

	// The same in bytes, for a machine of a self-hosted installation; not part of a node's usage.
	MemoryUsed, MemoryTotal uint64               `json:"-"`
	DiskBytes               map[string]DiskBytes `json:"-"`
}

// DiskBytes is one filesystem. Total leaves out what is kept for root, as df does.
type DiskBytes struct{ Used, Total uint64 }

const maxDisks = 8

var mountName = regexp.MustCompile(`^/[A-Za-z0-9_./-]{0,63}$`)

// Validate bounds usage received from a node.
func (u HostUsage) Validate() error {
	percents := []int{u.Memory, u.Files}
	if u.CPU != nil {
		percents = append(percents, *u.CPU)
	}
	if len(u.Disks) > maxDisks {
		return errors.New("too many disks")
	}
	for mount, percent := range u.Disks {
		if !mountName.MatchString(mount) {
			return errors.New("a disk name is invalid")
		}
		percents = append(percents, percent)
	}
	for _, percent := range percents {
		if percent < 0 || percent > 100 {
			return errors.New("usage must be between 0 and 100 percent")
		}
	}
	return nil
}

// HostSampler reads this machine's usage (Linux). It keeps the previous CPU counters, so use one for the life of a process.
type HostSampler struct{ total, idle uint64 }

func percentOf(part, whole uint64) int {
	if whole == 0 {
		return 0
	}
	return int(math.Ceil(100 * float64(min(part, whole)) / float64(whole)))
}

// cpu is the busy share since the previous call, or nil when there is none to compare with.
func (s *HostSampler) cpu(stat string) (*int, error) {
	line, _, _ := strings.Cut(stat, "\n")
	fields := strings.Fields(line)
	if len(fields) < 9 || fields[0] != "cpu" {
		return nil, errors.New("malformed /proc/stat")
	}
	var total, idle uint64
	for i, field := range fields[1:9] { // guest and guest_nice are already in user and nice
		n, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return nil, err
		}
		total += n
		if i == 3 || i == 4 { // idle, iowait
			idle += n
		}
	}
	before := *s
	s.total, s.idle = total, idle
	if before.total == 0 || total <= before.total || idle < before.idle || idle-before.idle > total-before.total {
		return nil, nil
	}
	all := total - before.total
	busy := percentOf(all-(idle-before.idle), all)
	return &busy, nil
}

// parseMemory is the used and total memory in bytes.
func parseMemory(meminfo string) (used, total uint64, err error) {
	value := map[string]uint64{}
	for line := range strings.Lines(meminfo) {
		if fields := strings.Fields(line); len(fields) >= 2 {
			value[fields[0]], _ = strconv.ParseUint(fields[1], 10, 64)
		}
	}
	all, available := value["MemTotal:"], value["MemAvailable:"]
	if all == 0 || available > all {
		return 0, 0, errors.New("malformed /proc/meminfo")
	}
	return (all - available) * 1024, all * 1024, nil // meminfo counts in KiB
}

func parseFiles(fileNr string) (int, error) {
	fields := strings.Fields(fileNr)
	if len(fields) != 3 {
		return 0, errors.New("malformed file-nr")
	}
	used, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil {
		return 0, err
	}
	maximum, err := strconv.ParseUint(fields[2], 10, 64)
	return percentOf(used, maximum), err
}

// parseMounts returns the mount point of every disk filesystem: each block device once, at its shortest path, so bind
// mounts of it do not count again.
func parseMounts(mountinfo string) []string {
	byDevice := map[string]string{}
	var devices []string
	for line := range strings.Lines(mountinfo) {
		left, right, ok := strings.Cut(line, " - ")
		mount, filesystem := strings.Fields(left), strings.Fields(right)
		if !ok || len(mount) < 5 || len(filesystem) < 2 || !mountName.MatchString(mount[4]) {
			continue
		}
		device := filesystem[1]
		if !strings.HasPrefix(device, "/dev/") || strings.HasPrefix(device, "/dev/loop") || filesystem[0] == "vfat" || filesystem[0] == "squashfs" {
			continue
		}
		known, seen := byDevice[device]
		if !seen {
			devices = append(devices, device)
		}
		if !seen || len(mount[4]) < len(known) {
			byDevice[device] = mount[4]
		}
	}
	var out []string
	for _, device := range devices[:min(len(devices), maxDisks)] {
		out = append(out, byDevice[device])
	}
	return out
}
