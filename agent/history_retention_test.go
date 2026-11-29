package agent

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestHistoryStore_RetentionIsZeroUntilStartGC(t *testing.T) {
	store, err := OpenHistoryStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatalf("OpenHistoryStore: %v", err)
	}
	defer store.Close()

	if got := store.Retention(); got != 0 {
		t.Fatalf("Retention before StartGC = %v, want 0", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store.StartGC(ctx, 72*time.Hour, time.Hour, nil)
	if got := store.Retention(); got != 72*time.Hour {
		t.Fatalf("Retention after StartGC = %v, want 72h", got)
	}
}
