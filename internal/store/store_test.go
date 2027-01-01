package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestStoreSessionRejoinAndPerRepoEventPruning(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now().UnixMilli()
	// Retired session with key "claude:s1" under id "claude-old", then rejoined under id "claude-new".
	oldSess := SessionRecord{
		ID: "claude-old", RepoCommonDir: "/repo-a/.git", SessionKey: "claude:s1",
		Client: "claude", Status: "dead", CreatedAt: now - 5000, LastSeenAt: now - 4000, LeaseExpiresAt: now - 1000,
	}
	if err := st.UpsertSession(oldSess); err != nil {
		t.Fatalf("UpsertSession(old): %v", err)
	}
	newSess := SessionRecord{
		ID: "claude-new", RepoCommonDir: "/repo-a/.git", SessionKey: "claude:s1",
		Client: "claude", Status: "active", CreatedAt: now, LastSeenAt: now, LeaseExpiresAt: now + 60000,
	}
	if err := st.UpsertSession(newSess); err != nil {
		t.Fatalf("UpsertSession(new) on retired key failed: %v", err)
	}
	active, err := st.LoadActiveSessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(active) != 1 || active[0].ID != "claude-new" {
		t.Fatalf("expected only claude-new active, got %+v", active)
	}

	// Quiet repo writes 3 events; busy repo writes 250 events (triggering prune interval).
	// Quiet repo events must NEVER be wiped by global AUTOINCREMENT IDs.
	for i := 0; i < 3; i++ {
		if _, err := st.AppendEvent("/quiet/.git", "quiet", "s1", "lock_acquired", map[string]any{"i": i}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < EventPruneInterval+5; i++ {
		if _, err := st.AppendEvent("/busy/.git", "busy", "s2", "lock_acquired", map[string]any{"i": i}); err != nil {
			t.Fatal(err)
		}
	}
	// Trigger a prune on quiet repo directly: all 3 rows must survive.
	if _, err := st.AppendEvent("/quiet/.git", "quiet", "s1", "lock_acquired", map[string]any{"i": 3}); err != nil {
		t.Fatal(err)
	}
	quietEvents, err := st.QueryEvents("/quiet/.git", 0, "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(quietEvents) != 4 {
		t.Fatalf("expected 4 quiet repo events preserved, got %d", len(quietEvents))
	}
}

func TestStoreGCPreviewDoesNotMutateAndGCPrunes(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now().UnixMilli()
	if err := st.UpsertLock(LockRecord{
		ID: "lk-exp", RepoCommonDir: "/repo/.git", OwnerSessionID: "s1",
		Pattern: "a.go", LockType: "file", AcquiredAt: now - 10000, ExpiresAt: now - 1000,
	}); err != nil {
		t.Fatal(err)
	}
	preview, err := st.GCPreview("/repo/.git", now)
	if err != nil {
		t.Fatal(err)
	}
	if preview.PrunedLocks != 1 {
		t.Fatalf("GCPreview expected 1 expired lock, got %+v", preview)
	}
	// Verify GCPreview left the row untouched.
	preview2, err := st.GCPreview("/repo/.git", now)
	if err != nil || preview2.PrunedLocks != 1 {
		t.Fatalf("GCPreview mutated state: %+v err=%v", preview2, err)
	}
	applied, err := st.GC("/repo/.git", now)
	if err != nil || applied.PrunedLocks != 1 {
		t.Fatalf("GC expected 1 pruned lock, got %+v err=%v", applied, err)
	}
	after, _ := st.GCPreview("/repo/.git", now)
	if after.PrunedLocks != 0 {
		t.Fatalf("expected 0 expired locks after GC, got %+v", after)
	}
}
