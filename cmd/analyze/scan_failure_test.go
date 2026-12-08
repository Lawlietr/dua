package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// These tests pin the dua-portable half of upstream 55aa7776 ("do not leave
// rows from another listing actionable after a failed scan"). The upstream
// selection_navigation_test.go also asserts delete-surface behaviour
// (Backspace targeting, multiSelected, deleteConfirm); dua removed that
// surface at the fork, so those assertions are not ported. The upstream file
// is darwin-gated; nothing here depends on readdir order or platform.

func parentListingModel(t *testing.T, parentDir, lockedPath, keepPath string) model {
	t.Helper()
	if err := os.WriteFile(keepPath, []byte("important"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(lockedPath, 0o755); err != nil {
		t.Fatal(err)
	}
	entries := []dirEntry{
		{Name: "locked", Path: lockedPath, Size: 512, IsDir: true},
		{Name: "keep.bin", Path: keepPath, Size: 4096, IsDir: false},
	}
	large := []fileEntry{{Name: "keep.bin", Path: keepPath, Size: 4096}}
	var filesScanned, dirsScanned, bytesScanned int64
	return model{
		width:         100,
		height:        30,
		path:          parentDir,
		isOverview:    false,
		entriesAll:    entries,
		entries:       entries,
		largeFilesAll: large,
		largeFiles:    large,
		totalSize:     4608,
		totalFiles:    2,
		selected:      0, // locked/
		cache:         make(map[string]historyEntry),
		filesScanned:  &filesScanned,
		dirsScanned:   &dirsScanned,
		bytesScanned:  &bytesScanned,
	}
}

// TestEnterUncachedDirClearsParentRowsOnScanFailure: entering a directory with
// no cached listing must drop the parent's rows before the scan starts, and a
// scan that then fails must render as a scan error — not as the parent's
// listing and not as "Empty directory". Going back must still restore the
// parent snapshot.
func TestEnterUncachedDirClearsParentRowsOnScanFailure(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	parentDir := t.TempDir()
	keepPath := filepath.Join(parentDir, "keep.bin")
	lockedPath := filepath.Join(parentDir, "locked")

	m := parentListingModel(t, parentDir, lockedPath, keepPath)

	updated, _ := m.enterSelectedDir()
	m = updated.(model)

	if m.path != lockedPath {
		t.Fatalf("path = %q, want %q", m.path, lockedPath)
	}
	if len(m.entries) != 0 || len(m.entriesAll) != 0 {
		t.Fatalf("parent entries leaked into uncached child: entries=%+v entriesAll=%+v", m.entries, m.entriesAll)
	}
	if len(m.largeFiles) != 0 || len(m.largeFilesAll) != 0 {
		t.Fatalf("parent largeFiles leaked into uncached child: largeFiles=%+v", m.largeFiles)
	}
	if m.totalSize != 0 || m.totalFiles != 0 {
		t.Fatalf("parent totals leaked: totalSize=%d totalFiles=%d", m.totalSize, m.totalFiles)
	}

	updated, _ = m.Update(liveScanStartMsg{
		id:   m.liveScanID,
		path: lockedPath,
		err:  fs.ErrPermission,
	})
	m = updated.(model)

	view := m.View()
	if strings.Contains(view, "keep.bin") {
		t.Fatalf("parent file leaked into failed child view:\n%s", view)
	}
	if !strings.Contains(view, "Scan failed:") {
		t.Fatalf("expected scan error in view, got:\n%s", view)
	}
	if strings.Contains(view, "Empty directory") {
		t.Fatalf("failed scan must not render as Empty directory:\n%s", view)
	}

	// Navigating back must still restore the parent directory snapshot.
	updated, _ = m.goBack()
	m = updated.(model)
	if m.path != parentDir || len(m.entries) != 2 {
		t.Fatalf("goBack did not restore parent: path=%q entries=%d", m.path, len(m.entries))
	}
}

// TestRefreshFailureClearsStaleRowsAndCache pins the unconditional half of
// upstream bcc19c65: a failed refresh drops the stale rows even when no
// refresh was pending (viewNeedsRefresh unset), resets an active filter so
// the error is not hidden behind "No matches", drops the failed path's
// session-cache entry, and marks the failure transient when it is not a
// permission denial. Re-derived from upstream's darwin-gated
// rescan_failure_test.go; the chmod-based subtest and the delete-surface
// assertions are not ported.
func TestRefreshFailureClearsStaleRowsAndCache(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	stalePath := filepath.Join(dir, "stale.bin")
	entries := []dirEntry{{Name: "stale.bin", Path: stalePath, Size: 2048}}
	large := []fileEntry{{Name: "stale.bin", Path: stalePath, Size: 2048}}
	var filesScanned, dirsScanned, bytesScanned int64
	m := model{
		width:          100,
		height:         24,
		path:           dir,
		entries:        entries,
		entriesAll:     entries,
		largeFiles:     large,
		largeFilesAll:  large,
		totalSize:      2048,
		totalFiles:     1,
		entryFilter:    "stale",
		entryFiltering: true,
		cache: map[string]historyEntry{
			dir: {Entries: entries, LargeFiles: large, TotalSize: 2048},
		},
		filesScanned: &filesScanned,
		dirsScanned:  &dirsScanned,
		bytesScanned: &bytesScanned,
	}

	updated, _ := m.Update(liveScanStartMsg{
		id:   m.liveScanID,
		path: dir,
		err:  errors.New("boom"),
	})
	m = updated.(model)

	if len(m.entries) != 0 || len(m.entriesAll) != 0 {
		t.Fatalf("stale rows survived a failed refresh: entries=%+v", m.entries)
	}
	if len(m.largeFiles) != 0 || len(m.largeFilesAll) != 0 {
		t.Fatalf("stale large files survived a failed refresh: %+v", m.largeFiles)
	}
	if m.entryFilter != "" || m.entryFiltering {
		t.Fatalf("active filter must be reset so the error stays visible: filter=%q filtering=%v", m.entryFilter, m.entryFiltering)
	}
	if _, ok := m.cache[dir]; ok {
		t.Fatal("the failed path must be dropped from the session cache")
	}
	if !m.scanTransient {
		t.Fatal("a non-permission failure must be marked transient")
	}
	if m.scanState != scanUnavailable {
		t.Fatalf("failed listing must be unavailable, got %s", m.scanState)
	}
	view := m.View()
	if !strings.Contains(view, "Scan failed:") {
		t.Fatalf("expected scan error in view, got:\n%s", view)
	}
	if strings.Contains(view, "stale.bin") {
		t.Fatalf("dropped row still rendered:\n%s", view)
	}
}

// TestWindowResizeReclampsEntryAndLargeScrollOffsets ports upstream
// bcc19c65's resize test: shrinking the terminal must keep the selected row
// inside the new viewport, and growing it must clamp a stale scroll offset
// back to 0. Platform-neutral (synthetic rows, no filesystem); the
// multiSelected fields it also reset do not exist in dua.
func TestWindowResizeReclampsEntryAndLargeScrollOffsets(t *testing.T) {
	dir := "/tmp/resize-fixture"
	const itemCount = 40
	entries := make([]dirEntry, itemCount)
	largeFiles := make([]fileEntry, itemCount)
	for i := range itemCount {
		name := fmt.Sprintf("item-%02d.bin", i)
		p := filepath.Join(dir, name)
		size := int64(itemCount-i) * 1024
		entries[i] = dirEntry{Name: name, Path: p, Size: size}
		largeFiles[i] = fileEntry{Name: name, Path: p, Size: size}
	}

	m := model{
		path:          dir,
		width:         100,
		height:        30,
		entries:       entries,
		entriesAll:    entries,
		largeFiles:    largeFiles,
		largeFilesAll: largeFiles,
		totalSize:     1 << 20,
		selected:      18,
		offset:        0,
		largeSelected: 18,
		largeOffset:   0,
	}

	// Shrink height so index 18 would fall outside [0, viewport) without re-clamping.
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 12})
	m = updated.(model)

	entryVP := calculateViewport(m.height, false)
	if m.offset <= 0 || m.selected < m.offset || m.selected >= m.offset+entryVP {
		t.Fatalf("entry selection %d outside resized viewport [%d, %d)", m.selected, m.offset, m.offset+entryVP)
	}
	if view := m.View(); !strings.Contains(view, "item-18.bin") {
		t.Fatalf("selected entry missing from View() after shrink:\n%s", view)
	}

	largeVP := calculateViewport(m.height, true)
	if m.largeOffset <= 0 || m.largeSelected < m.largeOffset || m.largeSelected >= m.largeOffset+largeVP {
		t.Fatalf("large-file selection %d outside resized viewport [%d, %d)", m.largeSelected, m.largeOffset, m.largeOffset+largeVP)
	}
	m.showLargeFiles = true
	if view := m.View(); !strings.Contains(view, "item-18.bin") {
		t.Fatalf("selected large file missing from View() after shrink:\n%s", view)
	}

	// Grow height beyond list length so an old scroll offset clamps back down to 0.
	short := entries[:12]
	shortLarge := largeFiles[:12]
	m.showLargeFiles = false
	m.entries = short
	m.entriesAll = short
	m.largeFiles = shortLarge
	m.largeFilesAll = shortLarge
	m.selected = 11
	m.offset = 6
	m.largeSelected = 11
	m.largeOffset = 5

	updated, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updated.(model)
	if m.offset != 0 {
		t.Fatalf("expected entry offset clamped to 0 after growing terminal, got %d", m.offset)
	}
	if m.largeOffset != 0 {
		t.Fatalf("expected large-file offset clamped to 0 after growing terminal, got %d", m.largeOffset)
	}
}

