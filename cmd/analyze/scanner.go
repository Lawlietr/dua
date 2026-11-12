package main

import (
	"bytes"
	"container/heap"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
)

var spotlightQueryRunner = func(ctx context.Context, root, query string) ([]byte, error) {
	return exec.CommandContext(ctx, "mdfind", "-onlyin", root, query).Output()
}

// scanFailures retains only the first failure, even for a large unreadable tree.
// Workers may record concurrently; callers read it after joining those workers.
// A recorded failure never cancels the measured total: the caller returns both
// and lets measurementState classify the coverage.
type scanFailures struct {
	once  sync.Once
	first error
}

func (f *scanFailures) record(err error) {
	if err != nil {
		f.once.Do(func() { f.first = err })
	}
}

// scanPublication gives cancellation a linearizable boundary with externally
// visible scan side effects. A publication either completes before cancel
// returns, or observes the canceled scan and is rejected.
type scanPublication struct {
	ctx           context.Context
	cancelContext context.CancelFunc

	mu        sync.Mutex
	canceling atomic.Bool
	canceled  bool
}

func newScanPublication(ctx context.Context, cancel context.CancelFunc) *scanPublication {
	return &scanPublication{ctx: ctx, cancelContext: cancel}
}

func (p *scanPublication) cancel() {
	p.canceling.Store(true)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.canceled {
		return
	}
	p.canceled = true
	if p.cancelContext != nil {
		p.cancelContext()
	}
}

func (p *scanPublication) commit(action func() error) error {
	if p.canceling.Load() {
		return context.Canceled
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.canceling.Load() || p.canceled {
		return context.Canceled
	}
	if err := p.ctx.Err(); err != nil {
		return err
	}
	return action()
}

func (p *scanPublication) finish(action func()) {
	p.canceling.Store(true)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.canceled = true
	if p.cancelContext != nil {
		p.cancelContext()
	}
	action()
}

// scanLimiter bundles the concurrency budgets used by a single scan pass.
//
// There are five separate semaphores on purpose: each protects a different
// scarce resource. Collapsing two of them changes scaling behavior in ways
// that are easy to get wrong; see the per-field notes before adjusting.
type scanLimiter struct {
	// entrySem caps the number of in-flight top-level entry workers (one per
	// child of the root being scanned). Acquired with tryAcquireEntry so the
	// caller can fall back to inline scanning when the budget is saturated.
	entrySem chan struct{}

	// dirSem caps the number of concurrent recursive directory walkers
	// inside calculateDirSizeConcurrent. Independent of entrySem because a
	// single entry can fan out into many directory walkers.
	dirSem chan struct{}

	// duSem caps how many `du` subprocesses execute concurrently. Tuned
	// low (NumCPU capped at 4) because each du process is itself heavily
	// I/O parallel and saturating the disk hurts wall-clock latency.
	duSem chan struct{}

	// duQueueSem caps how many goroutines are *queued* to run du.
	// Distinct from duSem so we don't spawn one goroutine per pending
	// directory and grow memory linearly with the input set; without
	// this bound, large home dirs allocate thousands of stacks waiting
	// on duSem. Sized at 2x duSem to keep the worker side warm without
	// unbounded queueing.
	duQueueSem chan struct{}

	// fastSem caps the workers used by the fallback fast-sizing path
	// when du is unavailable or rejected. Same scale as entrySem because
	// the fast path replaces a single du subprocess with one walker.
	fastSem chan struct{}

	// seen tracks (dev, ino) of hardlinked files counted so far in this
	// scan so a file with multiple links is counted once, matching `du`.
	seen sync.Map
}

func newScanLimiter(childCount int) *scanLimiter {
	if childCount <= 0 {
		childCount = maxWorkers
	}
	numWorkers := max(min(max(runtime.NumCPU()*cpuMultiplier, minWorkers), maxWorkers, childCount), 1)
	return &scanLimiter{
		entrySem:   make(chan struct{}, numWorkers),
		dirSem:     make(chan struct{}, min(runtime.NumCPU()*2, maxDirWorkers)),
		duSem:      make(chan struct{}, min(4, runtime.NumCPU())),
		duQueueSem: make(chan struct{}, min(4, runtime.NumCPU())*2),
		fastSem:    make(chan struct{}, min(runtime.NumCPU()*cpuMultiplier, maxWorkers)),
	}
}

func (l *scanLimiter) tryAcquireEntry() bool {
	if l == nil || l.entrySem == nil {
		return false
	}
	select {
	case l.entrySem <- struct{}{}:
		return true
	default:
		return false
	}
}

func (l *scanLimiter) releaseEntry() {
	if l != nil && l.entrySem != nil {
		<-l.entrySem
	}
}

// trySend attempts to send an item to a channel with a timeout.
// Returns true if the item was sent, false if the timeout was reached.
func trySend[T any](ctx context.Context, ch chan<- T, item T, timeout time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	if timeout <= 0 {
		select {
		case <-ctx.Done():
			return false
		case ch <- item:
			return true
		default:
			return false
		}
	}

	select {
	case <-ctx.Done():
		return false
	case ch <- item:
		return true
	default:
	}

	timer := time.NewTimer(timeout)
	defer func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}()

	select {
	case <-ctx.Done():
		return false
	case ch <- item:
		return true
	case <-timer.C:
		return false
	}
}

