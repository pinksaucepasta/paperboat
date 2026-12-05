package hostruntimecmd

import (
	"os"
	"strconv"
)

func processExecutable(pid int) (string, error) {
	return os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
}
