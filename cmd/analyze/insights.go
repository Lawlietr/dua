package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// createInsightEntries returns the list of hidden-space insight entries
// to show in the overview screen alongside the standard directory entries.
func createInsightEntries() []dirEntry {
	home := os.Getenv("HOME")
	if home == "" {
		return nil
	}

	var entries []dirEntry

	// Old Downloads: ~/Downloads (files older than 90 days)
	downloadsPath := filepath.Join(home, "Downloads")
	if info, err := os.Stat(downloadsPath); err == nil && info.IsDir() {
		entries = append(entries, dirEntry{
			Name:  "Old Downloads (90d+)",
			Path:  downloadsPath,
			IsDir: true,
			Size:  -1,
		})
	}

	// Cleanable paths: rebuildable caches the user can safely delete.
	// The general cache root (~/.cache) is intentionally omitted here because
	// the specific cache subdirectories below are already its children;
	// listing both would double-count the same bytes.
	cleanablePaths := []struct {
		name string
		path string
	}{
		// Universal (everyone has these)
		{"System Logs", filepath.Join(home, ".local", "share", "logs")},
		{"Trash", filepath.Join(home, ".local", "share", "Trash")},
		{"pip Cache", filepath.Join(home, ".cache", "pip")},
		{"uv Cache", filepath.Join(home, ".cache", "uv")},
		{"Go Build Cache", filepath.Join(home, ".cache", "go-build")},
		{"JetBrains Cache", filepath.Join(home, ".cache", "JetBrains")},
		{"Gradle Cache", filepath.Join(home, ".gradle", "caches")},
		{"npm Cache", filepath.Join(home, ".npm", "_cacache")},
		{"Rust Cargo Registry", filepath.Join(home, ".cargo", "registry")},
	}
	for _, c := range cleanablePaths {
		if info, err := os.Stat(c.path); err == nil && info.IsDir() {
			entries = append(entries, dirEntry{
				Name:  c.name,
				Path:  c.path,
				IsDir: true,
				Size:  -1,
			})
		}
	}

	return entries
}

// measureInsightSize measures the size of a path.
// Old Downloads is treated specially: only files older than 90 days are counted.
func measureInsightSize(ctx context.Context, path string) (int64, error) {
	if isOldDownloadsOverviewPath(path) {
		return measureOldDownloads(ctx, path, 90)
	}

	return measureOverviewSize(ctx, path)
}

// isOldDownloadsOverviewPath reports whether path is the age-filtered Old
// Downloads overview entry. The whole-folder caches do not describe it, so it
// is kept out of every cache tier.
func isOldDownloadsOverviewPath(path string) bool {
	home := os.Getenv("HOME")
	return home != "" && path == filepath.Join(home, "Downloads")
}

// measureOldDownloads calculates total size of files in a directory
// that haven't been modified in the given number of days.
func measureOldDownloads(ctx context.Context, dir string, daysOld int) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, duTimeout)
	defer cancel()
	var failures scanFailures
	cutoff := time.Now().AddDate(0, 0, -daysOld)
	var total int64

	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}

	for _, entry := range entries {
		if ctx.Err() != nil {
			failures.record(ctx.Err())
			break
		}
		// Skip hidden files.
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}

		info, err := entry.Info()
		if err != nil {
			failures.record(err)
			continue
		}

		if info.ModTime().Before(cutoff) {
			if entry.IsDir() {
				// Share the overview's du runner: it keeps the bytes a failing
				// du still measured, and honours the deadline.
				size, err := getDirectorySizeFromDu(ctx, filepath.Join(dir, entry.Name()))
				failures.record(err)
				total += size
			} else {
				total += info.Size()
			}
		}
	}

	return total, failures.first
}
