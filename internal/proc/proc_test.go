package proc

import (
	"os"
	"testing"
)

func TestInspectSelfAndDeadPID(t *testing.T) {
	pid := os.Getpid()
	info, ok := Inspect(pid)
	if !ok {
		t.Fatalf("Inspect(%d) returned false", pid)
	}
	if info.PID != pid {
		t.Fatalf("info.PID = %d, want %d", info.PID, pid)
	}
	if !IsAlive(pid, info.StartTime) {
		t.Fatalf("expected self PID %d to be alive", pid)
	}
	if info.StartTime != "" && IsAlive(pid, "0.000000") {
		t.Fatal("expected mismatched start time to fail PID reuse check")
	}
	if IsAlive(99999999, "") {
		t.Fatal("expected bogus PID to be dead")
	}
	if owner := ResolveOwnerPID(); owner <= 0 {
		t.Fatalf("ResolveOwnerPID() = %d, want > 0", owner)
	}
}
