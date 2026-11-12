package main

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func (m *model) scheduleOverviewScans() tea.Cmd {
	if !m.inOverviewMode() {
		return nil
	}
	availableSlots := maxConcurrentOverview - len(m.overviewScanningSet)
	if availableSlots <= 0 {
		m.overviewScanning = true
		return nil
	}

	var pendingIndices []int
	for i, entry := range m.entries {
		if entry.Size < 0 && !m.overviewScanningSet[entry.Path] {
			pendingIndices = append(pendingIndices, i)
			if len(pendingIndices) >= availableSlots {
				break
			}
		}
	}

	if len(pendingIndices) == 0 {
		m.overviewScanning = len(m.overviewScanningSet) > 0
		if !hasPendingOverviewEntries(m.entries) {
			m.sortOverviewEntriesBySize()
			if m.scanState != scanComplete {
				// This is as complete as the list is going to get: saying "Ready"
				// over a lower bound would claim more than was measured.
				m.status = scanSummary(m.totalSize, m.scanState)
			} else {
				m.status = "Ready"
			}
		}
		return nil
	}

	var cmds []tea.Cmd
	for _, idx := range pendingIndices {
		entry := m.entries[idx]
		m.overviewScanningSet[entry.Path] = true
		cmd := scanOverviewPathCmd(entry.Path, idx)
		cmds = append(cmds, cmd)
	}

	m.overviewScanning = true
	remaining := 0
	for _, e := range m.entries {
		if e.Size < 0 {
			remaining++
		}
	}
	if len(pendingIndices) > 0 {
		firstEntry := m.entries[pendingIndices[0]]
		if len(pendingIndices) == 1 {
			m.status = fmt.Sprintf("Scanning %s..., %d left", firstEntry.Name, remaining)
		} else {
			m.status = fmt.Sprintf("Scanning %d directories..., %d left", len(pendingIndices), remaining)
		}
	}

	cmds = append(cmds, m.startTick())
	return tea.Batch(cmds...)
}

func (m model) Init() tea.Cmd {
	// Init receives a copy. Start work through Update so the running model
	// retains the tick guard before any scan completion can refill the queue.
	return func() tea.Msg {
		return initializeMsg{}
	}
}

func (m model) scanCmd(path string) tea.Cmd {
	return func() tea.Msg {
		if cached, err := loadCacheFromDisk(path); err == nil {
			result := scanResult{
				State:      cached.State,
				Entries:    cached.Entries,
				LargeFiles: cached.LargeFiles,
				TotalSize:  cached.TotalSize,
				TotalFiles: cached.TotalFiles,
			}
			if cached.NeedsRefresh {
				return scanResultMsg{path: path, result: result, err: nil, stale: true}
			}
			return scanResultMsg{path: path, result: result, err: nil}
		}

		if stale, err := loadStaleCacheFromDisk(path); err == nil {
			result := scanResult{
				State:      stale.State,
				Entries:    stale.Entries,
				LargeFiles: stale.LargeFiles,
				TotalSize:  stale.TotalSize,
				TotalFiles: stale.TotalFiles,
			}
			return scanResultMsg{path: path, result: result, err: nil, stale: true}
		}

		return startLiveScanCmd(path, m.filesScanned, m.dirsScanned, m.bytesScanned, m.currentPath)()
	}
}

func (m model) scanFreshCmd(path string) tea.Cmd {
	return func() tea.Msg {
		return startLiveScanCmd(path, m.filesScanned, m.dirsScanned, m.bytesScanned, m.currentPath)()
	}
}

func (m model) scanBypassingCacheCmd(path string) tea.Cmd {
	return func() tea.Msg {
		return startLiveScanCmdWithPolicy(path, m.filesScanned, m.dirsScanned, m.bytesScanned, m.currentPath, scanCacheBypass)()
	}
}

func tickCmd() tea.Cmd {
	return tea.Tick(uiTickInterval, func(t time.Time) tea.Msg {
		return tickMsg(t)
	})
}

// startTick arms the animation loop only when none is running. Each loop
// re-arms itself while work remains, so a second one would double the
// spinner speed. Every scan, navigation, and refresh entry point shares
// this guard, including overview refills before the first tick arrives.
func (m *model) startTick() tea.Cmd {
	if m.tickRunning {
		return nil
	}
	m.tickRunning = true
	return tickCmd()
}

