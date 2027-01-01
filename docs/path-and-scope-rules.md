# Path Discovery & Scope Rules

## Repository discovery

Kith discovers the canonical Git checkout root and physical common Git directory (`git-common-dir`) from the supplied directory or current working directory:

- Subdirectories and symlink aliases resolve to the same canonical repository via `filepath.EvalSymlinks`.
- Linked worktrees share coordination locks, tasks, handoffs, and events through the repository's physical common Git directory while keeping their own checkout path for worktree-local Git operations.
- Submodules and independent nested Git repositories get separate coordination namespaces.
- Passing a parent workspace directory containing multiple Git repositories (such as `~/Projects`) aggregates status across child repositories.

## Claim and scope pattern grammar

Every claim or `kith dispatch --scope` pattern is normalized relative to the repository root (`/` separators, leading `./` stripped). Paths escaping the repository (`../` or absolute paths outside the repo root) are rejected.

| Pattern form | Example | Meaning |
| --- | --- | --- |
| Exact file | `src/auth/token.go` | Locks that single repository-relative file |
| Directory | `src/auth` or `src/auth/` | Locks every file under `src/auth/**` |
| Glob | `src/auth/**`, `pkg/*.go`, `src/{a,b}/*.ts` | Locks every matching file via exact glob-intersection math (`internal/glob`) |
| Literal special filename | `file:app/[id]/page.tsx` | Escapes `[...]`, `*`, `?`, and `{...}` so framework dynamic route files never collide |
| Symbol lock | `symbol:internal/auth.go#VerifyToken` | Locks a named symbol inside a file |

### Safety bounds and matching rules

- **DoS bounds:** Patterns must be `<= 512` bytes, have at most `8` brace groups, expand to at most `64` combinations, and contain no nested braces. Brace groups compile to cached linear-time Go RE2 expressions.
- **Case sensitivity:** On case-insensitive filesystems (default macOS APFS), path locks match case-insensitively so `Foo.go` and `foo.go` cannot collide.
- **Symlink safety:** `RemoveWorktree` and editor file opening resolve symlinks before checking protected worktrees or workspace roots.

## `.worktreeinclude` path rules

When `kith worktree create` (or `kith dispatch`) hydrates a fresh worktree from `.worktreeinclude`:

- Blank lines and `#` comments are ignored.
- Paths must be repository-relative, clean (no `..` escapes), and non-symlink regular files or directories inside the primary checkout.
- Entries are copied with instant copy-on-write reflinks (`cp -cR` on macOS APFS, `cp --reflink=auto -a` on Linux) and never overwrite files already tracked in the fresh worktree.
- Root `.env`, `.env.local`, `.env.development`, and `.env.development.local` files (`<= 256 KB`, non-symlink, `O_NOFOLLOW`/`O_EXCL`) continue to carry over automatically unless `KITH_COPY_ENV=0` or `false`.
