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
	tty := decodeDarwinTTY(int32(kp.Eproc.Tdev))
	return Info{
		PID:       int(kp.Proc.P_pid),
		PPID:      int(kp.Eproc.Ppid),
		Comm:      string(bytes.TrimSpace(commBytes)),
		StartTime: start,
		TTY:       tty,
	}, true
}

// decodeDarwinTTY converts XNU e_tdev (dev_t) into "/dev/ttysNNN" with zero forks.
// On Darwin, BSD pseudo-terminals use major 16 and minor NNN -> /dev/ttysNNN.
func decodeDarwinTTY(tdev int32) string {
	if tdev <= 0 {
		return ""
	}
	major := (tdev >> 24) & 0xff
	minor := tdev & 0xffffff
	if major == 16 && minor >= 0 && minor < 10000 {
		return fmt.Sprintf("/dev/ttys%03d", minor)
	}
	return ""
}
