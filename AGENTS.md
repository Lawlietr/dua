# dua Agent Guide

This file is the shared source of truth for any AI agent working on this repo (Claude Code, Codex, etc.). `CLAUDE.md` is a symlink to this file. Put machine-specific or personal overrides in `AGENTS.local.md` / `CLAUDE.local.md`; both are gitignored.

## Project

dua is a Linux disk analysis and system status toolkit, forked from the macOS Mole CLI's `analyze` and `status` commands and re-scoped to an independent project. It is written in Go (two small binaries) behind a thin bash router. It is **read-only**: it inspects and reports, never deletes or modifies user data.

## Product Direction

dua is a terminal-first Linux maintenance inspection toolkit. Its core job is to help power users see where disk space went and how healthy the machine is, from a CLI, script, or compact TUI.

### What dua Should Do

- Keep `analyze` a visual disk explorer: an overview of system roots plus hidden-space insights, drill-down navigation, a Top-files view, live scan feedback, caching, and `--json` output for automation.
- Keep `status` a compact read-only health dashboard (CPU, memory, disk, thermal, hardware, top processes) plus stable JSON/NDJSON output (`--json`, `--watch`).
- Keep command UX dense and terminal-native: short labels, stable alignment, predictable shortcuts, one-screen summaries, then optional drill-down.
- Keep both binaries safe by construction: no deletion path exists anywhere in the codebase.

### What dua Should Not Do

- Do not add cleanup, uninstall, Trash routing, or any modification surface. The project deliberately deleted the macOS Mole cleanup commands; do not re-introduce them.
- Do not add background agents, persistent monitoring, notifications, schedulers, or menu bar behavior unless explicitly requested and justified as CLI scope.
- Do not turn `status` into a noisy dashboard. Extra rows, live alerts, and tuning controls need a common user action, not just an available metric.
- Do not add prompts, preferences, or output modes to solve every edge case. Prefer quieter defaults, preview/read-only guidance, or declining unsupported operations.
- Do not broaden cache/large-file matching from exact evidence into vendor-wide or generic-name globs. Hint markers must point at real, rebuildable paths.

### Product Decision Filter

Before accepting a new feature, answer these questions in the PR, issue, or review notes when the fit is not obvious:

1. Does it clearly belong to analyze, status, update, or the router?
2. Is it read-only, previewable, testable, and explainable in one terminal screen?
3. Can the user verify what dua reports before trusting it?
4. Is the target data locally rebuildable, disposable, or backed by exact path evidence?
5. Would this be better as documentation, a warning, or an explicit "not supported" answer?

If the answer is no or unclear, decline the feature, narrow it, or park it until the product value beats the added surface area.

## Repository Map

