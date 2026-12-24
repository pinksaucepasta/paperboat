package nodemetrics

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
)

func TestHostCPUIsTheChangeSinceThePreviousSample(t *testing.T) {
	var s HostSampler
	for i, step := range []struct {
		stat string
		want string
	}{
		{"cpu  100 0 100 700 100 0 0 0 50 0\ncpu0 1 1 1 1", "none"},
		{"cpu  130 0 120 730 120 0 0 0 60 0\n", "50"}, // 100 ticks passed, 50 of them idle or waiting for the disk
		{"cpu  1 0 1 7 1 0 0 0 0 0\n", "none"},        // the counters started again
	} {
		cpu, err := s.cpu(step.stat)
		got := "none"
		if cpu != nil {
			got = fmt.Sprint(*cpu)
		}
		if err != nil || got != step.want {
			t.Fatalf("step %d: %s, %v; want %s", i, got, err, step.want)
		}
	}
	if _, err := s.cpu("cpu 1 2"); err == nil {
		t.Fatal("a short line was accepted")
	}
}

func TestHostMemoryFilesAndMounts(t *testing.T) {
	if used, total, err := parseMemory("MemTotal:  1000 kB\nMemFree: 10 kB\nMemAvailable:  250 kB\n"); err != nil || used != 750*1024 || total != 1000*1024 {
		t.Fatalf("memory = %d of %d, %v", used, total, err)
	}
	if _, _, err := parseMemory("nothing"); err == nil {
		t.Fatal("empty meminfo accepted")
	}
	if got, err := parseFiles("500\t0\t1000\n"); err != nil || got != 50 {
		t.Fatalf("files = %d, %v", got, err)
	}
	mounts := parseMounts(strings.Join([]string{
		"30 1 8:1 /srv /var/lib/app rw - ext4 /dev/sda1 rw", // a bind mount listed before its disk
		"22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw",
		"23 22 8:15 / /boot/efi rw - vfat /dev/sda15 rw",
		"24 22 0:5 / /proc rw - proc proc rw",
		"25 22 7:0 / /snap/x ro - squashfs /dev/loop0 ro",
		"26 22 8:16 / /mnt/data rw master:3 - xfs /dev/sdb rw",
		"27 22 8:32 / /mnt/a\\040b rw - ext4 /dev/sdc rw",
	}, "\n"))
	if fmt.Sprint(mounts) != "[/ /mnt/data]" {
		t.Fatalf("mounts = %v", mounts)
	}
}

func TestHostUsageBounds(t *testing.T) {
	high := 101
	if err := (HostUsage{Memory: 10, Files: 1, Disks: map[string]int{"/": 100}}).Validate(); err != nil {
		t.Fatal(err)
	}
	many := map[string]int{}
	for i := range maxDisks + 1 {
		many[fmt.Sprintf("/%d", i)] = 1
	}
	for name, bad := range map[string]HostUsage{"cpu": {CPU: &high}, "memory": {Memory: -1}, "disk": {Disks: map[string]int{"/": 101}},
		"mount": {Disks: map[string]int{"/a b": 1}}, "disks": {Disks: many}} {
		if bad.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestHostSampleReadsThisMachine(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs Linux")
	}
	var s HostSampler
	usage, err := s.Sample()
	if err != nil || usage.Validate() != nil || usage.Memory == 0 {
		t.Fatalf("%+v, %v", usage, err)
	}
}
