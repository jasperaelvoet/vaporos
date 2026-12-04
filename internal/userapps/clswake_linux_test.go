package userapps

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

// A file written into a temp folder wakes the watcher long before its
// next poll.
func TestClsFixWakesOnWrite(t *testing.T) {
	if w := newTempWaker(); w == nil {
		t.Skip("no inotify")
	} else {
		w.close()
	}
	b := newClsBox(t)
	dir := t.TempDir()
	old, poll := procDir, clsPoll
	t.Cleanup(func() { procDir, clsPoll = old, poll })
	procDir, clsPoll = dir, time.Hour
	writeProcStat(t, dir, 77, "S", 1000)
	hookMust(t, os.MkdirAll(filepath.Join(b.temp, "is-1.tmp"), 0o755))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- clsFix(ctx, gamedrive.Place{Base: b.root, System: true}, 77) }()
	t.Cleanup(func() { cancel(); <-done })
	time.Sleep(200 * time.Millisecond) // its first pass

	fixed := unarcBinary(t, unarcCtorAFixed, unarcCtorBFixed, unarcSumFixed)
	// A folder made after the first pass is watched through its parent.
	for _, rel := range []string{"is-1.tmp/unarc.dll", "is-2.tmp/unarc.dll"} {
		p := b.write(rel, unarcBinary(t, unarcCtorA, unarcCtorB, unarcSum))
		deadline := time.Now().Add(3 * time.Second)
		for !bytes.Equal(b.read(p), fixed) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: not woken", rel)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
}