func acquireScanPermit(ctx context.Context, sem chan struct{}) error {
	select {
	case sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func getDirectorySizeFromDuWithLimiter(ctx context.Context, path string, limiter *scanLimiter) (int64, error) {
	if err := acquireScanPermit(ctx, limiter.duSem); err != nil {
		return 0, err
	}
	defer func() { <-limiter.duSem }()
	return getDirectorySizeFromDu(ctx, path)
}

func scanPathConcurrent(ctx context.Context, root string, filesScanned, dirsScanned, bytesScanned *int64, currentPath *atomic.Value) (scanResult, error) {
	return scanPathConcurrentWithOptions(ctx, root, filesScanned, dirsScanned, bytesScanned, currentPath, true, maxEntries)
}

func scanPathConcurrentAllEntries(ctx context.Context, root string, filesScanned, dirsScanned, bytesScanned *int64, currentPath *atomic.Value) (scanResult, error) {
	return scanPathConcurrentWithOptions(ctx, root, filesScanned, dirsScanned, bytesScanned, currentPath, true, 0)
}

func scanPathConcurrentWithOptions(ctx context.Context, root string, filesScanned, dirsScanned, bytesScanned *int64, currentPath *atomic.Value, useSpotlight bool, entryLimit int) (scanResult, error) {
	return scanPathConcurrentWithLimiter(ctx, root, filesScanned, dirsScanned, bytesScanned, currentPath, useSpotlight, entryLimit, nil, scanCacheReuse, newScanPublication(ctx, nil))
}

type scanCachePolicy uint8

const (
	scanCacheReuse scanCachePolicy = iota
	scanCacheBypass
)

func scanPathConcurrentWithLimiter(ctx context.Context, root string, filesScanned, dirsScanned, bytesScanned *int64, currentPath *atomic.Value, useSpotlight bool, entryLimit int, limiter *scanLimiter, cachePolicy scanCachePolicy, publication *scanPublication) (scanResult, error) {
	if err := ctx.Err(); err != nil {
		return scanResult{}, err
	}
	children, err := os.ReadDir(root)
	if err != nil {
		return scanResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return scanResult{}, err
	}
	if limiter == nil {
		limiter = newScanLimiter(len(children))
	}

	var total int64
	var localFilesScanned int64
	var localBytesScanned int64
	var subtreeFilesScanned atomic.Int64
	var dedupedHardlink atomic.Bool
	// incomplete records that part of the tree could not be read, so the total
	// is a lower bound. Entries carry their own state for the row rendering.
	var incomplete atomic.Bool
	// transient records whether any of that loss came from a failure that may
	// not recur (see isPermissionFailure): such a row is re-measured on the next
	// visit. permission records whether any of it came from a permission denial,
	// which is what makes the measured bytes reusable as a lower bound. The two
	// flags are independent - a tree can lose bytes to both - and both are set
	// on true only, so a concurrent store cannot clobber them.
	var transient atomic.Bool
	var permission atomic.Bool

	collectAllEntries := entryLimit <= 0
	var collectedEntries []dirEntry

	// Keep Top N heaps when a limit is requested.
	entriesHeap := &entryHeap{}
	if !collectAllEntries {
		heap.Init(entriesHeap)
	}

	largeFilesHeap := &largeFileHeap{}
	heap.Init(largeFilesHeap)
	largeFileMinSize := int64(largeFileWarmupMinSize)

	dirSem := limiter.dirSem
	duSem := limiter.duSem
	duQueueSem := limiter.duQueueSem
	var wg sync.WaitGroup

	// Collect results via channels.
	// Cap buffer size to prevent memory spikes with huge directories.
	entryBufSize := max(min(len(children), 4096), 1)
	entryChan := make(chan dirEntry, entryBufSize)
	largeFileChan := make(chan fileEntry, maxLargeFiles*2)

	var collectorWg sync.WaitGroup
	collectorWg.Go(func() {
		for entry := range entryChan {
			if collectAllEntries {
				collectedEntries = append(collectedEntries, entry)
				continue
			}

			if entriesHeap.Len() < entryLimit {
				heap.Push(entriesHeap, entry)
			} else if entry.Size > (*entriesHeap)[0].Size {
				heap.Pop(entriesHeap)
				heap.Push(entriesHeap, entry)
			}
		}
	})
	collectorWg.Go(func() {
		for file := range largeFileChan {
			if largeFilesHeap.Len() < maxLargeFiles {
				heap.Push(largeFilesHeap, file)
				if largeFilesHeap.Len() == maxLargeFiles {
					atomic.StoreInt64(&largeFileMinSize, (*largeFilesHeap)[0].Size)
				}
			} else if file.Size > (*largeFilesHeap)[0].Size {
				heap.Pop(largeFilesHeap)
				heap.Push(largeFilesHeap, file)
				atomic.StoreInt64(&largeFileMinSize, (*largeFilesHeap)[0].Size)
			}
		}
	})

	isRootDir := root == "/"
	home := os.Getenv("HOME")
	isHomeDir := home != "" && root == home
	rootDevice := scanDeviceOf(root)

scanChildren:
	for _, child := range children {
		if ctx.Err() != nil {
			break
		}
		fullPath := filepath.Join(root, child.Name())

		// Skip symlinks to avoid following unexpected targets.
		if child.Type()&fs.ModeSymlink != 0 {
			targetInfo, err := os.Stat(fullPath)
			isDir := false
			if err == nil && targetInfo.IsDir() {
				isDir = true
			}

			// Count link size only to avoid double-counting targets.
			info, err := child.Info()
			if err != nil {
				recordScanFailure(&incomplete, &transient, &permission, err)
				continue
			}
			size := getActualFileSize(fullPath, info)
			atomic.AddInt64(&total, size)

			trySend(ctx, entryChan, dirEntry{
				Name:       child.Name() + " →",
				Path:       fullPath,
				Size:       size,
				IsDir:      isDir,
				LastAccess: getLastAccessTimeFromInfo(info),
			}, scanSendTimeout)
			continue

		}

		if child.IsDir() {
			if defaultSkipDirs[child.Name()] {
				continue
			}

			// Skip system dirs at root.
			if isRootDir && skipSystemDirs[child.Name()] {
				continue
			}

			// A mount point stays a browsable row, but its volume is not
			// part of this directory's size.
			if rootDevice.isMountPoint(fullPath, child) {
				atomic.AddInt64(dirsScanned, 1)
				trySend(ctx, entryChan, dirEntry{
					Name:    child.Name(),
					Path:    fullPath,
					Size:    0,
					State:   scanComplete,
					IsDir:   true,
					IsMount: true,
				}, scanSendTimeout)
				continue
			}

			// ~/Library is scanned separately; reuse cache when possible.
			if isHomeDir && child.Name() == "Library" {
				processDir := func(name, path string) {
					if ctx.Err() != nil {
						return
					}
					result := scanResult{}
					if cachePolicy == scanCacheReuse {
						if cached, err := loadStoredOverviewSize(path); err == nil && cached > 0 {
							result.TotalSize = cached
						}
					}
					if result.TotalSize <= 0 {
						result = scanSubdirWithCache(ctx, path, largeFileChan, &largeFileMinSize, limiter, dirSem, duSem, duQueueSem, filesScanned, dirsScanned, bytesScanned, currentPath, cachePolicy, publication)
					}
					if ctx.Err() != nil {
						return
					}
					if result.State != scanComplete {
						recordChildFailure(&incomplete, &transient, &permission, result)
					}
					atomic.AddInt64(&total, result.TotalSize)
					if result.TotalFiles > 0 {
						subtreeFilesScanned.Add(result.TotalFiles)
					}
					if result.dedupedHardlink {
						dedupedHardlink.Store(true)
					}
					atomic.AddInt64(dirsScanned, 1)

					trySend(ctx, entryChan, dirEntry{
						Name:       name,
						Path:       path,
						Size:       result.TotalSize,
						State:      result.State,
						IsDir:      true,
						LastAccess: time.Time{},
					}, scanSendTimeout)
				}
				if limiter.tryAcquireEntry() {
					wg.Go(func() {
						defer limiter.releaseEntry()
						processDir(child.Name(), fullPath)
					})
				} else {
					processDir(child.Name(), fullPath)
				}
				continue
			}

			// Folded dirs: fast size without expanding.
			if shouldFoldDirWithPath(child.Name(), fullPath) {
				if acquireScanPermit(ctx, duQueueSem) != nil {
					break scanChildren
				}
				wg.Go(func() {
					defer func() { <-duQueueSem }()
					if ctx.Err() != nil {
						return
					}

					size, err := getDirectorySizeFromDuWithLimiter(ctx, fullPath, limiter)
					if ctx.Err() != nil {
						return
					}
					if size <= 0 && err != nil {
						size, err = calculateDirSizeFastWithLimiter(ctx, fullPath, limiter, filesScanned, dirsScanned, bytesScanned, currentPath)
					}
					if ctx.Err() != nil {
						return
					}
					if err != nil {
						recordScanFailure(&incomplete, &transient, &permission, err)
					}
					atomic.AddInt64(&total, size)
					atomic.AddInt64(dirsScanned, 1)

					trySend(ctx, entryChan, dirEntry{
						Name:       child.Name(),
						Path:       fullPath,
						Size:       size,
						State:      measurementState(size, err),
						IsDir:      true,
						LastAccess: time.Time{},
					}, scanSendTimeout)
				})
				continue
			}

			processDir := func(name, path string) {
				if ctx.Err() != nil {
					return
				}
				result := scanSubdirWithCache(ctx, path, largeFileChan, &largeFileMinSize, limiter, dirSem, duSem, duQueueSem, filesScanned, dirsScanned, bytesScanned, currentPath, cachePolicy, publication)
				if ctx.Err() != nil {
					return
				}
				if result.State != scanComplete {
					incomplete.Store(true)
					if result.transientFailure {
						transient.Store(true)
					}
				}
				atomic.AddInt64(&total, result.TotalSize)
				if result.TotalFiles > 0 {
					subtreeFilesScanned.Add(result.TotalFiles)
				}
				if result.dedupedHardlink {
					dedupedHardlink.Store(true)
				}
				atomic.AddInt64(dirsScanned, 1)

				trySend(ctx, entryChan, dirEntry{
					Name:       name,
					Path:       path,
					Size:       result.TotalSize,
					State:      result.State,
					IsDir:      true,
					LastAccess: time.Time{},
				}, scanSendTimeout)
			}
			if limiter.tryAcquireEntry() {
				wg.Go(func() {
					defer limiter.releaseEntry()
					processDir(child.Name(), fullPath)
				})
			} else {
				processDir(child.Name(), fullPath)
			}
			continue
		}

		info, err := child.Info()
		if err != nil {
			recordScanFailure(&incomplete, &transient, &permission, err)
			continue
		}
		// Actual disk usage for sparse/cloud files, deduping hardlinks.
		size, deduped := countableFileSize(info, &limiter.seen)
		if deduped {
			dedupedHardlink.Store(true)
		}
		atomic.AddInt64(&total, size)
		localFilesScanned++
		localBytesScanned += size

		trySend(ctx, entryChan, dirEntry{
			Name:       child.Name(),
			Path:       fullPath,
			Size:       size,
			IsDir:      false,
			LastAccess: getLastAccessTimeFromInfo(info),
		}, scanSendTimeout)

		// Track large files only.
		if !shouldSkipFileForLargeTracking(fullPath) {
			minSize := atomic.LoadInt64(&largeFileMinSize)
			if size >= minSize {
				trySend(ctx, largeFileChan, fileEntry{Name: child.Name(), Path: fullPath, Size: size}, scanSendTimeout)
			}
		}
	}

	if localFilesScanned > 0 {
		atomic.AddInt64(filesScanned, localFilesScanned)
	}
	if localBytesScanned > 0 {
		atomic.AddInt64(bytesScanned, localBytesScanned)
	}

	wg.Wait()

	// Close channels and wait for collectors.
	close(entryChan)
	close(largeFileChan)
	collectorWg.Wait()
	if err := ctx.Err(); err != nil {
		return scanResult{}, err
	}

	// Convert heaps to sorted slices (descending).
	var entries []dirEntry
	if collectAllEntries {
		entries = append(entries, collectedEntries...)
		sort.SliceStable(entries, func(i, j int) bool {
			return entries[i].Size > entries[j].Size
		})
	} else {
		entries = make([]dirEntry, entriesHeap.Len())
		for i := range slices.Backward(entries) {
			entries[i] = heap.Pop(entriesHeap).(dirEntry)
		}
	}

	largeFiles := make([]fileEntry, largeFilesHeap.Len())
	for i := range slices.Backward(largeFiles) {
		largeFiles[i] = heap.Pop(largeFilesHeap).(fileEntry)
	}

	// Use Spotlight for large files when it expands the list. Spotlight
	// (mdfind) is macOS-only; on other platforms the walk already collected
	// the large-file candidates.
	if useSpotlight && runtime.GOOS == "darwin" {
		spotlightFiles, _ := findLargeFilesWithSpotlight(ctx, root, spotlightMinFileSize)
		if err := ctx.Err(); err != nil {
			return scanResult{}, err
		}
		if len(spotlightFiles) > len(largeFiles) {
			largeFiles = spotlightFiles
		}
	}

	state := scanComplete
	if incomplete.Load() {
		state = scanPartial
	}

	return scanResult{
		State:            state,
		Entries:          entries,
		LargeFiles:       largeFiles,
		TotalSize:        total,
		TotalFiles:       localFilesScanned + subtreeFilesScanned.Load(),
		dedupedHardlink:  dedupedHardlink.Load(),
		transientFailure: transient.Load(),
		partial:          permission.Load(),
	}, nil
}

func publishLargeFiles(ctx context.Context, files []fileEntry, largeFileChan chan<- fileEntry) {
	for _, file := range files {
		if !trySend(ctx, largeFileChan, file, scanSendTimeout) && ctx.Err() != nil {
			return
		}
	}
}

// recordScanFailure notes that part of a tree could not be read, and sorts the
// reason into the two flags that decide what happens next: a permission denial
// leaves a reusable floor, anything else means the next scan may measure further.
// Both are set-only, so concurrent callers cannot clobber each other's answer.
func recordScanFailure(incomplete, transient, permission *atomic.Bool, err error) {
	incomplete.Store(true)
	if isPermissionFailure(err) {
		permission.Store(true)
	} else {
		transient.Store(true)
	}
}

// recordChildFailure folds one child subtree's own verdict into the parent's.
// The child already classified its gaps, so the parent inherits the flags rather
// than guessing from the child's size.
func recordChildFailure(incomplete, transient, permission *atomic.Bool, result scanResult) {
	incomplete.Store(true)
	if result.transientFailure {
		transient.Store(true)
	}
	if result.partial {
		permission.Store(true)
	}
}

func loadCachedSubdirResult(ctx context.Context, path string, largeFileChan chan<- fileEntry) (scanResult, bool) {
	if ctx.Err() != nil {
		return scanResult{}, false
	}
	cached, err := loadCacheFromDisk(path)
	if err != nil {
		return scanResult{}, false
	}

	result := scanResult{
		Entries:    cached.Entries,
		LargeFiles: cached.LargeFiles,
		TotalSize:  cached.TotalSize,
		TotalFiles: cached.TotalFiles,
		State:      cached.State,
	}
	// A stored partial is a lower bound, and only a permission-shaped one is ever
	// stored (see persistable). Restoring the state is what keeps the row marked
	// and tells the parent not to treat these bytes as a full measurement; the
	// partial flag says why it is safe to reuse them without rescanning.
	if result.State == scanPartial {
		result.partial = true
	}
	publishLargeFiles(ctx, result.LargeFiles, largeFileChan)
	return result, true
}

func scanSubdirWithCache(ctx context.Context, root string, largeFileChan chan<- fileEntry, largeFileMinSize *int64, limiter *scanLimiter, dirSem, duSem, duQueueSem chan struct{}, filesScanned, dirsScanned, bytesScanned *int64, currentPath *atomic.Value, cachePolicy scanCachePolicy, publication *scanPublication) scanResult {
	if ctx.Err() != nil {
		return scanResult{}
	}
	if cachePolicy == scanCacheReuse {
		if cached, ok := loadCachedSubdirResult(ctx, root, largeFileChan); ok {
			if ctx.Err() != nil {
				return scanResult{}
			}
			if cached.TotalFiles > 0 {
				atomic.AddInt64(filesScanned, cached.TotalFiles)
			}
			if cached.TotalSize > 0 {
				atomic.AddInt64(bytesScanned, cached.TotalSize)
			}
			return cached
		}
	}

	result, err := scanPathConcurrentWithLimiter(ctx, root, filesScanned, dirsScanned, bytesScanned, currentPath, false, maxEntries, limiter, cachePolicy, publication)
	if err == nil {
		if ctx.Err() != nil {
			return scanResult{}
		}
		publishLargeFiles(ctx, result.LargeFiles, largeFileChan)
		if ctx.Err() != nil {
			return scanResult{}
		}
		// A subtree whose size depended on hardlink dedup is scan-order
		// dependent; caching it would poison standalone re-scans. Cheap
		// subtrees are not persisted at all: see shouldPersistSubdirCache.
		if !result.dedupedHardlink && shouldPersistSubdirCache(result) {
			_ = saveCacheToDiskWithOptions(publication, root, result, true)
		} else if cachePolicy == scanCacheBypass && result.State == scanComplete {
			// Dropping the stored measurement only makes sense once this pass has
			// measured the subtree itself. A partial pass knows less than the record
			// already on disk, and that record is the only one covering bytes access
			// has since stopped allowing; it expires on its own otherwise.
			_ = removeCacheEntryForScan(publication, root)
		}
		return result
	}
	if ctx.Err() != nil {
		return scanResult{}
	}

	size, err := calculateDirSizeConcurrent(ctx, root, largeFileChan, largeFileMinSize, limiter, dirSem, duSem, duQueueSem, filesScanned, dirsScanned, bytesScanned, currentPath)
	return scanResult{
		TotalSize:        size,
		State:            measurementState(size, err),
		transientFailure: isTransientFailure(err),
		partial:          partialFromPermissionErrors(err),
	}
}

func shouldFoldDirWithPath(name, path string) bool {
	if foldDirs[name] {
		return true
	}

	// Handle npm cache structure.
	if strings.Contains(path, "/.npm/") || strings.Contains(path, "/.tnpm/") {
		parent := filepath.Base(filepath.Dir(path))
		if parent == ".npm" || parent == ".tnpm" || strings.HasPrefix(parent, "_") {
			return true
		}
		if len(name) == 1 {
			return true
		}
	}

	return false
}

func shouldSkipFileForLargeTracking(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return skipExtensions[ext]
}

// calculateDirSizeFast performs concurrent dir sizing using os.ReadDir.
func calculateDirSizeFast(ctx context.Context, root string, filesScanned, dirsScanned, bytesScanned *int64, currentPath *atomic.Value) (int64, error) {
	return calculateDirSizeFastWithLimiter(ctx, root, newScanLimiter(0), filesScanned, dirsScanned, bytesScanned, currentPath)
}

func calculateDirSizeFastWithLimiter(ctx context.Context, root string, limiter *scanLimiter, filesScanned, dirsScanned, bytesScanned *int64, currentPath *atomic.Value) (int64, error) {
	var total atomic.Int64
	var wg sync.WaitGroup
	var failures scanFailures

	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	rootDevice := scanDeviceOf(root)
	concurrency := min(runtime.NumCPU()*cpuMultiplier, maxWorkers)
	sem := make(chan struct{}, concurrency)
	if limiter != nil && limiter.fastSem != nil {
		sem = limiter.fastSem
	}

	var walk func(string)
	walk = func(dirPath string) {
		select {
		case <-ctx.Done():
			return
		default:
		}

		if currentPath != nil && atomic.LoadInt64(filesScanned)%int64(batchUpdateSize) == 0 {
			currentPath.Store(dirPath)
		}

		entries, err := os.ReadDir(dirPath)
		if err != nil {
			failures.record(err)
			return
		}

		var localBytes, localFiles int64

		for _, entry := range entries {
			if ctx.Err() != nil {
				return
			}
			if entry.IsDir() {
				subDir := filepath.Join(dirPath, entry.Name())
				atomic.AddInt64(dirsScanned, 1)
				if rootDevice.isMountPoint(subDir, entry) {
					continue
				}

				select {
				case sem <- struct{}{}:
					wg.Go(func() {
						defer func() { <-sem }()
						walk(subDir)
					})
				default:
					// Fallback to synchronous traversal to avoid semaphore deadlock under high fan-out.
					walk(subDir)
				}
			} else {
				info, err := entry.Info()
				failures.record(err)
				if err == nil {
					size := getActualFileSize(filepath.Join(dirPath, entry.Name()), info)
					localBytes += size
					localFiles++
				}
			}
		}

		if localBytes > 0 {
			total.Add(localBytes)
			atomic.AddInt64(bytesScanned, localBytes)
		}
		if localFiles > 0 {
			atomic.AddInt64(filesScanned, localFiles)
		}
	}

	walk(root)
	wg.Wait()

	failures.record(ctx.Err())
	return total.Load(), failures.first
}

// Use Spotlight (mdfind) to quickly find large files.
func findLargeFilesWithSpotlight(ctx context.Context, root string, minSize int64) ([]fileEntry, error) {
	// Validate root path.
	if err := validatePath(root); err != nil {
		return nil, nil
	}

	// Validate minSize is reasonable (non-negative and not excessively large).
	if minSize < 0 || minSize > 1<<50 { // 1 PB max
		return nil, nil
	}

	query := fmt.Sprintf("kMDItemFSSize >= %d", minSize)

	ctx, cancel := context.WithTimeout(ctx, mdlsTimeout)
	defer cancel()

	output, err := spotlightQueryRunner(ctx, root, query)
	if err != nil {
		return nil, err
	}
	rootDevice := scanDeviceOf(root)

	h := &largeFileHeap{}
	heap.Init(h)

	for line := range strings.Lines(strings.TrimSpace(string(output))) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if line == "" {
			continue
		}

		// Filter code files first (cheap).
		if shouldSkipFileForLargeTracking(line) {
			continue
		}

		// Filter folded directories (cheap string check).
		if isInFoldedDir(line) {
			continue
		}

		info, err := os.Lstat(line)
		if err != nil {
			continue
		}

		if info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}

		// mdfind -onlyin crosses mount points; the walk does not (#1979).
		if rootDevice.isOtherDevice(line, info) {
			continue
		}

		// Actual disk usage for sparse/cloud files.
		actualSize := getActualFileSize(line, info)
		candidate := fileEntry{
			Name: filepath.Base(line),
			Path: line,
			Size: actualSize,
		}

		if h.Len() < maxLargeFiles {
			heap.Push(h, candidate)
		} else if candidate.Size > (*h)[0].Size {
			heap.Pop(h)
			heap.Push(h, candidate)
		}
	}

	files := make([]fileEntry, h.Len())
	for i := range slices.Backward(files) {
		files[i] = heap.Pop(h).(fileEntry)
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return files, nil
}

// isInFoldedDir checks if a path is inside a folded directory.
func isInFoldedDir(path string) bool {
	parts := strings.SplitSeq(path, string(os.PathSeparator))
	for part := range parts {
		if foldDirs[part] {
			return true
		}
	}
	return false
}

func calculateDirSizeConcurrent(ctx context.Context, root string, largeFileChan chan<- fileEntry, largeFileMinSize *int64, limiter *scanLimiter, dirSem, duSem, duQueueSem chan struct{}, filesScanned, dirsScanned, bytesScanned *int64, currentPath *atomic.Value) (int64, error) {
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	children, err := os.ReadDir(root)
	if err != nil {
		return 0, err
	}

	var total atomic.Int64
	var localTotal int64
	var localFilesScanned int64
	var localDirsScanned int64
	var localBytesScanned int64
	var wg sync.WaitGroup
	var failures scanFailures

scanChildren:
	for _, child := range children {
		if ctx.Err() != nil {
			break
		}
		fullPath := filepath.Join(root, child.Name())

		if child.Type()&fs.ModeSymlink != 0 {
			info, err := child.Info()
			if err != nil {
				failures.record(err)
				continue
			}
			size := getActualFileSize(fullPath, info)
			localTotal += size
			localFilesScanned++
			localBytesScanned += size
			continue
		}

		if child.IsDir() {
			localDirsScanned++

			if shouldFoldDirWithPath(child.Name(), fullPath) {
				if acquireScanPermit(ctx, duQueueSem) != nil {
					break scanChildren
				}
				wg.Go(func() {
					defer func() { <-duQueueSem }()
					if ctx.Err() != nil {
						return
					}

					size, err := func() (int64, error) {
						if err := acquireScanPermit(ctx, duSem); err != nil {
							return 0, err
						}
						defer func() { <-duSem }()
						return getDirectorySizeFromDu(ctx, fullPath)
					}()
					if ctx.Err() != nil {
						return
					}
					if size <= 0 && err != nil {
						size, err = calculateDirSizeFastWithLimiter(ctx, fullPath, limiter, filesScanned, dirsScanned, bytesScanned, currentPath)
					} else {
						atomic.AddInt64(bytesScanned, size)
					}
					if ctx.Err() != nil {
						return
					}
					failures.record(err)
					total.Add(size)
				})
				continue
			}

			select {
			case dirSem <- struct{}{}:
				wg.Go(func() {
					defer func() { <-dirSem }()

					size, err := calculateDirSizeConcurrent(ctx, fullPath, largeFileChan, largeFileMinSize, limiter, dirSem, duSem, duQueueSem, filesScanned, dirsScanned, bytesScanned, currentPath)
					failures.record(err)
					total.Add(size)
				})
			case <-ctx.Done():
				break scanChildren
			default:
				size, err := calculateDirSizeConcurrent(ctx, fullPath, largeFileChan, largeFileMinSize, limiter, dirSem, duSem, duQueueSem, filesScanned, dirsScanned, bytesScanned, currentPath)
				failures.record(err)
				localTotal += size
			}
			continue
		}

		info, err := child.Info()
		if err != nil {
			failures.record(err)
			continue
		}

		size := getActualFileSize(fullPath, info)
		localTotal += size
		localFilesScanned++
		localBytesScanned += size

		if !shouldSkipFileForLargeTracking(fullPath) && largeFileMinSize != nil {
			minSize := atomic.LoadInt64(largeFileMinSize)
			if size >= minSize {
				trySend(ctx, largeFileChan, fileEntry{Name: child.Name(), Path: fullPath, Size: size}, scanSendTimeout)
			}
		}

		// Update current path occasionally to prevent UI jitter.
		if currentPath != nil && localFilesScanned%int64(batchUpdateSize) == 0 {
			currentPath.Store(fullPath)
		}
	}

	if localTotal > 0 {
		total.Add(localTotal)
	}

	wg.Wait()

	if localFilesScanned > 0 {
		atomic.AddInt64(filesScanned, localFilesScanned)
	}
	if localBytesScanned > 0 {
		atomic.AddInt64(bytesScanned, localBytesScanned)
	}
	if localDirsScanned > 0 {
		atomic.AddInt64(dirsScanned, localDirsScanned)
	}

	failures.record(ctx.Err())
	return total.Load(), failures.first
}

// measureOverviewSize calculates the size of a directory using multiple strategies.
// When scanning Home, it excludes ~/Library to avoid duplicate counting.
// A measurement that covers only part of the tree is returned together with the
// failure that ended it, so callers can show the number without trusting it as
// complete, and so the slow logical walk is not paid for twice.
func measureOverviewSize(ctx context.Context, path string) (int64, error) {
	if path == "" {
		return 0, fmt.Errorf("empty path")
	}

	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		return 0, fmt.Errorf("path must be absolute: %s", path)
	}

	if _, err := os.Stat(path); err != nil {
		return 0, fmt.Errorf("cannot access path: %v", err)
	}

	// Determine if we should exclude ~/Library (when scanning Home)
	home := os.Getenv("HOME")
	excludePath := ""
	if home != "" && path == home {
		excludePath = filepath.Join(home, "Library")
	}

	ctx, cancel := context.WithTimeout(ctx, duTimeout)
	defer cancel()

	ignoreNames := overviewIgnoreNamesForPath(path)
	size, err := getDirectorySizeFromDuWithExcludeAndIgnores(ctx, path, excludePath, ignoreNames)
	if err != nil && size == 0 && ctx.Err() == nil {
		// Only a measurement with nothing usable is worth the recursive walk.
		size, err = getDirectoryLogicalSizeWithExclude(ctx, path, excludePath, ignoreNames)
	}
	if overviewMeasurementStorable(size, err) {
		// A partial total is now safe to record because the snapshot carries the
		// coverage flag with it, so a later paint reads it as a lower bound
		// instead of an exact figure.
		_ = storeOverviewMeasurement(path, size, err != nil)
	}
	if err == nil {
		return size, nil
	}
	if size > 0 {
		return size, err
	}

	if cached, cacheErr := loadCacheFromDisk(path); cacheErr == nil {
		_ = storeOverviewMeasurement(path, cached.TotalSize, cached.State != scanComplete)
		if cached.State != scanComplete {
			// The cached number carries the same gap the scan that wrote it had.
			return cached.TotalSize, fmt.Errorf("cached measurement for %s has partial coverage: %w", path, err)
		}
		return cached.TotalSize, nil
	}

	return 0, fmt.Errorf("unable to measure directory size with fast methods: %w", err)
}