func (m *model) cancelLiveScan() {
	if m.liveScanCancel != nil {
		m.liveScanCancel()
	}
	m.liveScanID = 0
	m.liveScanCancel = nil
	m.liveScanEvents = nil
	m.liveScanningPaths = nil
	m.autoSortLiveEntries = false
}

func (m model) isCurrentLiveScan(id int64, path string) bool {
	return id != 0 && id == m.liveScanID && path == m.path && m.liveScanEvents != nil
}

func (m *model) noteLiveCursorMove() {
	if m.scanning && !m.showLargeFiles && m.liveSortMode == liveSortFreezeOnMove {
		m.autoSortLiveEntries = false
	}
}

func (m *model) applyLiveChildProgress(entry dirEntry) {
	m.applyLiveChildSize(entry, false, scanResult{})
}

func (m *model) applyLiveChildUpdate(entry dirEntry, result scanResult) {
	m.applyLiveChildSize(entry, true, result)
}

func (m *model) ensureLiveEntryBacking() {
	if m.entriesAll == nil {
		m.entriesAll = slices.Clone(m.entries)
	}
}

func (m *model) applyLiveChildSize(entry dirEntry, complete bool, result scanResult) {
	if complete && entry.State != scanComplete {
		m.scanState = scanPartial
		if result.transientFailure {
			m.scanTransient = true
		}
	}
	if complete && m.liveScanningPaths != nil {
		delete(m.liveScanningPaths, entry.Path)
	}

	m.ensureLiveEntryBacking()
	previousSize := int64(-1)
	found := false
	for i := range m.entriesAll {
		if m.entriesAll[i].Path == entry.Path {
			previousSize = m.entriesAll[i].Size
			m.entriesAll[i] = entry
			found = true
			break
		}
	}
	if !found {
		m.entriesAll = append(m.entriesAll, entry)
	}

	m.totalSize += max(entry.Size, 0) - max(previousSize, 0)
	if complete && result.TotalFiles > 0 {
		m.totalFiles += result.TotalFiles
	}
	if complete && (len(result.Entries) > 0 || len(result.LargeFiles) > 0 || result.TotalSize > 0 || result.TotalFiles > 0) {
		childResult := result
		childResult.Entries = filterNonEmptyEntries(result.Entries)
		m.putCache(entry.Path, historyEntryFromScanResult(entry.Path, childResult, m.cache[entry.Path], true))
	}
	if m.autoSortLiveEntries {
		m.sortLiveEntriesForActiveMode()
	} else {
		m.applyEntryFilter()
	}
	m.clampEntrySelection()
	m.status = fmt.Sprintf("Scanning %s...", displayPath(m.path))
}

// applyScanFailure leaves nothing actionable that is not a listing of m.path:
// stale rows, filters, selections, and cached snapshots for m.path are dropped
// so View surfaces the scan error instead of outdated items.
func (m *model) applyScanFailure(err error) {
	m.scanErr = fmt.Sprintf("Scan failed: %v", err)
	m.status = m.scanErr
	m.entriesAll = nil
	m.entries = nil
	m.largeFilesAll = nil
	m.largeFiles = nil
	m.resetEntryFilter()
	m.resetLargeFilter()
	m.totalSize = 0
	m.totalFiles = 0
	m.selected = 0
	m.offset = 0
	m.largeSelected = 0
	m.largeOffset = 0
	m.viewNeedsRefresh = false
	m.scanTransient = isTransientFailure(err)
	delete(m.cache, m.path)
	m.scanState = scanUnavailable
}

