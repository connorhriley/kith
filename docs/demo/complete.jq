if .ok and .mergeResult.merged then
  "✓ verified merge: \(.mergeResult.entry.branch) into main (check passed) \(.mergeResult.mergedCommitSha[0:7])"
elif .ok then
  "✓ complete: \(.completedTasks[0].title // "task done")"
else
  "✗ integration failed: \(.mergeResult.diagnostics // .error // "verification or merge did not succeed")"
end