func getDirectorySizeFromDu(ctx context.Context, path string) (int64, error) {
	return getDirectorySizeFromDuWithExclude(ctx, path, "")
}

func getDirectorySizeFromDuWithExclude(ctx context.Context, path string, excludePath string) (int64, error) {
	return getDirectorySizeFromDuWithExcludeAndIgnores(ctx, path, excludePath, nil)
}

// boundedSnippetWriter keeps the first bytes of a command's stderr and reports
// what they say. A failing `du` over a huge tree can write more text than is
// worth holding in memory for a yes/no question, so the rest is counted and
// dropped.
type boundedSnippetWriter struct {
	buf bytes.Buffer
}

const stderrSnippetLimit = 64 << 10

func (w *boundedSnippetWriter) Write(p []byte) (int, error) {
	if remaining := stderrSnippetLimit - w.buf.Len(); remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		w.buf.Write(p) //nolint:errcheck
	}
	return len(p), nil
}

// hasPermissionDenied reports whether the captured text names a permission
// failure. du prints `du: cannot read directory 'x': Permission denied` for each
// unreadable directory and still reports the total for the rest, so this is what
// turns a non-zero exit into either a reusable floor or a measurement to retry.
func (w *boundedSnippetWriter) hasPermissionDenied() bool {
	for _, line := range strings.Split(w.buf.String(), "\n") {
		if containsPermissionDeniedText(line) {
			return true
		}
	}
	return false
}