func (m *model) finishLiveScan(result scanResult) {
	pinFirstRow := m.liveSortMode == liveSortFreezeOnMove && m.autoSortLiveEntries
	m.scanning = false
	m.scanErr = ""
	m.liveScanID = 0
	m.liveScanCancel = nil
	m.liveScanEvents = nil
	m.liveScanningPaths = nil
	m.autoSortLiveEntries = false

	filteredEntries := filterNonEmptyEntries(result.Entries)
	result.Entries = filteredEntries
	selectedPath := m.selectedEntryPath()
	m.entriesAll = filteredEntries
	m.largeFilesAll = result.LargeFiles
	m.totalSize = result.TotalSize
	m.scanState = result.State
	m.scanTransient = result.transientFailure
	m.totalFiles = result.TotalFiles
	m.viewNeedsRefresh = false
	m.applyEntryFilter()
	m.applyLargeFilter()
	if pinFirstRow {
		m.selected = 0
		m.offset = 0
	} else if selectedPath != "" {
		m.selectEntryPath(selectedPath)
	}
	cached := historyEntryFromScanResult(m.path, result, m.cache[m.path], false)
	m.putCache(m.path, cached)
	// The view mutates its backing arrays when rows are removed. The writer
	// shares the immutable history snapshot instead of racing those changes.
	result.Entries = cached.Entries
	result.LargeFiles = cached.LargeFiles
	if result.persistable() && m.totalSize > 0 {
		if m.overviewSizeCache == nil {
			m.overviewSizeCache = make(map[string]int64)
		}
		// The in-memory map holds sizes only, so a lower bound stays out of it.
		if result.State == scanComplete {
			m.overviewSizeCache[m.path] = m.totalSize
		}
		go func(path string, size int64, partial bool) {
			_ = storeOverviewMeasurement(path, size, partial)
		}(m.path, m.totalSize, result.State != scanComplete)
	}
	go func(path string, scan scanResult) {
		_ = saveCacheToDisk(path, scan)
	}(m.path, result)
	m.status = scanSummary(m.totalSize, m.scanState)
}

func (m *model) sortLiveEntriesForActiveMode() {
	m.ensureLiveEntryBacking()
	selectedPath := ""
	if m.liveSortMode == liveSortContinuous {
		selectedPath = m.selectedEntryPath()
	}
	sortDirEntriesBySize(m.entriesAll)
	m.applyEntryFilter()
	if m.liveSortMode == liveSortFreezeOnMove {
		m.selected = 0
		m.offset = 0
		return
	}
	if selectedPath == "" {
		return
	}
	m.selectEntryPath(selectedPath)
}

func (m model) selectedEntryPath() string {
	if len(m.entries) == 0 || m.selected < 0 || m.selected >= len(m.entries) {
		return ""
	}
	return m.entries[m.selected].Path
}

