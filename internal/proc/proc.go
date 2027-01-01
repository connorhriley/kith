package proc

import (
	"os"
	"strings"
)

// Info describes a single OS process snapshot.
type Info struct {
	PID       int
	PPID      int
	Comm      string
	StartTime string
	TTY       string
}

var transientShells = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "fish": true,
	"ksh": true, "csh": true, "tcsh": true, "env": true, "timeout": true,
	"kith": true,
}

// ResolveOwnerPID walks up from the current process's parent past transient
// hook shells (sh/zsh/bash) to find the long-lived host agent PID.
func ResolveOwnerPID() int {
	pid := os.Getppid()
	if pid <= 1 {
		return os.Getpid()
	}
	cur := pid
	for i := 0; i < 8 && cur > 1; i++ {
		info, ok := Inspect(cur)
		if !ok {
			return cur
		}
		name := strings.ToLower(strings.TrimPrefix(info.Comm, "-"))
		if !transientShells[name] || info.PPID <= 1 {
			return cur
		}
		cur = info.PPID
	}
	return cur
}

// IsAlive reports whether pid is alive and, when expectedStart is non-empty,
// matches the recorded process start time to guard against PID recycling.
func IsAlive(pid int, expectedStart string) bool {
	if pid <= 0 {
		return false
	}
	info, ok := Inspect(pid)
	if !ok {
		return false
	}
	if expectedStart != "" && info.StartTime != "" && info.StartTime != expectedStart {
		return false
	}
	return true
}

// StartTime returns an opaque stable start-time token for pid, or "" if unavailable.
func StartTime(pid int) string {
	info, ok := Inspect(pid)
	if !ok {
		return ""
	}
	return info.StartTime
}