func containsPermissionDeniedText(text string) bool {
	return strings.Contains(strings.ToLower(text), "permission denied")
}

// duError carries a short diagnostic next to the process status. Unwrap keeps the
// permission, cancellation and exit-status matching the callers use (see
// isPermissionFailure), so showing what du complained about cannot change how a
// failure is classified - and an unreadable directory says so on stderr only,
// which is where the reason comes from.
type duError struct {
	cause  error
	reason string
}

func (e *duError) Error() string {
	if e.reason == "" {
		return e.cause.Error()
	}
	return fmt.Sprintf("%v: %s", e.cause, e.reason)
}

func (e *duError) Unwrap() error { return e.cause }

// duDiagnosticReason pulls the strerror out of the first line du complains on.
// GNU writes "du: cannot read '/a/b': Permission denied" and BSD writes
// "du: /a/b: Permission denied"; both leave the reason after the last ": ",
// which keeps a path containing colons out of the diagnostic. Control characters
// are folded to spaces because this text ends up on one status line.
func duDiagnosticReason(stderr []byte) string {
	for _, line := range strings.Split(string(stderr), "\n") {
		separator := strings.LastIndex(line, ": ")
		if !strings.HasPrefix(line, "du: ") || separator < len("du: ") {
			continue
		}
		reason := strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.IsSpace(r) {
				return ' '
			}
			return r
		}, line[separator+2:]))
		if reason != "" {
			return reason
		}
	}
	return ""
}