// TestScanFailureDropsRowsPendingRefresh: applyScanFailure's other half — when
// the failing scan was a refresh (viewNeedsRefresh set), the rows kept only
// while the refresh was pending are dropped with the refresh, and the empty
// listing is marked unavailable so it cannot be acted on as measured data.
func TestScanFailureDropsRowsPendingRefresh(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()

	var filesScanned, dirsScanned, bytesScanned int64
	m := model{
		width:            100,
		height:           30,
		path:             dir,
		entriesAll:       []dirEntry{{Name: "stale.bin", Path: filepath.Join(dir, "stale.bin"), Size: 4096, IsDir: false}},
		entries:          []dirEntry{{Name: "stale.bin", Path: filepath.Join(dir, "stale.bin"), Size: 4096, IsDir: false}},
		largeFilesAll:    []fileEntry{{Name: "stale.bin", Path: filepath.Join(dir, "stale.bin"), Size: 4096}},
		largeFiles:       []fileEntry{{Name: "stale.bin", Path: filepath.Join(dir, "stale.bin"), Size: 4096}},
		totalSize:        4096,
		totalFiles:       1,
		viewNeedsRefresh: true,
		cache:            make(map[string]historyEntry),
		filesScanned:     &filesScanned,
		dirsScanned:      &dirsScanned,
		bytesScanned:     &bytesScanned,
	}

	updated, _ := m.Update(liveScanStartMsg{
		id:   m.liveScanID,
		path: dir,
		err:  errors.New("boom"),
	})
	m = updated.(model)

	if len(m.entries) != 0 || len(m.entriesAll) != 0 {
		t.Fatalf("pending-refresh rows survived a failed refresh: entries=%+v", m.entries)
	}
	if m.totalSize != 0 || m.totalFiles != 0 {
		t.Fatalf("totals survived a failed refresh: totalSize=%d totalFiles=%d", m.totalSize, m.totalFiles)
	}
	if m.viewNeedsRefresh {
		t.Fatal("viewNeedsRefresh must be cleared with the dropped rows")
	}
	if m.scanState != scanUnavailable {
		t.Fatalf("empty failed listing must be unavailable, got %s", m.scanState)
	}
	view := m.View()
	if !strings.Contains(view, "Scan failed:") {
		t.Fatalf("expected scan error in view, got:\n%s", view)
	}
	if strings.Contains(view, "stale.bin") {
		t.Fatalf("dropped row still rendered:\n%s", view)
	}
}
