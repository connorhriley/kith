package engine

import (
	"fmt"
	"sync"
	"testing"

	"github.com/connorhriley/kith/internal/store"
)

// A hook saves its session after letting go of the engine's lock. If the session ends in between, the late write
// must not bring it back at the next start.
func TestLateWritesDoNotReviveSessionsOrLocks(t *testing.T) {
	eng, st, repoDir := setupEngineAndRepo(t)
	pre := eng.HandlePreHook(PreHookRequest{RepoDir: repoDir, Client: "claude", SessionID: "late", ToolName: "Edit", FilePath: "a.go"})
	if !pre.Allowed {
		t.Fatalf("edit refused: %+v", pre)
	}
	eng.mu.Lock()
	late := cloneSessionRecord(eng.sessions[pre.SessionID])
	var lock store.LockRecord
	for _, l := range eng.locks {
		lock = *l
	}
	eng.retireSessionLocked(pre.SessionID, "completed")
	eng.mu.Unlock()

	if err := st.UpsertSession(late); err != nil {
		t.Fatal(err)
	}
	eng.saveLock(lock)
	if active, err := st.LoadActiveSessions(); err != nil || len(active) != 0 {
		t.Fatalf("an ended session came back: %+v %v", active, err)
	}
	if locks, err := st.LoadActiveLocks(0); err != nil || len(locks) != 0 {
		t.Fatalf("a released lock came back: %+v %v", locks, err)
	}

	// Coming back on purpose still works, and the late copy can't replace the new one either.
	again := eng.HandlePreHook(PreHookRequest{RepoDir: repoDir, Client: "claude", SessionID: "late", ToolName: "Edit", FilePath: "b.go"})
	late.RecentFiles = []string{"stale.go"}
	_ = st.UpsertSession(late)
	active, err := st.LoadActiveSessions()
	if err != nil || len(active) != 1 || active[0].ID != again.SessionID || fmt.Sprint(active[0].RecentFiles) == "[stale.go]" {
		t.Fatalf("after rejoining: %+v %v", active, err)
	}
}

func TestStoreMatchesMemoryAfterConcurrentHooks(t *testing.T) {
	eng, st, repoDir := setupEngineAndRepo(t)
	var wg sync.WaitGroup
	for i := range 6 {
		id := fmt.Sprintf("s%d", i)
		for j := range 8 {
			wg.Go(func() {
				eng.HandlePreHook(PreHookRequest{RepoDir: repoDir, Client: "claude", SessionID: id, ToolName: "Edit", FilePath: fmt.Sprintf("%s-%d.go", id, j)})
				eng.HandlePostHook(PostHookRequest{RepoDir: repoDir, Client: "claude", SessionID: id, ToolName: "Edit", FilePath: fmt.Sprintf("%s-%d.go", id, j)})
			})
		}
		wg.Go(func() {
			for range 4 {
				eng.mu.Lock()
				for sid, s := range eng.sessions {
					if s.SessionKey == "claude:"+id {
						eng.retireSessionLocked(sid, "completed")
						break
					}
				}
				eng.mu.Unlock()
			}
		})
	}
	wg.Wait()
	active, err := st.LoadActiveSessions()
	if err != nil {
		t.Fatal(err)
	}
	locks, err := st.LoadActiveLocks(0)
	if err != nil {
		t.Fatal(err)
	}
	eng.mu.Lock()
	defer eng.mu.Unlock()
	if len(active) != len(eng.sessions) || len(locks) != len(eng.locks) {
		t.Fatalf("saved %d sessions and %d locks, in memory %d and %d", len(active), len(locks), len(eng.sessions), len(eng.locks))
	}
	for _, s := range active {
		if eng.sessions[s.ID] == nil {
			t.Errorf("%s is saved as active but has ended", s.ID)
		}
	}
}