func getDirectorySizeFromDuWithExcludeAndIgnores(ctx context.Context, path string, excludePath string, ignoreNames []string) (int64, error) {
	// Validate paths.
	if err := validatePath(path); err != nil {
		return 0, err
	}
	if excludePath != "" {
		if err := validatePath(excludePath); err != nil {
			return 0, err
		}
	}
	for _, ignoreName := range ignoreNames {
		if err := validateDuIgnoreName(ignoreName); err != nil {
			return 0, err
		}
	}

	runDuSize := func(target string) (int64, error) {
		if _, err := os.Stat(target); err != nil {
			return 0, err
		}

		ctx, cancel := context.WithTimeout(ctx, duTimeout)
		defer cancel()

		args := []string{"-skPx"}
		for _, ignoreName := range ignoreNames {
			args = append(args, duExcludeArgs(ignoreName)...)
		}
		args = append(args, target)
		cmd := exec.CommandContext(ctx, "du", args...)
		var stdout bytes.Buffer
		cmd.Stdout = &stdout
		// du names the directories it could not read on stderr, and that is the
		// only place its failures appear: the process itself just exits non-zero.
		// Captured with a cap because a tree with millions of unreadable files can
		// write more than is worth holding; the first lines carry the verdict.
		var stderr boundedSnippetWriter
		cmd.Stderr = &stderr

		runErr := cmd.Run()
		fields := strings.Fields(stdout.String())
		if ctx.Err() != nil {
			runErr = ctx.Err()
		}
		// A cancelled measurement is already classified by the context; only a
		// real du failure carries its own reason.
		if runErr != nil && ctx.Err() == nil {
			runErr = &duError{cause: runErr, reason: duDiagnosticReason(stderr.buf.Bytes())}
		}
		if len(fields) == 0 {
			if runErr != nil {
				return 0, fmt.Errorf("du failed for %s: %w", target, runErr)
			}
			return 0, fmt.Errorf("du output empty for %s", target)
		}
		kb, parseErr := strconv.ParseInt(fields[0], 10, 64)
		if parseErr != nil {
			return 0, fmt.Errorf("failed to parse du output: %w", parseErr)
		}
		if kb < 0 {
			return 0, fmt.Errorf("du size invalid: %d", kb)
		}
		// du exits non-zero when part of the tree is unreadable, but it still
		// prints the aggregate for the part it could read. Keep the bytes *and*
		// the failure: dropping the bytes makes every caller re-measure the same
		// tree with a much slower recursive walk, and dropping the error hides
		// from the caller that the number is not a full measurement. The stderr
		// decides which kind of failure it was: a permission denial will repeat,
		// so the bytes du did count are a floor worth keeping.
		if runErr != nil {
			if stderr.hasPermissionDenied() {
				runErr = errors.Join(runErr, fs.ErrPermission)
			}
			return kb * 1024, fmt.Errorf("du incomplete for %s: %w", target, runErr)
		}
		return kb * 1024, nil
	}

	// When excluding a path (e.g., ~/Library), subtract only that exact directory instead of ignoring every "Library"
	if excludePath != "" {
		if filepath.Dir(filepath.Clean(excludePath)) == filepath.Clean(path) {
			return getDirectorySizeFromDuSkippingImmediateChild(ctx, path, excludePath, runDuSize)
		}

		totalSize, err := runDuSize(path)
		if err != nil {
			return 0, err
		}
		excludeSize, err := runDuSize(excludePath)
		if err != nil {
			if !os.IsNotExist(err) {
				return 0, err
			}
			excludeSize = 0
		}
		if excludeSize > totalSize {
			excludeSize = 0
		}
		return totalSize - excludeSize, nil
	}

	return runDuSize(path)
}