func (m *model) selectEntryPath(path string) {
	for i, entry := range m.entries {
		if entry.Path == path {
			m.selected = i
			break
		}
	}
	m.clampEntrySelection()
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case initializeMsg:
		if m.inOverviewMode() {
			return m, m.scheduleOverviewScans()
		}
		return m, tea.Batch(m.scanCmd(m.path), m.startTick())
	case tea.KeyMsg:
		return m.updateKey(msg)
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.clampEntrySelection()
		m.clampLargeSelection()
		return m, nil
	case scanResultMsg:
		if msg.path != "" && msg.path != m.path {
			if msg.err == nil {
				filteredEntries := filterNonEmptyEntries(msg.result.Entries)
				result := msg.result
				result.Entries = filteredEntries
				m.putCache(msg.path, historyEntryFromScanResult(msg.path, result, m.cache[msg.path], msg.stale))
			}
			return m, nil
		}
		m.scanning = false
		if msg.err != nil {
			m.applyScanFailure(msg.err)
			return m, nil
		}
		m.scanErr = ""
		filteredEntries := filterNonEmptyEntries(msg.result.Entries)
		result := msg.result
		result.Entries = filteredEntries
		selectedPath := m.selectedEntryPath()
		m.entriesAll = filteredEntries
		m.entries = filteredEntries
		m.largeFilesAll = msg.result.LargeFiles
		m.largeFiles = msg.result.LargeFiles
		m.totalSize = msg.result.TotalSize
		m.scanState = msg.result.State
		m.scanTransient = result.transientFailure
		m.totalFiles = msg.result.TotalFiles
		m.viewNeedsRefresh = msg.stale
		// Re-narrow to the active query if a background refresh landed while a
		// filter is showing; each is a no-op (restores the full list) when its
		// query is empty.
		m.applyEntryFilter()
		m.applyLargeFilter()
		m.selectEntryPath(selectedPath)
		m.putCache(m.path, historyEntryFromScanResult(m.path, result, m.cache[m.path], msg.stale))
		if result.persistable() && m.totalSize > 0 {
			if m.overviewSizeCache == nil {
				m.overviewSizeCache = make(map[string]int64)
			}
			if result.State == scanComplete {
				m.overviewSizeCache[m.path] = m.totalSize
			}
			go func(path string, size int64, partial bool) {
				_ = storeOverviewMeasurement(path, size, partial)
			}(m.path, m.totalSize, result.State != scanComplete)
		}

		if msg.stale {
			m.status = fmt.Sprintf("Loaded cached data for %s, refreshing...", displayPath(m.path))
			m.scanning = true
			if m.totalFiles > 0 {
				m.lastTotalFiles = m.totalFiles
			}
			atomic.StoreInt64(m.filesScanned, 0)
			atomic.StoreInt64(m.dirsScanned, 0)
			atomic.StoreInt64(m.bytesScanned, 0)
			if m.currentPath != nil {
				m.currentPath.Store("")
			}
			return m, tea.Batch(m.scanFreshCmd(m.path), m.startTick())
		}

		m.status = scanSummary(m.totalSize, m.scanState)
		return m, nil
	case liveScanStartMsg:
		if msg.path != m.path {
			if msg.cancel != nil {
				msg.cancel()
			}
			return m, nil
		}
		m.cancelLiveScan()
		if msg.err != nil {
			m.scanning = false
			m.applyScanFailure(msg.err)
			return m, nil
		}
		m.scanErr = ""
		m.liveScanID = msg.id
		m.liveScanCancel = msg.cancel
		m.liveScanEvents = msg.events
		m.liveScanningPaths = make(map[string]bool, len(msg.scanningPaths))
		for _, path := range msg.scanningPaths {
			m.liveScanningPaths[path] = true
		}
		m.autoSortLiveEntries = true
		selectedPath := ""
		if m.liveSortMode == liveSortContinuous {
			selectedPath = m.selectedEntryPath()
		}
		m.entriesAll = slices.Clone(msg.entries)
		m.largeFilesAll = slices.Clone(msg.largeFiles)
		m.totalSize = msg.totalSize
		// The listing carries coverage that the entry list cannot show: a child the
		// scan could not stat produced no row at all, so entries alone cannot reveal
		// the gap. Take whichever signal is worse.
		m.scanState = msg.state
		m.scanTransient = msg.transient
		if entryState := entryScanState(msg.entries); entryState > m.scanState {
			m.scanState = entryState
		}
		m.totalFiles = msg.totalFiles
		m.viewNeedsRefresh = false
		m.scanning = true
		m.status = fmt.Sprintf("Scanning %s...", displayPath(m.path))
		m.sortLiveEntriesForActiveMode()
		m.applyLargeFilter()
		if selectedPath != "" {
			m.selectEntryPath(selectedPath)
		}
		m.clampEntrySelection()
		return m, waitLiveScanEventCmd(msg.events)
	case liveScanEventMsg:
		if !m.isCurrentLiveScan(msg.id, msg.path) {
			return m, nil
		}
		switch msg.kind {
		case liveScanChildProgress:
			m.applyLiveChildProgress(msg.entry)
			return m, waitLiveScanEventCmd(m.liveScanEvents)
		case liveScanChildDone:
			m.applyLiveChildUpdate(msg.entry, msg.result)
			return m, waitLiveScanEventCmd(m.liveScanEvents)
		case liveScanComplete:
			m.finishLiveScan(msg.result)
			return m, nil
		case liveScanFailed:
			m.status = fmt.Sprintf("Scan failed: %v", msg.err)
			return m, waitLiveScanEventCmd(m.liveScanEvents)
		default:
			return m, waitLiveScanEventCmd(m.liveScanEvents)
		}
	case overviewSizeMsg:
		delete(m.overviewScanningSet, msg.Path)

		// A measurement that stopped part-way still carries the bytes it read;
		// the row keeps them and is marked partial rather than complete.
		state := measurementState(msg.Size, msg.Err)
		if msg.Err == nil {
			if m.overviewSizeCache == nil {
				m.overviewSizeCache = make(map[string]int64)
			}
			m.overviewSizeCache[msg.Path] = msg.Size
		}

		if m.inOverviewMode() {
			name := ""
			for i := range m.entries {
				if m.entries[i].Path == msg.Path {
					m.entries[i].Size = msg.Size
					m.entries[i].State = state
					name = m.entries[i].Name
					break
				}
			}
			m.totalSize = overviewTotalSize(m.entries)
			m.scanState = entryScanState(m.entries)
			if isTransientFailure(msg.Err) {
				// This row's gap may clear on the next attempt, so the overview
				// as a whole is not safe to reuse without a rescan.
				m.scanTransient = true
			}

			if msg.Err != nil {
				label := "Size unavailable"
				if msg.Size > 0 {
					label = "Partial size"
				}
				if name == "" {
					name = displayPath(msg.Path)
				}
				// The overview screen lists these roots by name, so the name is the
				// shortest unambiguous label; the reason is what the user can act on.
				m.status = fmt.Sprintf("%s: %s (%s)", label, name, measurementErrorReason(msg.Err))
			}

			cmd := m.scheduleOverviewScans()
			return m, cmd
		}
		return m, nil
	case tickMsg:
		hasPending := false
		if m.inOverviewMode() {
			for _, entry := range m.entries {
				if entry.Size < 0 {
					hasPending = true
					break
				}
			}
		}
		if m.scanning || (m.inOverviewMode() && (m.overviewScanning || hasPending)) {
			m.spinner = (m.spinner + 1) % len(spinnerFrames)
			m.tickRunning = true
			return m, tickCmd()
		}
		m.tickRunning = false
		return m, nil
	default:
		return m, nil
	}
}

