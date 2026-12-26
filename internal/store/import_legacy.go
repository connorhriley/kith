package store

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// ImportLegacyCoordState performs a safe, read-only one-time import of workflow_mode and
// recent handoffs from an older repo-local `.coord/state.db` when a repository is first
// seen by the Go daemon. Never modifies the legacy database.
func (s *Store) ImportLegacyCoordState(repoCommonDir, checkoutRoot string) (workflowMode string, importedHandoffs int) {
	metaKey := "legacy_imported:" + repoCommonDir
	var already string
	if err := s.db.QueryRow("SELECT value FROM meta WHERE key = ?", metaKey).Scan(&already); err == nil && already == "1" {
		return "", 0
	}
	defer func() {
		_, _ = s.db.Exec("INSERT OR REPLACE INTO meta(key, value) VALUES (?, '1')", metaKey)
	}()

	legacyPath := filepath.Join(checkoutRoot, ".coord", "state.db")
	if fi, err := os.Stat(legacyPath); err != nil || fi.IsDir() {
		return "", 0
	}
	legacyDB, err := sql.Open("sqlite", "file:"+legacyPath+"?mode=ro&_busy_timeout=1000")
	if err != nil {
		return "", 0
	}
	defer legacyDB.Close()

	// 1. Read workflow_mode if set.
	var mode string
	if err := legacyDB.QueryRow("SELECT value FROM meta WHERE key = 'workflow_mode'").Scan(&mode); err == nil {
		mode = strings.ToLower(strings.TrimSpace(mode))
		if mode == "main" || mode == "worktrees" {
			workflowMode = mode
		}
	}

	// 2. Import recent handoffs (up to 40 newest).
	rows, err := legacyDB.Query(`
SELECT id, agent_id, COALESCE(client, ''), COALESCE(task_id, ''), kind, summary,
       COALESCE(files_json, '[]'), COALESCE(branch, ''), created_at
FROM handoffs ORDER BY created_at DESC LIMIT 40`)
	if err != nil {
		return workflowMode, 0
	}
	defer rows.Close()

	for rows.Next() {
		var h HandoffRecord
		var clientName, filesJSON string
		if err := rows.Scan(&h.ID, &h.SessionID, &clientName, &h.TaskID, &h.Kind, &h.Summary, &filesJSON, &h.Branch, &h.CreatedAt); err != nil {
			continue
		}
		h.RepoCommonDir = repoCommonDir
		_ = json.Unmarshal([]byte(filesJSON), &h.Files)
		if strings.TrimSpace(h.Summary) == "" {
			continue
		}
		detailsJSON := "{}"
		if trimmedClient := strings.TrimSpace(clientName); trimmedClient != "" {
			if b, err := json.Marshal(map[string]any{"client": trimmedClient}); err == nil {
				detailsJSON = string(b)
			}
		}
		_, err := s.db.Exec(`
INSERT OR IGNORE INTO handoffs(id, repo_common_dir, session_id, task_id, kind, summary, details_json, files_json, branch, created_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			h.ID, h.RepoCommonDir, h.SessionID, h.TaskID, h.Kind, h.Summary, detailsJSON, filesJSON, h.Branch, h.CreatedAt)
		if err == nil {
			importedHandoffs++
		}
	}
	return workflowMode, importedHandoffs
}