// duExcludeArgs returns the flag pair du uses to exclude a basename pattern.
// GNU du (Linux) takes --exclude=NAME while BSD du (macOS) takes -I NAME.
func duExcludeArgs(ignoreName string) []string {
	if runtime.GOOS == "linux" {
		return []string{"--exclude=" + ignoreName}
	}
	return []string{"-I", ignoreName}
}

func validateDuIgnoreName(name string) error {
	if name == "" {
		return fmt.Errorf("empty du ignore name")
	}
	if strings.Contains(name, "\x00") {
		return fmt.Errorf("du ignore name contains null bytes")
	}
	if strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("du ignore name must be a basename: %s", name)
	}
	return nil
}

func overviewIgnoreNamesForPath(path string) []string {
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil
	}

	ignoreNames := make([]string, 0, len(overviewDuIgnoreNames))
	for _, entry := range entries {
		name := entry.Name()
		if overviewDuIgnoreNames[name] && entry.IsDir() {
			ignoreNames = append(ignoreNames, name)
		}
	}
	return ignoreNames
}

func getDirectorySizeFromDuSkippingImmediateChild(ctx context.Context, path string, excludePath string, runDuSize func(string) (int64, error)) (int64, error) {
	path = filepath.Clean(path)
	excludePath = filepath.Clean(excludePath)

	rel, err := filepath.Rel(path, excludePath)
	if err != nil {
		return 0, err
	}
	if rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return 0, fmt.Errorf("exclude path is outside base: %s", excludePath)
	}
	if strings.Contains(rel, string(os.PathSeparator)) {
		return 0, fmt.Errorf("exclude path is not an immediate child: %s", excludePath)
	}

	entries, err := os.ReadDir(path)
	if err != nil {
		return 0, err
	}

	var total int64
	var failures scanFailures
	if info, err := os.Lstat(path); err == nil {
		atomic.AddInt64(&total, getActualFileSize(path, info))
	} else {
		failures.record(err)
	}

	var wg sync.WaitGroup
	workerCount := min(max(runtime.NumCPU()*2, 2), 8)
	sem := make(chan struct{}, workerCount)

	for _, entry := range entries {
		if ctx.Err() != nil {
			failures.record(ctx.Err())
			break
		}
		fullPath := filepath.Join(path, entry.Name())
		if filepath.Clean(fullPath) == excludePath {
			continue
		}

		if entry.Type()&fs.ModeSymlink != 0 || !entry.IsDir() {
			info, err := entry.Info()
			if err != nil {
				failures.record(err)
				continue
			}
			atomic.AddInt64(&total, getActualFileSize(fullPath, info))
			continue
		}

		if err := acquireScanPermit(ctx, sem); err != nil {
			failures.record(err)
			break
		}
		wg.Go(func() {
			defer func() { <-sem }()

			size, err := runDuSize(fullPath)
			failures.record(err)
			atomic.AddInt64(&total, size)
		})
	}

	wg.Wait()

	return total, failures.first
}