func (m model) updateKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// Filter prompts swallow all keys while the user types a query.
	if m.largeFiltering {
		return m.updateLargeFilterInput(msg)
	}
	if m.entryFiltering {
		return m.updateEntryFilterInput(msg)
	}

	switch msg.String() {
	case "q", "Q", "ctrl+c":
		return m, tea.Quit
	case "esc":
		if m.showLargeFiles {
			if m.largeFilter != "" {
				m.resetLargeFilter()
				m.clampLargeSelection()
				m.status = scanSummary(m.totalSize, m.scanState)
				return m, nil
			}
			m.showLargeFiles = false
			return m, nil
		}
		if m.entryFilter != "" {
			m.resetEntryFilter()
			m.clampEntrySelection()
			m.status = scanSummary(m.totalSize, m.scanState)
			return m, nil
		}
		return m.goBack()
	case "up", "k", "K":
		if m.showLargeFiles {
			if m.largeSelected > 0 {
				m.largeSelected--
				if m.largeSelected < m.largeOffset {
					m.largeOffset = m.largeSelected
				}
			}
		} else if len(m.entries) > 0 && m.selected > 0 {
			m.noteLiveCursorMove()
			next := m.selected - 1
			for next > 0 && m.entries[next].Size == 0 && !m.entries[next].IsMount {
				next--
			}
			m.selected = next
			if m.selected < m.offset {
				m.offset = m.selected
			}
		}
	case "down", "j", "J":
		if m.showLargeFiles {
			if m.largeSelected < len(m.largeFiles)-1 {
				m.largeSelected++
				viewport := calculateViewport(m.height, true)
				if m.largeSelected >= m.largeOffset+viewport {
					m.largeOffset = m.largeSelected - viewport + 1
				}
			}
		} else if len(m.entries) > 0 && m.selected < len(m.entries)-1 {
			m.noteLiveCursorMove()
			next := m.selected + 1
			for next < len(m.entries)-1 && m.entries[next].Size == 0 && !m.entries[next].IsMount {
				next++
			}
			m.selected = next
			viewport := calculateViewport(m.height, false)
			if m.selected >= m.offset+viewport {
				m.offset = m.selected - viewport + 1
			}
		}
	case "enter", "right", "l", "L":
		if m.showLargeFiles {
			return m, nil
		}
		return m.enterSelectedDir()
	case "b", "left", "h", "B", "H":
		if m.showLargeFiles {
			m.showLargeFiles = false
			m.resetLargeFilter()
			return m, nil
		}
		return m.goBack()
	case "r", "R":
		m.cancelLiveScan()

		if m.inOverviewMode() {
			// Explicitly invalidate cache for all overview entries to force re-scan
			for _, entry := range m.entries {
				invalidateCache(entry.Path)
			}

			m.overviewSizeCache = make(map[string]int64)
			m.overviewScanningSet = make(map[string]bool)
			m.hydrateOverviewEntries() // Reset sizes to pending
			m.selected = 0
			m.offset = 0

			for i := range m.entries {
				m.entries[i].Size = -1
			}
			m.totalSize = 0

			m.status = "Refreshing..."
			m.overviewScanning = true
			return m, m.scheduleOverviewScans()
		}

		invalidateCacheTree(m.path)
		delete(m.cache, m.path)
		m.status = "Refreshing..."
		m.scanErr = ""
		m.scanning = true
		if m.totalFiles > 0 {
			m.lastTotalFiles = m.totalFiles
		}
		atomic.StoreInt64(m.filesScanned, 0)
		atomic.StoreInt64(m.dirsScanned, 0)
		atomic.StoreInt64(m.bytesScanned, 0)
		if m.currentPath != nil {
			m.currentPath.Store("")
		}
		return m, tea.Batch(m.scanBypassingCacheCmd(m.path), m.startTick())
	case "t", "T":
		if m.scanning {
			m.status = "Top files are available after the scan finishes"
			return m, nil
		}
		if !m.inOverviewMode() {
			m.showLargeFiles = !m.showLargeFiles
			m.resetLargeFilter()
			m.resetEntryFilter()
			if m.showLargeFiles {
				m.largeSelected = 0
				m.largeOffset = 0
			}
			m.status = scanSummary(m.totalSize, m.scanState)
		}
	case "/":
		if m.inOverviewMode() {
			break
		}
		if m.showLargeFiles {
			if len(m.largeFilesAll) > 0 {
				m.largeFiltering = true
				m.status = "Filter: type to match, Enter to apply, Esc to clear"
			}
		} else if len(m.entriesAll) > 0 {
			m.entryFiltering = true
			m.status = "Filter: type to match, Enter to apply, Esc to clear"
		}
	case "s", "S":
		if m.scanning && !m.inOverviewMode() {
			m.liveSortMode = nextLiveSortMode(m.liveSortMode)
			m.autoSortLiveEntries = m.liveSortMode == liveSortContinuous
			if m.autoSortLiveEntries {
				m.sortLiveEntriesForActiveMode()
			}
			m.status = fmt.Sprintf("Live sort: %s", liveSortModeLabel(m.liveSortMode))
		}
	case "o", "O":
		if m.showLargeFiles {
			if len(m.largeFiles) > 0 {
				selected := m.largeFiles[m.largeSelected]
				go func(path string) {
					_ = safeOpen(path, false)
				}(selected.Path)
				m.status = fmt.Sprintf("Opening %s...", selected.Name)
			}
		} else if len(m.entries) > 0 {
			selected := m.entries[m.selected]
			go func(path string) {
				_ = safeOpen(path, false)
			}(selected.Path)
			m.status = fmt.Sprintf("Opening %s...", selected.Name)
		}
	case "f", "F":
		if m.showLargeFiles {
			if len(m.largeFiles) > 0 {
				selected := m.largeFiles[m.largeSelected]
				go func(path string) {
					_ = safeOpen(path, true)
				}(selected.Path)
				m.status = fmt.Sprintf("Showing %s in file manager...", selected.Name)
			}
		} else if len(m.entries) > 0 {
			selected := m.entries[m.selected]
			go func(path string) {
				_ = safeOpen(path, true)
			}(selected.Path)
			m.status = fmt.Sprintf("Showing %s in file manager...", selected.Name)
		}
	case "p", "P":
		// Quick Look preview (single file only, no multi-select).
		if m.showLargeFiles {
			if len(m.largeFiles) > 0 {
				selected := m.largeFiles[m.largeSelected]
				go func(path string) {
					_ = safePreview(path)
				}(selected.Path)
				m.status = fmt.Sprintf("Previewing %s...", selected.Name)
			}
		} else if len(m.entries) > 0 {
			selected := m.entries[m.selected]
			if !selected.IsDir {
				go func(path string) {
					_ = safePreview(path)
				}(selected.Path)
				m.status = fmt.Sprintf("Previewing %s...", selected.Name)
			}
		}
	}
	return m, nil
}

