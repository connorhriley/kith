//go:build !darwin

package proc

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// Inspect reads /proc/<pid>/stat on Linux, falling back to signal-0 liveness on other platforms.
func Inspect(pid int) (Info, bool) {
	if pid <= 0 {
		return Info{}, false
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err == nil {
		raw := string(data)
		openIdx := strings.IndexByte(raw, '(')
		closeIdx := strings.LastIndexByte(raw, ')')
		if openIdx >= 0 && closeIdx > openIdx && closeIdx+2 < len(raw) {
			comm := raw[openIdx+1 : closeIdx]
			fields := strings.Fields(raw[closeIdx+2:])
			if len(fields) >= 20 {
				if fields[0] == "Z" || fields[0] == "X" {
					return Info{}, false
				}
				ppid, _ := strconv.Atoi(fields[1])
				return Info{
					PID:       pid,
					PPID:      ppid,
					Comm:      comm,
					StartTime: fields[19],
				}, true
			}
		}
	}
	if err := syscall.Kill(pid, 0); err != nil && err != syscall.EPERM {
		return Info{}, false
	}
	return Info{PID: pid}, true
}