// getDirectoryLogicalSizeWithExclude walks the tree and sums file sizes. It is
// the fallback for a `du` run that produced nothing usable, so it reports its
// own gaps instead of returning a quietly smaller total: the caller already has
// to handle a partial result from du, and an unmarked partial from the fallback
// would erase the difference.
func getDirectoryLogicalSizeWithExclude(ctx context.Context, path string, excludePath string, ignoreNames []string) (int64, error) {
	var total int64
	var failures scanFailures
	rootDevice := scanDeviceOf(path)
	err := filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			failures.record(err)
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		// Skip excluded path and the names the overview already excludes by name.
		if p == excludePath || (p != path && d.IsDir() && slices.Contains(ignoreNames, d.Name())) {
			return filepath.SkipDir
		}
		if d.IsDir() {
			if p != path && rootDevice.isMountPoint(p, d) {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			failures.record(err)
			return nil
		}
		total += getActualFileSize(p, info)
		return nil
	})
	failures.record(err)
	return total, failures.first
}

// countableFileSize returns the on-disk size to attribute to a regular file.
// Hardlinked files are deduplicated the way `du` does: the first link counts
// its full size and subsequent links seen in the same scan count zero. The
// bool reports whether this call was a deduplicated (zero-counted) hardlink.
// A nil seen map disables deduplication.
func countableFileSize(info fs.FileInfo, seen *sync.Map) (int64, bool) {
	size := getActualFileSize("", info)
	if seen == nil {
		return size, false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink <= 1 {
		return size, false
	}
	key := [2]uint64{uint64(uint32(stat.Dev)), stat.Ino}
	if _, loaded := seen.LoadOrStore(key, struct{}{}); loaded {
		return 0, true
	}
	return size, false
}

func getActualFileSize(_ string, info fs.FileInfo) int64 {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return info.Size()
	}

	actualSize := stat.Blocks * 512
	if actualSize < info.Size() {
		return actualSize
	}
	return info.Size()
}