// updateLargeFilterInput handles keystrokes while the Top-files filter prompt
// is active. Typing edits the query and re-filters live; Enter applies and
// hands control back to navigation; Esc clears the filter entirely. Navigation
// and action keys are intentionally swallowed so they edit the query instead of
// moving the cursor.
func (m model) updateLargeFilterInput(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyCtrlC:
		return m, tea.Quit
	case tea.KeyEsc:
		m.resetLargeFilter()
		m.clampLargeSelection()
		m.status = scanSummary(m.totalSize, m.scanState)
		return m, nil
	case tea.KeyEnter:
		m.largeFiltering = false
		if m.largeFilter == "" {
			m.status = scanSummary(m.totalSize, m.scanState)
		} else {
			m.status = fmt.Sprintf("Filter %q, %d matches", m.largeFilter, len(m.largeFiles))
		}
		return m, nil
	case tea.KeyBackspace, tea.KeyDelete:
		if r := []rune(m.largeFilter); len(r) > 0 {
			m.largeFilter = string(r[:len(r)-1])
			m.applyLargeFilter()
		}
		return m, nil
	case tea.KeySpace:
		m.largeFilter += " "
		m.applyLargeFilter()
		return m, nil
	case tea.KeyRunes:
		m.largeFilter += string(msg.Runes)
		m.applyLargeFilter()
		return m, nil
	default:
		return m, nil
	}
}

