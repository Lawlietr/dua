package main

import (
	"bufio"
	"encoding/json"
	"os"
	"testing"
	"time"
)

// The NDJSON stream is automation's contract, and it must carry the build
// identity the one-shot JSON path stamps (main.go runJSONMode). A line with an
// empty version is indistinguishable from an unknown build.
func TestRunWatchStdoutStampsVersionAndCommit(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })

	done := make(chan struct{})
	go func() {
		runWatchStdout(10*time.Millisecond, w)
		close(done)
	}()

	line, err := bufio.NewReader(r).ReadBytes('\n')
	if err != nil {
		t.Fatalf("reading the first NDJSON line: %v", err)
	}
	// Closing the read end makes the next Encode fail, which is how the
	// stream loop learns its parent died; it must then return.
	r.Close()

	var snap MetricsSnapshot
	if err := json.Unmarshal(line, &snap); err != nil {
		t.Fatalf("first line is not valid NDJSON: %v", err)
	}
	if snap.Version != version {
		t.Errorf("version = %q, want %q", snap.Version, version)
	}
	if snap.Commit != commit {
		t.Errorf("commit = %q, want %q", snap.Commit, commit)
	}

	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("runWatchStdout did not exit after stdout closed")
	}
}