// fileDevice reports the device that holds a stat result. It is a variable so
// tests can present a directory as a mount point without attaching a volume.
var fileDevice = func(_ string, info fs.FileInfo) (uint64, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint64(stat.Dev), true
}

// scanDevice is the file system a traversal stays on, like `du -x`. A mounted
// volume below the scanned path (a simulator runtime, a disk image, a network
// share) holds data that is not on this disk, so counting it would report
// space the user cannot reclaim here (#1979). A zero value never matches, so
// an unreadable root falls back to crossing nothing out.
type scanDevice struct {
	dev uint64
	ok  bool
}

func scanDeviceOf(root string) scanDevice {
	info, err := os.Stat(root)
	if err != nil {
		return scanDevice{}
	}
	dev, ok := fileDevice(root, info)
	return scanDevice{dev: dev, ok: ok}
}

// isMountPoint reports whether the directory entry at path lives on another
// file system than the scan root. An entry whose device cannot be read is
// treated as local so a stat failure never hides data.
func (d scanDevice) isMountPoint(path string, entry fs.DirEntry) bool {
	if !d.ok {
		return false
	}
	info, err := entry.Info()
	if err != nil {
		return false
	}
	return d.isOtherDevice(path, info)
}

// isOtherDevice is isMountPoint for a caller that already holds the FileInfo,
// such as a Spotlight candidate, which can name a file below a mount point.
func (d scanDevice) isOtherDevice(path string, info fs.FileInfo) bool {
	if !d.ok {
		return false
	}
	dev, ok := fileDevice(path, info)
	return ok && dev != d.dev
}

func getLastAccessTimeFromInfo(info fs.FileInfo) time.Time {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return time.Time{}
	}
	return fileLastAccessTime(stat)
}
