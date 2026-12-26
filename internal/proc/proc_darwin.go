//go:build darwin

package proc

import (
	"bytes"
	"fmt"

	"golang.org/x/sys/unix"
)

// Inspect reads process metadata directly from the XNU kernel via sysctl,
// eliminating all `ps` subprocess forks on macOS.
func Inspect(pid int) (Info, bool) {
	if pid <= 0 {
		return Info{}, false
	}
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || kp == nil {
		return Info{}, false
	}
	// Check zombie state (SZOMB = 5 on Darwin).
	if kp.Proc.P_stat == 5 {
		return Info{}, false
	}
	raw := kp.Proc.P_comm[:]
	commBytes := make([]byte, 0, len(raw))
	for _, b := range raw {
		if b == 0 {
			break
		}
		commBytes = append(commBytes, byte(b))
	}
	tv := kp.Proc.P_starttime
	start := fmt.Sprintf("%d.%06d", tv.Sec, tv.Usec)
	return Info{
		PID:       int(kp.Proc.P_pid),
		PPID:      int(kp.Eproc.Ppid),
		Comm:      string(bytes.TrimSpace(commBytes)),
		StartTime: start,
	}, true
}
