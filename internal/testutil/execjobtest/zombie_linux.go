package execjobtest

import (
	"os"
	"strconv"
	"strings"
)

func zombie(pid int) bool {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if os.IsNotExist(err) {
		return true
	}
	_, rest, _ := strings.CutLast(string(data), ") ")
	return strings.HasPrefix(rest, "Z ")
}
