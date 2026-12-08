package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