// updateEntryFilterInput is the directory-view counterpart to
// updateLargeFilterInput: it edits the drill-down filter query live, applies on
// Enter, and clears on Esc.
func (m model) updateEntryFilterInput(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyCtrlC:
		return m, tea.Quit
	case tea.KeyEsc:
		m.resetEntryFilter()
		m.clampEntrySelection()
		m.status = scanSummary(m.totalSize, m.scanState)
		return m, nil
	case tea.KeyEnter:
		m.entryFiltering = false
		if m.entryFilter == "" {
			m.status = scanSummary(m.totalSize, m.scanState)
		} else {
			m.status = fmt.Sprintf("Filter %q, %d matches", m.entryFilter, len(m.entries))
		}
		return m, nil
	case tea.KeyBackspace, tea.KeyDelete:
		if r := []rune(m.entryFilter); len(r) > 0 {
			m.entryFilter = string(r[:len(r)-1])
			m.applyEntryFilter()
		}
		return m, nil
	case tea.KeySpace:
		m.entryFilter += " "
		m.applyEntryFilter()
		return m, nil
	case tea.KeyRunes:
		m.entryFilter += string(msg.Runes)
		m.applyEntryFilter()
		return m, nil
	default:
		return m, nil
	}
}

func (m model) goBack() (tea.Model, tea.Cmd) {
	m.cancelLiveScan()
	if len(m.history) == 0 {
		if !m.inOverviewMode() {
			return m, m.switchToOverviewMode()
		}
		return m, tea.Quit
	}

	last := m.history[len(m.history)-1]
	m.history = m.history[:len(m.history)-1]
	m.path = last.Path
	m.selected = last.Selected
	m.offset = last.EntryOffset
	m.largeSelected = last.LargeSelected
	m.largeOffset = last.LargeOffset
	m.isOverview = last.IsOverview
	m.scanErr = ""
	m.resetEntryFilter()
	m.resetLargeFilter()
	m.entriesAll = last.Entries
	m.entries = last.Entries
	m.largeFilesAll = last.LargeFiles
	m.largeFiles = last.LargeFiles
	m.totalSize = last.TotalSize
	m.scanState = last.State
	// A history entry records the coverage but not its cause, and
	// NeedsRefresh already carries whether the view has to be re-read.
	m.scanTransient = false
	m.totalFiles = last.TotalFiles
	m.viewNeedsRefresh = last.NeedsRefresh
	m.clampEntrySelection()
	m.clampLargeSelection()
	if len(m.entries) == 0 {
		m.selected = 0
	} else if m.selected >= len(m.entries) {
		m.selected = len(m.entries) - 1
	}
	if m.selected < 0 {
		m.selected = 0
	}
	if last.NeedsRefresh {
		m.status = fmt.Sprintf("Loaded cached data for %s, refreshing...", displayPath(m.path))
		m.scanning = true
		if m.totalFiles > 0 {
			m.lastTotalFiles = m.totalFiles
		}
		atomic.StoreInt64(m.filesScanned, 0)
		atomic.StoreInt64(m.dirsScanned, 0)
		atomic.StoreInt64(m.bytesScanned, 0)
		if m.currentPath != nil {
			m.currentPath.Store("")
		}
		return m, tea.Batch(m.scanFreshCmd(m.path), m.startTick())
	}
	m.status = scanSummary(m.totalSize, m.scanState)
	m.scanning = false
	return m, nil
}