- `AGENTS.md` is the cross-agent source of truth. `CLAUDE.md` must remain a symlink to it so Claude and Codex receive the same project contract.
- `dua` - the CLI entrypoint. It is a **router only**: it parses args and dispatches to the Go binaries (or runs shell logic for `update`). Business logic does not belong here.
- `cmd/analyze/` - the disk-analysis Go binary (TUI + `--json`). `main.go` is bootstrap only; `model.go` holds types and accessor methods; `update.go` holds the Bubble Tea Update chain; `scanner.go` owns traversal and concurrency budgets.
- `cmd/status/` - the system status Go binary (TUI, `--json`, `--watch`). `view.go` renders only; collection and JSON/NDJSON contracts live in the other `cmd/status/` files.
- `internal/units/` - shared byte formatting.
- `bin/` - build output directory (gitignored); `dua-analyze` and `dua-status` live here after `make build`.
- `Makefile` - Linux-only build/test entrypoints. `CGO_ENABLED=0`, `-trimpath`, `-s -w`.
- `go.mod` - pins `toolchain go1.25.10`. Both workflows read `go-version-file: go.mod`, so a toolchain bump here updates CI and release builds together.
- `.github/workflows/` - CI and release pipelines. `test.yml` runs vet + tests on Linux-DEV/main pushes and pull requests. `release.yml` is tag-driven (see Versioning). `upload-darwin.yml` is a one-off dispatch pipeline that cross-compiles darwin/arm64, smoke-tests it on a macos-15 runner, and attaches the tarball to an existing release whose tag is passed as an input; it exists until a regular release folds darwin into the main matrix (see Next Steps) and should be deleted afterwards. It must be run for every release, not only v0.2.0 (see Versioning). The smoke job uses `macos-15`, not `macos-14`: GitHub retired the macOS 14 runner image on 2026-11-02 (actions/runner-images#13518), so jobs pinned to `macos-14` now cancel within a second with "The configuration 'macos-14-arm64-us-default' is not supported" and no runner assigned (`runner_id: 0`) — not an instance issue. If a future macOS label starts failing the same way, check the current supported macOS runner images before assuming the instance changed.
- `.github/dependabot.yml` - weekly dependency-update PRs for `gomod` + `github-actions`; minor/patch updates are grouped to reduce noise.
- `README.md` (English) and `README.zh-TW.md` (Traditional Chinese) are the user-facing docs; keep them in sync when behaviour or install instructions change — the two are translations of the same document, so headings and section order must match. Verify it with two scripted checks rather than by eye: (1) section-by-section shape parity — heading level and order, bullet counts, code-fence and paragraph counts; (2) a scan of `README.zh-TW.md` for simplified-form characters (`較`/`樹`/`从`-class slips), which read fine until you look for them. Both have caught real defects in this repo.

Platform-specific files in `cmd/analyze/` carry explicit build tags (`atime_linux.go`, `atime_darwin.go`). Linux is the primary supported runtime; macOS arm64 ships as secondary, best-effort support (tarballs attached to releases since v0.2.0). The darwin build paths (`atime_darwin.go`, Spotlight, `open`) are real code paths exercised by CI smoke tests, not dead weight.

## Commands

```bash
make build          # builds bin/dua-analyze and bin/dua-status
make check          # go vet ./... + go test ./...
go test ./...       # full Go test suite
go test ./cmd/analyze
go test ./cmd/status
./dua status --json
./dua analyze --json /some/path
./dua analyze        # overview TUI (no PATH)
./dua status         # TUI dashboard
./dua update         # Check GitHub and update to the latest release
gofmt -l cmd/ internal/
```

Public docs and examples should prefer the installed `dua` command. Use `./dua` in this repository when verifying source-tree behavior before building. `analyze` and `analyse` are both accepted command spellings.

## Working Rules

- **dua is read-only.** Before adding any code path that deletes, truncates, moves, or modifies files, stop and reconsider: the deletion surface was deliberately removed during the Linux port.
- Keep analyze scan behavior conservative and bounded: every scan has a timeout budget and inner-loop checkpoints; a timed-out producer must not feed partial output into downstream consumers.
- `du` is invoked with `-skPx` plus exclude patterns. The exclude flag is platform-aware (`duExcludeArgs`): GNU du (Linux) uses `--exclude=NAME`, BSD du (macOS) uses `-I NAME`. Verify against the target platform's `du` before changing flags.
- The file opener (O / P / F keys) is platform-aware (`openCommandName`): `open` on macOS, `xdg-open` elsewhere. Validate paths (`validatePath`) before passing them to any external command.
- Spotlight (`mdfind`) integration is macOS-only and guarded by `runtime.GOOS == "darwin"`. The walk-based collector is the Linux large-file source.
- Overview roots and insight paths are platform-aware (`systemOverviewRoots`, `createInsightEntries`). Linux uses `/usr`, `/opt`, `/var`, `/home` and XDG cache paths (`~/.cache`, `~/.npm`, `~/.local/share/Trash`, ...).
- Keep shell code minimal; the `dua` router is the only shell surface. Format with `./scripts/check.sh --format` only if scripts exist; there is none today.
- Keep the module path as `github.com/Lawlietr/dua`, matching the GitHub repo. The supported install paths are the GitHub Release tarballs (curl) and `make build`. `go install github.com/Lawlietr/dua/cmd/analyze@<tag>` works but installs binaries named `analyze`/`status` (not `dua-analyze`/`dua-status`), so the curl tarball remains the canonical install for the `dua` router.
- Do not add AI attribution trailers to commits.

### Testing Notes

- The test suite runs as the invoking user. Tests that need permission-denied semantics (`chmod 000`) call `runTestWithoutPrivileges` (`cmd/analyze/test_helpers_test.go`), which re-runs the package's test binary inside a private user namespace (`unshare -U`) so the fixture applies even when the suite runs as root; `lockDirFromReader` sets the mode and restores it. Do not add root-skipping guards back — on root CI they silently drop the whole permission-denied path. `TestPermissionFixtureDropsReadAccess` pins the mechanism itself. Tests that depend on `st_blocks` size accounting call `skipIfBlockAccountingUnreliable` (some containerized filesystems, e.g. ZFS, report one block per file and collapse sparse/actual-usage accounting).
- macOS-only behavior tests (Spotlight invocation, OrbStack insight, Trash paths) are gated on `runtime.GOOS == "darwin"` and skip on Linux.
- Never pipe a test, check, or CI run into `tail` or `head`. The pipeline reports the pager's exit code, so a red run reads green. Let it print in full, or capture to a file and check the status separately.
- Check that the runner actually ran. `go` is not always on `PATH` in a non-login shell (it lives at `/usr/local/go/bin` on this machine); `go: command not found` exits 127, and a mutation probe reads that as "the mutation was caught". Export `PATH` in every probe script, and let one control run go green in the same script that reports probes red. A probe whose test binary never compiled proves nothing.
- Every pty run must end by itself. Wrap it in `timeout` — `timeout 25 script -qec '<binary>' /dev/null > /tmp/probe.txt` — and delete the log when the card closes. A backgrounded `script` is reparented to init when the agent session exits, so a forgotten TUI probe keeps painting forever: one left by the Batch A network card ran 11 days, wrote an 848 MB log, and held 3.1% CPU the whole time (killed 2026-11-11). Kill the child and the `script` wrapper, then remove the log. `lsof +L1` finds a run whose binary was deleted while the process stayed alive — that probe's own binary was already gone. Price the damage with `du`, not the size `ls` reports: ZFS compression turned that 848 MB log into 110 MB on disk, and the runaway's real cost was the CPU it held, not the space it took.
- A pty log is not an instrument for TUI assertions. bubbletea rewrites only changed cells, so grepping `script -qec` output for a process name or an IP counts two or three hits whether or not the card blanked (tried twice for the stale-process fix, then discarded). Pin collection behaviour at the collector layer in a Go test; use the pty run to confirm the binary paints and to eyeball layout.
- Prefer targeted `go test ./cmd/analyze` / `go test ./cmd/status` during development; run `go test ./...` before committing.

## Versioning

- Releases are tag-driven: pushing a `v*` tag triggers `.github/workflows/release.yml`, which builds `dua-analyze`/`dua-status` for linux/amd64 and linux/arm64, packages flat tarballs (`dua`, `dua-analyze`, `dua-status`) with sha256 checksums, and creates a GitHub Release. `releases/latest` serves the newest tag. Since v0.2.0, releases also carry a `dua-darwin-arm64.tar.gz` attached by the one-off `upload-darwin.yml` pipeline; this is transitional until darwin joins the regular matrix.
- **Every release needs two manual steps after the tag.** (1) Edit the release body by hand: `release.yml` writes a version-agnostic template plus an auto compare link, and GitHub's auto-notes only list merged PRs — this repo pushes to branches directly, so auto-notes would be empty. (2) Dispatch `upload-darwin.yml` with `version` and `confirm_tag` both set to the new tag. That step is not optional: `releases/latest/download/<asset>` resolves **inside the newest release only**, with no fallback to an older release that had the asset, so a release without darwin assets breaks the macOS install command published in both READMEs. Both steps are agent-runnable when `gh` is authenticated (`repo` + `workflow` scopes), **but every `gh` command must carry `--repo Lawlietr/dua`**: on the dev box a bare `gh` resolves to the upstream `tw93/Mole`, so a release edit or a workflow dispatch could land on someone else's repo. Two more mechanical traps, both hit on v0.4.0: the hand-written body must be PATCHed to `/repos/{owner}/{repo}/releases/{release_id}` (`PATCH .../releases/tags/{tag}` answers 404), and it must be written **after** `upload-darwin` finishes, carrying that workflow's `### macOS …` section verbatim at the end — otherwise the patch drops it. Dispatch `upload-darwin` with `ref` pinned to the tag too (`--ref v0.4.0 -f ref=v0.4.0`), which is what makes its artifact report the tag commit rather than a `main` tip. When writing the release body by hand, put the `### macOS (Apple Silicon) - experimental` section **last and with that heading verbatim** — `upload-darwin` rebuilds the notes by keeping everything before that heading and appending its own section, so a macOS section placed mid-body would take every later section with it.
- Write release notes from `git log <previous-tag>..HEAD`, not from "what this branch did": `main` can hold commits from a previous cycle that were never tagged (v0.3.0 spans 50 commits, only 40 of them from the feature branch).
- Commits to `main`/`Linux-DEV` do NOT rebuild the distributed binaries: `releases/latest` only changes when a `v*` tag is pushed. A security fix must ship as a patch release (e.g. `v0.1.2`) so users downloading via curl get the fixed binaries.
- Version numbers: bump the patch (`v0.x.y`) for fixes, docs, and project-level chores; bump the minor (`v0.y.0`) only for new features or behavior changes; reserve `v1.0.0` for a stability promise. Do not bump the minor for chores.
- The version is never stored in the tree: `Makefile` injects `main.version` from `git describe --tags --always --dirty` and `main.commit` from `git rev-parse --short HEAD`, and `dua version`, the TUI footer and the JSON `version`/`commit` fields all read those. A release therefore needs a tag, never a version edit; an untagged build reports the previous tag plus a `-g<sha>[-dirty]` suffix, which is normal and is not a bug to chase.
- Before pushing a `v*` tag: `test.yml` must be green on `main` (it runs on `main` pushes, so tag after the merge, not before). The repo also carries inherited upstream tags (`V1.58.0`, `v1.30.0-windows`), and `release.yml` matches lowercase `v*` — never push upstream tags to origin. Version-specific release text has to be added by hand after the release is created, because `release.yml`'s body is version-agnostic.

## Hotspot Ownership

These files are intentionally large. Do not start by splitting them. Keep edits narrow and run the listed tests when touching each area.

- `cmd/analyze/update.go` owns the Bubble Tea `Update` chain and message handlers (Init, scanCmd, updateKey, goBack, switchToOverviewMode, enterSelectedDir). This is the largest file in `cmd/analyze/` and the natural landing spot for new key bindings, message types, or navigation behavior. Run `go test ./cmd/analyze`.
- `cmd/analyze/scanner.go` owns disk traversal, Spotlight integration (darwin-only), cancellation, and all scan concurrency budgets. Treat its semaphores as independent resource limits and measure before changing them. Run `go test ./cmd/analyze`.
- `cmd/analyze/cache.go` owns analyze cache schema, expiry, load/save, invalidation, and cacheability decisions. Cacheability is decided by `scanResult.persistable()`, which asks **why** coverage was lost, not how much: a permission-denial gap leaves a reusable lower bound, a timeout or cancellation does not — and that is a separate question from `historyEntry.NeedsRefresh`, so do not merge the two. A stored directory **listing** is bounded to `maxEntries` rows and records that fact in `cacheEntry.NeedsRefresh`, which is why browsing such a directory re-scans instead of trusting the stored rows; `cacheSchemaVersion` is 6 because entries written before that bump were truncated to the same 30 rows while claiming to be complete. Computation changes must invalidate stale persisted data in the same change. Run `go test ./cmd/analyze`.
- `cmd/analyze/analyze_test.go` and `cmd/status/view_test.go` are test hotspots. Add new cases near related behavior; split later only when touching many adjacent cases. Run `go test ./cmd/...`.
- `cmd/status/view.go` owns status rendering only; collection and JSON/NDJSON contracts live elsewhere in `cmd/status/`. Keep narrow-terminal layout and automation output independent. Run `go test ./cmd/status`.

## Context-Mode Knowledge Base

The four hotspot files below plus the user docs are pre-indexed into `ctx-index`. Use `ctx_search` to pull precise snippets instead of re-reading these large files:

- `cmd/analyze/scanner.go` — disk traversal, Spotlight (darwin-only), cancellation, concurrency budgets
- `cmd/analyze/update.go` — Bubble Tea `Update` chain and message handlers
- `cmd/analyze/cache.go` — cache schema, expiry, load/save, invalidation
- `cmd/status/view.go` — status rendering only
- `README.md` / `README.zh-TW.md` — user-facing usage docs (keep the two in sync)

This section is only the pointer; the indexed copy lives in the shared knowledge base. If the base is purged or the repo is cloned to a fresh environment, re-index with `ctx_index` on these paths.

## Architecture Note

dua currently ships as **three files**: a bash router (`dua`) plus two Go binaries (`dua-analyze`, `dua-status`). The router dispatches to the appropriate binary based on the subcommand. This is intentional and documented in the Repository Map above.

A single-binary design (one `dua` executable with subcommands) would be cleaner from a user's perspective, but would require merging `cmd/analyze` and `cmd/status` into a single `main.go` with subcommand handling (e.g. via `flag` or a CLI library). This is not currently planned but worth keeping in mind if the project grows.

## Fork Maintenance

### Upstream Repository

- **Upstream**: `https://github.com/tw93/Mole`
- **Upstream remote**: `upstream` (configured as `https://github.com/tw93/Mole.git`)
- **Origin remote**: `origin` (configured as `git@github.com:Lawlietr/dua.git`)

```bash
# Add upstream remote (if not already configured)
git remote add upstream https://github.com/tw93/Mole.git

# Fetch latest from upstream
git fetch upstream

# Check what's new upstream (analyze/status only)
git log --oneline upstream/main -- cmd/analyze/ cmd/status/

# Check merge base (split point)
git merge-base HEAD upstream/main
```

### Fork Strategy: Cherry-pick, Not Merge

two is an **independent fork**, not a tracked fork. Mole continues to develop macOS-specific features (cleanup, uninstall, optimize, purge, trash routes, battery health, etc.) that dua deliberately does not need. Direct merge of `upstream/main` will produce **~70+ conflicts** including:

- **~60 modify/delete conflicts**: Mole added/modified files that dua deleted (cleanup scripts, uninstall scripts, tests, Mole-specific shell scripts)
- **~13 content conflicts**: Both repos modified the same files differently

**Do NOT** do `git merge upstream/main`. Use cherry-pick instead.

### Cherry-pick Workflow

```bash
# 1. Fetch upstream
git fetch upstream

# 2. List upstream commits affecting analyze/status
git log --oneline upstream/main -- cmd/analyze/ cmd/status/

# 3. Filter out Mole-specific commits (cleanup, uninstall, trash, delete, battery, etc.)
#    Keep only: bug fixes, performance improvements, UI fixes, Linux-relevant changes

# 4. Cost-probe a candidate batch before scheduling it: cherry-pick each commit onto the
#    branch tip in a throwaway worktree, count conflicts, then abort
git worktree add --detach /tmp/probe <branch-tip>
cd /tmp/probe && git cherry-pick -x <hash>   # then: git diff --name-only --diff-filter=U
git cherry-pick --abort && git worktree remove --force /tmp/probe   # leave nothing behind
# Do NOT cost-probe with `git apply --check -3`: its output mixes a failed plain apply with
# the 3-way fallback, so it produces numbers that look like conflict counts but are not.

# 5. Cherry-pick selected commits (expect hand resolution: the P0 chain conflicts in 40 files
#    / 82 markers against current dua; per-commit table in TODO.md)
git cherry-pick <commit-hash>

# 6. Run tests after each cherry-pick
go test ./cmd/analyze ./cmd/status

# 7. Commit or amend as appropriate
```

### Commit Classification Guide

| Category | Examples | Action |
|----------|---------|--------|
| **Mole-specific** | `clean`, `uninstall`, `purge`, `optimize`, `trash`, `delete`, `mo `, `mole ` | **SKIP** |
| **macOS-only** | `battery`, `ioreg`, `Apple Silicon`, `Spotlight`, `Parallels VM` | **SKIP** (Linux doesn't need these) |
| **Platform-specific shell** | `clean.sh`, `uninstall.sh`, `mole` script | **SKIP** |
| **Bug fixes (generic)** | `cancel scan`, `process owner`, `stale data`, `snapshot count` | **REVIEW** |
| **Performance** | `scan cancellation`, `cache optimization` | **REVIEW** |
| **UI/UX** | `spinner`, `layout`, `UTF-8 safe`, `terminal fit` | **REVIEW** |
| **Tests** | test improvements, race fixes | **REVIEW** |

### Upstream Commits Since Fork (Analysis)

As of the 2026-10-09 audit (`upstream/main` = `2e8ea7f3`, newest tag `V1.58.0` = `8710fdad`), `git log b56f7561..upstream/main -- cmd/analyze/ cmd/status/` holds **140 commits** (135 non-merge + 5 merge; `--full-history` reports 165), and there are **0 open PRs**. Re-checked the same day against `upstream/main` = `d917cb17`: the range still holds **140** commits — everything added since `2e8ea7f3` is docs/chore (README tone, contributors) — and every hash in the backlog below is still a live ancestor of the current tip. Always state the query alongside a count — an unqualified count of the same range has produced 151 in an earlier revision of these docs and was wrong. Upstream keeps moving, so re-derive candidates from that command before porting; the hashes in [TODO.md](TODO.md) were verified as live ancestors of `upstream/main` on 2026-10-09 and only need re-deriving if upstream rewrites history again. Re-derived 2026-10-28 against `upstream/main` = `45ee88cb`: the same query holds **162** commits (157 non-merge + 5 merge), and `d917cb17..upstream/main` — what appeared since the 2026-10-09 audit — holds **22**, all triaged; open upstream PRs are still **0** (`gh pr list --repo tw93/Mole --state open`).

Re-checked 2026-10-28 against `upstream/main` = `45ee88cb` (newest tag `V1.65.0`): the same query now reports **162** commits (157 non-merge + 5 merge), and **22** of them post-date the 2026-10-09 audit point `d917cb17` (`git log --no-merges d917cb17..upstream/main -- cmd/analyze/ cmd/status/`). Still **0 open PRs** (`gh pr list --repo tw93/Mole --state open` → `[]`). Re-audited 2026-12-17 against `upstream/main` = `13b09a83` (tags to V1.77.0): the same query reports **99** commits since `45ee88cb` (**95** unreferenced in dua), and open PRs are now **5** (4 SKIP; #2533 parked as a feature idea). Batch C ported 8 of them; the rest are triaged in the Batch C section of TODO.md. Upstream also carries a separate `windows` branch and `*-windows` tags — never push those to origin, `release.yml` matches lowercase `v*`. The disposition of all 22 is in the decision log below; three of them are ported on `port/status-network`.

The live, prioritized backlog lives in **[TODO.md](TODO.md)**; this table is a summary only:

| Category | Count | Action |
|----------|-------|--------|
| Already ported by dua | 21 (A-layer + UI/UX batch: 8; partial-coverage chain: 13) | N/A |
| Status network card + process retention | 3 (`2a436ac9`, `e94ab40b`, `eb20146b`) | **PORTED — shipped in v0.4.0** (Batch A, `port/status-network`, 2026-10-28) |
| Analyze listing quality | 3 (`890ceafe`, `e6b94dc8`, `6307d735`) | **PORTED — shipped in v0.4.0** (Batch B, `port/analyze-listing`, 2026-10-28; `L-3` bumps the analyze cache schema 5 → 6) |
| Upstream commits added after the 2026-10-09 audit point | 22 | **3 ported / 12 SKIP / 5 REVIEW / 2 no-op for dua** — see the 2026-10-28 decision-log row |
| Partial-coverage chain (analyze) | 13 | **PORTED — shipped in v0.3.0** (worked as 15 cards `S0-1`…`D-2` + `F-1`) |
| Untriaged upstream items found while re-checking | 4 | **3 SKIP / 1 REVIEW** — see the note below |
| Status stale-process / snapshot / health / locale / CPU card | ~15 | **REVIEW** |
| UI/UX (remaining: pending-row size alignment) | 1 | **REVIEW** |
| Mole-specific (cleanup/uninstall/Trash/battery/OrbStack/Claude) | ~90 | **SKIP** |

#### Potentially Useful Commits (Review Needed)

Categories worth reviewing (full hashes and ordering in [TODO.md](TODO.md)); the old hashes `b3dc7f31`…`1e0d23c9` in the git-log history are stale:

- **Partial-coverage chain (analyze)** — `cf6165b2`…`53c4d362` (13 commits): **PORTED, shipped in v0.3.0** on 2026-10-09. Partial `du` measurements and the `+` / `--` markers now survive navigation and caches, live scans carry coverage, the JSON contract exposes `scan_status` and `total_files`, and a refresh (`R`) keeps a child subtree's last good measurement. Worked as 15 time-boxed cards plus `F-1`; every deviation from upstream is recorded per card in the decision log below and in the work log in [TODO.md](TODO.md).
- **Untriaged upstream items, found while re-checking for v0.3.0** — `e3f2e3bd` (count `~/Library` hardlinks once) and `d3826922` (measure `~/Library` per child) are macOS `~/Library` paths, which dua's Linux overview roots do not have → **SKIP**. `1aad186b` (drop the `du` pool left behind by upstream's Library route) removes infrastructure dua never had → **SKIP**, but read it before touching `scanner.go`'s semaphores. `f2de1148` (collect hardware info inside the status concurrent burst) is Linux-relevant → **REVIEW**; upstream does it in `cmd/status/metrics_hardware.go`, which does not exist in dua, so the pattern has to be re-derived into `cmd/status/metrics.go`.
- **Status stale-process** — `390294d5` mark stale process data in the TUI, `eb20146b` retain stale process samples.
- **Analyze snapshot** — `a6d59d49` reject stale snapshot probes, `03311d45` refresh local snapshot count, `e9f52994` surface local snapshot space.
- **UI/UX** — ported on 2026-10-09: `7d08959d` compact 2x2 spinner glyphs, `6aa93263` + `19f14e40` one animation loop per analyze session. **Nothing is open here**: `99a9471d` (align pending overview sizes) and `d534c30b` (animate pending rows) are on an upstream history line that was later rewritten; their published twins `1cef46a9` and `53383db2` are ancestors of dua's fork base, so dua has had that behaviour since the split. `8a2b84b1` is a no-op here — it re-encodes `lib/core/ui.sh`, which dua does not have.
- **Status health/locale/CPU card** — `4ee83df7`/`825ef91b`/`cd95c912` health diagnosis, `bfbe240d` `--watch` NDJSON, `afc83fc5`/`b5fc149a` C locale, `4cbab499`/`00a42fd9` CPU card.
- **Analyze cache robustness** — `0dc42987`/`744e3a34` bound cache growth, `194bdd8c` prune expired cache, `6127d79c` serialize cache publication.
- **Performance:** scan cancellation improvements are mostly already ported by dua.

### Cherry-pick Decision Log

| Date | Category | Commits | Decision | Reason |
|------|----------|---------|----------|--------|
| 2026-10-28 | Batch A: status network card + process retention **closed** (`port/status-network`) | upstream `2a436ac9`, `e94ab40b`, `eb20146b` | **PORTED (2 picks + 1 re-derivation)** | dua `00efb42c`, `1dee7fda`, `8e0ed8fa`. All three fixed defects that exist on Linux today, and each was verified as a defect in dua's own tree before touching it: (a) the network cap — `metrics_network.go` had no rescue for an idle routed NIC, while `/sys/class/net` enumerates `docker0`/`br-*`/`veth*` first and none of those names are in `noiseInterfacePrefixes`; (b) the IP line was `n.Name == "en0"`, so the card never printed an address on Linux — A/B through a pty: pre-fix build printed no address at all, post-fix prints the routed `eth0` address, and `--json` keys per row stay `ip/name/rx_rate_mbs/tx_rate_mbs`; (c) `collectFull` never re-applied the cached enrichment, so a failing `ps` blanked the process card (`top_processes: 0` while `procs: 43`). Deviations recorded per commit: upstream's `en0` fallback replaced by a platform-neutral busiest-non-tunnel rule (no `GOOS` branch in the renderer), its `"en4,en5,en0"` fixture expectation dropped (macOS enumeration order), the struct-hint placement kept at the end of `NetworkStatus`, and `eb20146b` re-derived into dua's `snapshotEnrichment` restoring **only** the process fields — the over-broad `applyEnrichment` fix is caught by sentinel `Thermal`/`Sensors` assertions. 10 mutation probes, 9 red; the one green probe is recorded in TODO.md as what the test does not pin. Full card log, timings (3.5m / 4m / 11m against 30/45/45m boxes) and the conflict counts in the Batch A section of [TODO.md](TODO.md). |
| 2026-10-28 | `P1-2` stale-process TUI marker | upstream `390294d5` (+ newly discovered prerequisite `8893a29f`) | **BLOCKED — needs a product decision, re-sized 45m → ~2h** | The card was sized in 2025 as "small, self-contained". Re-derived: `390294d5` renders `ProcessStale`/`ProcessCollectedAt` and zombie counts that dua does not have, and the freshness keys come from `8893a29f` (2026-08-30), which predates the 2026-10-09 audit and therefore sat unnoticed inside the untriaged backlog. Porting it means adding two JSON keys (`process_collected_at`, `process_stale`) plus both READMEs' contract tables plus a minor version bump — a contract addition, not a bug-fix port. `P1-1` was landed alone on purpose: dua still stamps `collected_at` per frame and the retained sample is at most one refresh stale. |
| 2026-10-28 | Triage of the 22 upstream commits added after the 2026-10-09 audit point `d917cb17` | `541690b5` `4f9abf8b` `00f8279e` `e53abe03` `44386098` `b03c0f54` `6307d735` `8f2671cd` `e6b94dc8` `8ee1d254` `d7e9f6fc` `654fcef4` `16d1bdc9` `8aeddbbe` `c97df082` `3e48fd5b` `537a011b` `5405601e` `d5ec070c` `890ceafe` (`2a436ac9`/`e94ab40b` → ported above) | **3 SKIP-for-infra / 12 SKIP / 5 REVIEW / 2 no-op** — closed further by Batch B: 3 of the 5 REVIEW items are now ported (`890ceafe`, `e6b94dc8`, `6307d735`), leaving `8f2671cd` and `44386098` open | SKIP on the read-only rule: `541690b5`, `16d1bdc9`, `c97df082` (delete.go / Trash logging / app-protection lists). SKIP macOS-only: `3e48fd5b` + `8aeddbbe`'s clone half (APFS clones, `clone_*.go` absent here), `8ee1d254` (`diskutil info -plist` memoisation inside a `runtime.GOOS == "darwin"` branch), `537a011b`, `5405601e` (`pmset`/`ioreg`; dua's Linux battery reads `/sys/class/power_supply`), `4f9abf8b` (new `volumes.go` is `//go:build darwin` + `/Volumes`, so it is a Linux feature idea, not a port). SKIP as no-op for dua: `00f8279e` (purgeable is APFS; dua's `DiskStatus.Purgeable` is 0 on Linux, so the hunk cannot change an output), `e53abe03` (dua already guards the health label with `b.CycleCount > 0 \|\| b.Capacity > 0`, and the `(0,0) → ok` score path costs nothing), `d5ec070c` (test-only `seq.SplitSeq`). SKIP on premise: `654fcef4` removes undocumented env switches — dua's `DUA_ANALYZE_LIVE_SORT` is documented in both READMEs, so upstream's rationale does not hold here. REVIEW (worth scheduling, conflict counts probed): `890ceafe` size-column alignment of `+` rows (1 marker; dua has the same call sites and no `sizeColumn`), `e6b94dc8` drop the 30-minute mtime grace (dua still has `cacheModTimeGrace = 30 * time.Minute`; 3 small markers), `6307d735` keep every direct child browsable (dua truncates live listings to `maxEntries = 30` at `live_scan.go:396` and passes `maxEntries` into `scanner.go` — a core UX defect for a disk explorer; 5 markers, and it must bump dua's own cache schema 5 → 6, not upstream's 10), `8f2671cd` register the request identity before async dispatch (dua assigns the id inside the async command at `live_scan.go:95`; source applied cleanly, only test conflicts), `44386098` batch live sorting at the display tick (depends on `8f2671cd`). Re-derive by hand, do not pick: `d7e9f6fc` — pinning `du` to an absolute path is a one-line change in `scanner.go`, but the cherry-pick throws **28 conflicts**, all of them upstream's bash/bats surface. |
| 2026-10-28 | Batch B: analyze listing cards `L-1`/`L-2`/`L-3` (`890ceafe`, `e6b94dc8`, `6307d735`) | dua `0135dee3`, `347b23cf`, `b810315c` (`L-1`/`L-2`/`L-3`, post-rebase on `main`) | **PORTED, three deviations** | Size-unit alignment, mtime-driven cache refresh, and every child of a browsed directory staying enterable. `L-2`: dua had two reuse gates (upstream's 30-minute grace plus a dua-only 24-hour `cacheReuseWindow` justified by macOS mtime noise) and both go, because on Linux a directory mtime moves only when its entry set changes. `L-3`: cache schema **5 → 6** — a bounded stored listing now carries `NeedsRefresh`; pre-v6 entries were truncated to the same 30 rows *without* saying so, so browsing one silently hid children. Upstream's test file is `//go:build darwin` because it hardcodes a `readdir` creation order that only macOS gives — the port derives the selected path from the model and drops the OS gate; the deletion half (`deleteProgressMsg`, `m.deleteTarget`, `m.removePathFromView`) is not portable and is dropped. Measured, not assumed: peak RSS 17.9→15.7 MB at 10k children and 40.5→37.5 MB at 50k (the old truncation ran *after* the rows were allocated, so the fix costs no memory), render 201µs→260µs per frame at 10k entries. Card table, work log, mutation probes (4/4 red, plus one hunk nothing pins) and the README parity run: the Batch B section of TODO.md. |
| 2026-12-17 | Batch C: display & CLI correctness (`port/display-fixes`) | upstream `8d02546b`, `6a688120`, `2335f055`, `b90c7fe8`, `397ee6ef`, `3af1c3a6`, `1493ee17`, `84d597a5` | **PORTED — code complete on branch; merge + v0.4.2 tag pending** | All 8 landed on a dua state identical to upstream's pre-fix state: 5 clean cherry-picks, and `b90c7fe8`/`1493ee17` drop their Mole bash halves as keep-deleted; the `C1`/`C2` tests were adapted (dua's count test pinned the buggy `1000.0k`). Two findings: the path-filtered audit query misses `internal/units/` — the units fixes surfaced only via the planned re-derivation, so audits must also cover `internal/`; and **v0.4.1 is already published** (2026-11-29, 6 assets) at `7a3ac2ce` with 4 ports no log records — the next tag is v0.4.2. Release-notes item: exact unit boundaries move to the larger unit (1 MiB → `1.0 MB`, 1024 B → `1.0 KB`). 3 mutation probes 3/3 red + control green; ~40m against a 1.5–2h box. Card table, work log, remaining-candidate triage and probes: the Batch C section of TODO.md. |
| 2026-12-17 | Batch C part 2: probe-first cards (`port/display-fixes`) | upstream `55aa7776`, `6e36673c`, `bcc19c65`, `f8c2fd3b` | **PORTED — 4 cards + 1 fixup on branch; merge + v0.4.2 tag pending** | E1 `55aa7776`→`690c3761` (failed scans no longer leave another listing's rows actionable; miss-branch clearing + wrapped `scanErr`), E2 `6e36673c`→`082c86d1` (LRU-bound in-memory cache), E3 `bcc19c65`→`df5011f0` (unconditional stale-row clearing + resize re-clamp), E4 `f8c2fd3b`→`791a6204` (walk stops at mount points like `du -x`; schema 6→7). Two lessons: **a ported test can pin behavior from a different commit** — E2's evicted-directory test needs E1's clearing, so the branch was reset and E1 ported first; and **a worktree-only gate removal never reaches the commit** — E2 shipped `memory_cache_test.go` with its darwin gate, silently skipping the 5 LRU tests on Linux CI, fixed by E2f `13e9b2dd`. Deviations: delete/multi-select surface dropped everywhere it appeared (dua removed it at the fork); upstream's darwin-gated test files (`selection_navigation_test.go`, `rescan_failure_test.go`, `crossmount_test.go`) re-derived or un-gated via their `fileDevice`/`spotlightQueryRunner` seams; E4's ZFS-hostile `>= 1 MiB` assertion re-based on `getActualFileSize` (D-2 pattern; a 1 MiB file measures 512 B here); `scanHome` helper ported with the mole-→dua- prefix. Dispositions of the rest: `861230e8` **SKIP for Linux** (`overviewDuIgnoreNames` holds only macOS iCloud "Mobile Documents", so the flag can never be true here); hardlink pair `e20f61f6`+`3c4f01d8` **deferred** (defect confirmed at code level — per-child caches dedupe with independent seen maps — but ~24 markers, `3c4f01d8` is macOS-Home-shaped and now touches `crossmount_test.go`, `e20f61f6` expects `scanResult.hasSharedFiles` dua lacks → re-derive); cache-identity pair `d6bb624b`+`30d10f8e` **deferred** (must land together, ~16 markers, L-2 tension). 10 mutation probes across the 4 cards, all red, controls green. Card table, work log and e2e: the Batch C part 2 section of TODO.md. Runtime verification of the full branch (built binaries through the router's real invocations) then caught two more: the C4 port had made `dua version` unreachable — `parseArgs` rejects every positional but dua's `main()` checks `version` *after* it returns, and the router's update sanity check depends on it, so **every `dua update` would have rolled back a successful install** — fixed by `d7343416` (one-positional exemption, test-pinned); and watch NDJSON lines carried empty `version`/`commit` (pre-existing; the one-shot path stamps, the stream did not) — fixed by `cba34bf6` (stamp + `io.Writer` seam + test). Lesson: green tests and probes do not prove the binary runs — exercise the router's real invocations, and nothing in the suite pinned the version path. |
|------|----------|---------|----------|--------|
| 2026-10-09 | Partial-coverage chain **closed and released as v0.3.0** | upstream range `cf6165b2`…`53c4d362`, closed in dua by `8e69e0e5` (`C-3` docs), `8817684d`/`67b4c328` (`D-1`/`D-2`), `6c089bba` (`F-1`), `e71986ea` (darwin workflow) | **PORTED — RELEASED** | `main` = `e71986ea` (fast-forward from the branch), annotated tag `v0.3.0`, release <https://github.com/Lawlietr/dua/releases/tag/v0.3.0> with linux amd64/arm64 + darwin arm64 (6 assets; `upload-darwin.yml` run 37922128400 green, incl. the macos-14 smoke job). Verified from the **published assets**, not the local build: both `.sha256` match, `dua version` reports `v0.3.0`/`e71986ea`, `/etc` output is byte-for-byte the pre-chain measurement (`459 rows / 29,851,690,614 B`) with `total_files: 796 / 1,394,335 B` added, `unshare -U` yields `scan_status: partial`. Two release traps now recorded in TODO.md: a green CI badge is not a release (the tag is), and `releases/latest/download/<asset>` only resolves inside the newest release — which is why the darwin workflow had to stop naming `v0.2.0`. |
| 2026-10-09 | Partial-coverage chain, card `D-2` (the test + README halves) | upstream `318ee925`, `b77a48d7` (test + README halves; no source hunks) | **PORTED** | dua `6a9403ba`: `TestPartialScanCoverageSurvivesEntryLimit` and `TestPartialNavigationRefreshRecoversCoverage`, both running (not skipping) under root CI via `runTestWithoutPrivileges`. First rule from this card: **which path builds a row decides what that row means.** The card predicted dua would disagree with upstream's `0` / `unavailable` fixture; measured, the directory-listing paths (live scan, `performDirectoryScanForJSON`) produce exactly upstream's shape, and only the *overview measurement* path carries the directory's own blocks — so upstream's assertions transfer verbatim here and only the byte arithmetic was re-derived (`st_blocks` under-reports here, so expected totals are summed with `getActualFileSize`). The one genuine divergence is a policy: upstream re-scans any partial parent on `goBack`, dua classifies a permission denial as durable and lets `R` retry; the test pins both halves. Verified end-to-end with the built binary under `unshare -U` (`scan_status: partial` on the document, every row listed, unreadable row `unavailable`). 8 mutation probes: 7 red; the one that stayed green is recorded in TODO.md as what this test does **not** pin. README + README.zh-TW updated. Ran ~55m against a 45m box. |
| 2026-10-09 | Partial-coverage chain, card `C-2` (JSON coverage contract) | upstream `1cbaad5e` (3 of its 4 hunks) | **PORTED, one hunk declined** | dua `6312713b`: `scan_status` on the analyze JSON document and on each entry, using `scanState.String()` so the CLI, TUI and scripts branch on one vocabulary. Two deviations were required: the overview document derives coverage with `entryScanState()` (dua injects pending rows as `-1`, while upstream's `scanHasPartialEntries()` presumes measured sizes), and an overview cache hit reuses the **stored** state (upstream's cache read returns bytes only; recomputing from "bytes with no error" would undo `B-2` on that path). The `MarshalText` hunk is declined — probed first: `scanState` is also dua's on-disk cache type, so marshalling it rewrites the cache format and every cache read then fails to decode, silently. Upstream's fixture expectation for an unreadable directory (`0` / `unavailable`) is not what a dua walk produces (it can stat the directory itself → its own blocks + `partial`), so the ported test asserts the invariant rather than the borrowed numbers. **[Corrected by `D-2`:] that is true of the overview measurement path only — the directory-listing paths do produce upstream's shape. Measure the row shape per path instead of importing it from either project.** |
| 2026-10-09 | Partial-coverage chain, card `B-3` (child caches under a refresh) | upstream `f5b4130c` (both of its halves) | **PORTED** | dua `1499e33e`: `scanSubdirWithCache` dropped a subtree's stored measurement whenever a cache-bypassing pass (the `R` key) could not finish that subtree, so a permission denial on refresh threw away the only measurement of bytes that were readable a moment ago. Porting note: upstream's change is a guard *and* a test that switches its scan to `scanCacheBypass` — the drop branch never runs under the reuse policy, so only copying the source line would have produced a test that cannot fail. The new test sits two levels deep because `R` invalidates the scanned directory and its direct children first, and it asserts cache-file presence rather than byte counts so it does not self-skip on filesystems that under-report allocation. |
| 2026-10-09 | Partial-coverage chain, card `C-1` (measurement-failure diagnostics) | upstream `53c4d362` (2 of its 4 parts) | **PORTED, narrowed by re-derivation** | dua `efe025a8`. Ran as a re-derivation and was **not** a no-op: `53c4d362`'s size labels had already landed via `A-3`, but its diagnostic half had not, so an overview failure printed `Partial size for /home/x: du failed …: exit status 1` — no actionable cause, and long enough to wrap the header. Landed `duError` (carries the strerror from the first `du:` stderr line; `Unwrap` returns the cause so classification and the `B-2` cache decision are unchanged), `measurementErrorReason` (timeout / cancelled / access denied classified first, du's own text only as fallback), row-name instead of full path, and `writeOverviewStatus` which keeps the header on one line. **Not ported:** `a4350259` (space as multi-select) — dua's `KeySpace` is the filter input and the multi-select/Trash surface was removed at the fork; `b77a48d7` — touches `README.md` + a test only, so it is not a display card; it moves to `D-2`, whose test asserts `document.ScanStatus` and therefore needs `C-2` first. 6 new tests, 5 mutation probes all caught, `make check` green, and an end-to-end probe under `unshare -U` at 70 columns. Ran ~50m against a 30m box: the re-derivation was ~15m, the work it found was not — a re-derivation card should be sized as probe **plus one fix**. |
| 2026-10-04 | A-layer: CLI help, status network/JSON, overview perf | dua `55d62acd`, `a9529a0f`, `b5608780`, `a4593718`, `676829c8` | **PORTED** | Self-contained, Linux-relevant fixes. Ported as a batch on branch `port/a-layer-upstream`; `make check` green; both binaries verified running. |
| 2026-10-09 | Correction of the A-layer mapping (see note below) | upstream `4e4646b2`, `4f7d853a`, `1a1c7300`, `f2527b02`, `a6f37ec1`, `7d08959d` | **DOC FIX** | The 2026-10-04 row listed **dua** hashes as if they were upstream ones. Actual mapping: `676829c8` ← `a6f37ec1`; `b5608780` ← `1a1c7300` + test `f2527b02` (upstream changed `mo-applets/metrics.go`, dua ported it into `cmd/status/metrics_network.go`); `4f7d853a` (`status --json` without a TTY) was **already** in dua; `55d62acd` (router help) and `a9529a0f`/`a4593718` have **no upstream twin** — the former is dua-router-only, the latter two were written against an upstream history that no longer contains them. |
| 2026-10-09 | UI/UX: spinner glyph set + single animation loop | dua `9952bdde`, `e2994ff1` ← upstream `7d08959d`, `6aa93263`, `19f14e40` | **PORTED** | `6aa93263`/`19f14e40` replace the dual animation loop; `startTick` + `tickRunning` guard, `Init` → `initializeMsg` handoff. Ported upstream's `scheduledTickCount`-based regression tests, adapted to dua's model; `make check` green; TUI smoke-tested through a pty. (The claim in this row's first edit — that `d534c30b` was "superseded" by these two — was wrong: `d534c30b` is about pending overview rows and has nothing to do with the loop count; see the 2026-10-09 fork-history row below.) |
| 2026-10-09 | Fork-history check on the "pending rows" pair | upstream `1cef46a9`, `53383db2` (published twins of `99a9471d`, `d534c30b`) | **ALREADY IN THE TREE — no port needed** | Both twins are ancestors of dua's fork base, so dua inherited the `--` placeholder and then the animated `scanning` row. Verified three ways: `git merge-base --is-ancestor` on all four hashes, `git log -S 'scanning", spinnerFrames' -- cmd/analyze/view.go` (lands on `53383db2`, not on any dua commit), and a block-level diff of `view.go` against `d534c30b` — the only difference is `A-3`'s `measuredSizeLabel`. `TestOverviewPendingSizeUsesScanningSpinner` already pins the behaviour. **Process lesson**: several hashes in the backlog predate an upstream history rewrite, so a card can look open purely because its hash is no longer on the published line. Before sizing a card, run the ancestry check and a `-S` payload search. |
| 2026-10-09 | Partial-coverage chain, card `B-2` (cache partial scans) | upstream `50c89d9b`, `20ac485b` | **PORTED, with two deliberate deviations** | dua `1a43a9c1`. Reuse is decided by the **cause** of a coverage gap: `scanResult.partial` (a permission denial explains part of it → the measured bytes are a reusable lower bound) vs `transientFailure` (a gap may clear → `NeedsRefresh`), with `scanResult.persistable()` as the single decision point for the cache write, the model snapshot and the overview snapshot. **Not ported:** (a) upstream's `dirScanCacheEntry.Partial` string — dua's subtree cache *is* `cacheEntry`, which has carried `State` since `A-3`, so a second marker would be a second source of truth; (b) upstream's `cachePolicyFor("test")` invalidation — dua has no `test` cache policy and its tests assert the opposite (child caches survive) as shipped behaviour. `cacheSchemaVersion` 4 → 5 for the overview store only (a pre-B-2 snapshot can hold an unmarked lower bound; the subtree format is unchanged). Found two real bugs on the way: `loadCachedSubdirResult` dropped the stored `State`, so every cached partial read back as **complete** (broken since `A-3` first wrote it), and `du`'s stderr was discarded, so a `du` failure — i.e. every large tree, which is measured with `du` — classified as transient and no partial would ever have been cached in practice. `make check` green; 8 new tests; three mutation probes, one per gate, each red; functional probes with `unshare -U` (no CAP_DAC_OVERRIDE) plus a strace-confirmed cache read. Card time ~65m against a 90–120m estimate, because the policy decision had been written into the card first — the `A-2b` lesson held. |
| 2026-10-09 | Partial-coverage chain, cards `A-4` (live-scan events) | upstream `13f068ac` | **PORTED** | `cbeb4769`: `readLiveScanInitialEntries` returns a `scanResult` and tracks its own coverage; `runLiveScan` keeps an unscannable target as an `scanUnavailable` row, copies target state onto entries, reports the final state; `liveScanStartMsg.state` feeds `m.scanState`. Deviation: the same commit's `largeFileMinSize` parameter removals are not ported (they belong to an unported chain; dua still passes it). The hard-error branch is ported for parity but no dua fixture reaches it — the measure helpers return typed partial/unavailable results rather than errors. 2 new tests, one of which runs under root CI; green as root and under `unshare -U`. |
| 2026-10-09 | Partial-coverage chain, cards `A-1`–`A-3` + the `B-1` cache half | upstream `cf6165b2` (state type + model), `155a0cca`, `d04453f1`, `580b8eb0` (model/view), `50c89d9b` (cache part) | **PARTLY PORTED** | Ported as time-boxed cards on `port/a-layer-upstream` (`4d7f5b66`, `4cf39ec5`, `00d0e973`, plus this one): `scanState`/`measurementState`, partial `du` bytes survive instead of being re-walked, `dirEntry.State`/`scanResult.State`/`m.scanState`, coverage-aware size labels, cache schema v4. Not ported: upstream already had this state, so its view/JSON halves assume it — dua adds the display decisions itself (see the card work log in TODO.md). Superseded the same day: `B-2`/`B-3`/`C-*`/`D-*` all closed and the chain shipped as v0.3.0 (top row). |
| 2025-08-28 | A: Status stale-process | `390294d5`, `eb20146b` (+ older hashes `b3dc7f31`…`455e6627` now stale) | **REVIEW** | Smaller/self-contained than the original A set; re-check against current upstream before porting. |
| 2025-08-28 | B: Analyze snapshot | `a6d59d49`, `03311d45`, `e9f52994` (+ older hashes `a300f00c`…`608d5d04` now stale) | **REVIEW** | May depend on snapshot infra; verify self-containment against current HEAD. |
| 2025-08-28 | C: UI/UX | `99a9471d`, `d534c30b`, `8a2b84b1` (+ older hashes `785b84c4`…`1e0d23c9` now stale) | **CLOSED 2026-10-09 — nothing to port** | `8a2b84b1` is a no-op for dua (bash `lib/core/ui.sh`); `99a9471d`/`d534c30b` were already inherited via their published twins `1cef46a9`/`53383db2` (see the fork-history row). |

**Current policy**: Prefer small, self-contained, Linux-relevant fixes ported as a batch on a feature branch (never directly to `main`), worked as time-boxed cards (≤ 90 minutes each, each ending green and committed). The partial-coverage chain is closed and shipped in v0.3.0. Batch A (`port/status-network`: upstream `2a436ac9`, `e94ab40b`, `eb20146b`) closed 2026-10-28, and it re-taught two lessons: a card sized years ago must be re-derived before it is trusted (`P1-1` was not a pick at all — dua lacks upstream's whole `processEnrichment` layer, and the dua-shaped fix is 12 lines), and a prerequisite can hide inside an untriaged backlog (`8893a29f` predates the audit yet is what `P1-2` needs). Batch B (**`P3'` analyze listing quality**: `890ceafe` → `e6b94dc8` → `6307d735`) closed 2026-10-28 and shipped in v0.4.0; Batch C (display & CLI correctness + probe-first cards, `port/display-fixes`) ported 2026-12-17 — 15 code commits, merged into `main` and tagged **v0.4.2** the same day (darwin assets pending a runner retry; the release record and the `current_tag()` router bug it surfaced: the v0.4.2 section of TODO.md); part 2 re-taught two lessons: a ported test can pin behavior from a *different* commit (E2's evicted-directory test needs E1's miss-branch clearing — port in dependency order, the conflict count alone hides it), and a worktree-only gate removal never reaches the commit (E2f: the darwin-gated LRU tests were silently skipped on Linux CI until the fixup). The next batch is `8f2671cd` → `44386098` (~2h), then the hardlink pair (`e20f61f6` → `3c4f01d8`, re-derive) and the cache-identity pair (`d6bb624b` + `30d10f8e`, one card). `P1-2` is parked pending a JSON-contract decision. When closing a card, mark it there and log the real elapsed time; when the estimate and the log disagree, re-size the remaining cards of that stage. Re-derive all upstream hashes from current `upstream/main` before porting, and record the **upstream** hash next to the dua commit that ports it — the 2026-10-09 correction above shows what happens when only local hashes are logged. When an upstream change touches `mo-applets/`, port the equivalent into `cmd/analyze/` / `cmd/status/` instead of skipping it: the two trees diverged, so the upstream path is not the porting target.

### Decision Checklist for Cherry-picking

Before cherry-picking any upstream commit, answer:

1. **Is this a bug fix or performance improvement?** (skip feature additions)
2. **Is it platform-agnostic or Linux-relevant?** (skip macOS-only features)
3. **Does it touch only analyze/status code?** (skip shell scripts)
4. **Is the fix self-contained?** (skip commits that depend on other Mole features)
5. **Can we run `go test ./cmd/analyze ./cmd/status` after cherry-picking?** (verify it compiles)

If any answer is "no", skip the commit.

### Regular Maintenance

- **Frequency**: Review upstream monthly or after major releases
- **Command**: `git log --oneline upstream/main -- cmd/analyze/ cmd/status/` to see new commits
- **Documentation**: Update this section when new commits are cherry-picked
- **Tags**: Keep track of which upstream commits were cherry-picked in git log

## Next Steps

- [x] Include version in `dua status` and `dua analyze` main output (TUI).
- [x] Include version in `dua status` and `dua analyze` JSON output.
- [x] Add `dua update` command to check GitHub and update in-place.
- [x] Port A-layer upstream fixes (CLI help, braille spinner, default-route tunnel accounting, partial one-shot JSON, overview concurrency budget) — branch `port/a-layer-upstream`.
- [x] Port the partial-coverage chain (analyze partial coverage tracking) — worked one time-boxed card at a time (`S0-1`…`D-2`, all 15 closed; it is not workable as a single sitting), plus `F-1` (`total_files` in the analyze JSON).
- [x] Batch A `port/status-network` — routed-interface IP in the network card, idle routed NIC inside the three-row cap, last process sample retained across a failed `ps` (`e94ab40b`, `2a436ac9`, `eb20146b`): two picks and one re-derivation, closed 2026-10-28. Evidence, deviations, and the one mutation probe that stayed green: the Batch A section of [TODO.md](TODO.md).
- [x] Release `v0.3.0` — merged to `main`, tagged, linux + darwin assets published and verified from the downloaded tarballs, hand-written release notes. Procedure and the two release traps: the **v0.3.0** section of [TODO.md](TODO.md).
- [x] Batch B (analyze listing — the batch the `P3'` line above scheduled): `L-1` size units, `L-2` mtime cache refresh, `L-3` every child browsable — branch `port/analyze-listing`, 2026-10-28. `L-3` bumps the analyze cache schema 5 → 6.
- [x] Merge the two open port branches: `port/status-network` (Batch A) landed first, then `port/analyze-listing` (Batch B) rebased onto it and fast-forwarded into `main` on 2026-10-30 (the cards themselves landed 2026-10-28). Only AGENTS.md (decision log, Next Steps) needed re-resolution; the code trees do not overlap (`cmd/status/*` vs `cmd/analyze/*`).
- [x] Release `v0.4.0` — tagged on `3ce92edf` after `test.yml` went green on `main`, linux amd64/arm64 + darwin arm64 published (6 assets), body written by hand, everything verified from the **downloaded** tarballs (sha256 match, `dua version` = `v0.4.0`/`3ce92edf`, `/etc` measurement unchanged at 194 rows / 1,387,786 B / 796 files, and the released analyze binary reports 120 held rows over a 120-child directory where the pre-release build reports 30). Procedure, the four release traps and the three probe-surface traps: the **v0.4.0** section of TODO.md.
- [x] Finish the **v0.4.2** release: merged (`1d08a8d5..0015685d`), tagged, `test.yml` + `release.yml` green, all six assets published and verified from the downloads (linux: sha256, `dua version` = v0.4.2/0015685d, `/etc` = 194 entries / 1,380,227 B / 792 files identical to a same-day local build; darwin: sha256, Mach-O arm64, embedded tag commit), body hand-written and completed by the attach job's macOS section. The darwin attach needed **three** dispatches — the first two (runs 50055836223, 50058809252) were blocked by the hosted-macOS acquisition failure (queued ~15 min, cancelled, 0 steps, `runner_id: 0`; actions/runner#4833 pattern), the third (50062152441) got a runner after ~4.5 min. Details and the body-ordering note: the v0.4.2 section of TODO.md.
- [ ] Router card (next cycle): `current_tag()` in `dua` checks `git rev-parse --git-dir` in the **CWD**, so `dua update` run from any git checkout compares against that repo's tags — in a dua checkout it reported "already up to date" against a v0.4.1 install. Pre-existing since `d2d861b2`. Restrict the check to `$SCRIPT_DIR` or always use the embedded version; pin with a test (router from a tagged checkout vs an older install). Workaround until fixed: run `dua update` from a non-git CWD.
- [ ] Deferred upstream pairs (next cycle, re-derive — do not pick): hardlink double-counting `e20f61f6` → `3c4f01d8` (~24 markers; `3c4f01d8` is macOS-Home-shaped and touches `crossmount_test.go`; `e20f61f6` expects `scanResult.hasSharedFiles` dua lacks) and cache identity `d6bb624b` + `30d10f8e` (must land together; `30d10f8e` has tension with L-2). `861230e8` is SKIP for Linux (macOS iCloud premise).
- [ ] Next upstream batch: `8f2671cd` → `44386098` (~2h) — `44386098` (defer live-scan sorting) is worth more now than it was when first priced, because `L-3` removed the 30-row listing cap and a 10k-child directory now renders and filters over the whole set (measured: render 201µs → 260µs per frame at 10k entries) — then `P1` (the `P1-2` half is blocked on a product decision, see the decision log) and `P2` (3h).
- [ ] One-off hardening card, on its own: pin `du` to an absolute path (re-derive from `d7e9f6fc`; do **not** cherry-pick it — 28 conflicts, all bash/bats noise).
- [ ] Fold darwin/arm64 into `release.yml`'s build matrix (with macos smoke gate — use `macos-15`; the `macos-14` image was retired 2026-11-02) and delete `upload-darwin.yml`.