func (m *model) switchToOverviewMode() tea.Cmd {
	m.cancelLiveScan()
	m.isOverview = true
	m.path = "/"
	m.scanning = false
	m.showLargeFiles = false
	m.entriesAll = nil
	m.resetEntryFilter()
	m.resetLargeFilter()
	m.largeFilesAll = nil
	m.largeFiles = nil
	m.largeSelected = 0
	m.largeOffset = 0
	m.scanErr = ""
	m.selected = 0
	m.offset = 0
	m.hydrateOverviewEntries()
	cmd := m.scheduleOverviewScans()
	if cmd == nil {
		if m.overviewScanning {
			m.status = "Checking system folders..."
			return m.startTick()
		}
		m.status = "Ready"
		return nil
	}
	return tea.Batch(cmd, m.startTick())
}

func (m model) enterSelectedDir() (tea.Model, tea.Cmd) {
	if len(m.entries) == 0 {
		return m, nil
	}
	selected := m.entries[m.selected]
	if selected.IsDir {
		m.cancelLiveScan()
		// Drilling in commits and drops any active directory filter so the parent
		// is snapshotted in full. Remap the selection onto the unfiltered list so
		// the entry we enter stays highlighted when we navigate back.
		if m.entryFilter != "" {
			for i := range m.entriesAll {
				if m.entriesAll[i].Path == selected.Path {
					m.selected = i
					break
				}
			}
		}
		m.resetEntryFilter()
		m.clampEntrySelection()

		if len(m.history) == 0 || m.history[len(m.history)-1].Path != m.path {
			m.history = append(m.history, snapshotFromModel(m))
		}
		m.path = selected.Path
		m.selected = 0
		m.offset = 0
		m.status = "Scanning..."
		m.scanErr = ""
		m.scanning = true
		m.isOverview = false
		m.viewNeedsRefresh = false

		atomic.StoreInt64(m.filesScanned, 0)
		atomic.StoreInt64(m.dirsScanned, 0)
		atomic.StoreInt64(m.bytesScanned, 0)
		if m.currentPath != nil {
			m.currentPath.Store("")
		}

		m.resetLargeFilter()
		if cached, ok := m.getCache(m.path); ok {
			m.entriesAll = slices.Clone(cached.Entries)
			m.entries = m.entriesAll
			m.largeFilesAll = slices.Clone(cached.LargeFiles)
			m.largeFiles = m.largeFilesAll
			m.totalSize = cached.TotalSize
			m.scanState = cached.State
			// Only a partial lost to permission denials reaches the disk, so a
			// cached partial is by construction not a transient one.
			m.scanTransient = false
			m.totalFiles = cached.TotalFiles
			m.viewNeedsRefresh = cached.NeedsRefresh
			m.selected = cached.Selected
			m.offset = cached.EntryOffset
			m.largeSelected = cached.LargeSelected
			m.largeOffset = cached.LargeOffset
			m.clampEntrySelection()
			m.clampLargeSelection()
			if cached.NeedsRefresh {
				m.status = fmt.Sprintf("Loaded cached data for %s, refreshing...", displayPath(m.path))
				m.scanning = true
				if m.totalFiles > 0 {
					m.lastTotalFiles = m.totalFiles
				}
				return m, tea.Batch(m.scanFreshCmd(m.path), m.startTick())
			}
			m.status = fmt.Sprintf("Cached view for %s", displayPath(m.path))
			m.scanning = false
			return m, nil
		}
		m.entriesAll = nil
		m.entries = nil
		m.largeFilesAll = nil
		m.largeFiles = nil
		m.totalSize = 0
		m.totalFiles = 0
		m.scanState = scanComplete
		m.scanTransient = false
		m.largeSelected = 0
		m.largeOffset = 0
		m.lastTotalFiles = 0
		if total, err := peekCacheTotalFiles(m.path); err == nil && total > 0 {
			m.lastTotalFiles = total
		}
		return m, tea.Batch(m.scanCmd(m.path), m.startTick())
	}
	m.status = fmt.Sprintf("File: %s, %s", selected.Name, humanizeBytes(selected.Size))
	return m, nil
}

func scanOverviewPathCmd(path string, index int) tea.Cmd {
	return func() tea.Msg {
		size, err := measureInsightSize(context.Background(), path)
		return overviewSizeMsg{
			Path:  path,
			Index: index,
			Size:  size,
			Err:   err,
		}
	}
}
