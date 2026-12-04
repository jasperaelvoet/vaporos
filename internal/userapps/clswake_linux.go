package userapps

import (
	"context"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

// clsWakeGap lets a burst of writes end before the pass it wakes.
var clsWakeGap = 20 * time.Millisecond

// tempWaker wakes the watcher when a file in a temp folder it looked in
// was written and closed, moved in or made: Inno loads unarc.dll within
// a second of writing it, sooner than a poll may come.
type tempWaker struct{ fd int }

func newTempWaker() *tempWaker {
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		return nil
	}
	return &tempWaker{fd: fd}
}

// watch adds the folder dfd, the open directory itself (a watch on the
// same folder again is the same watch).
func (w *tempWaker) watch(dfd int) {
	if w == nil {
		return
	}
	unix.InotifyAddWatch(w.fd, "/proc/self/fd/"+strconv.Itoa(dfd),
		unix.IN_CLOSE_WRITE|unix.IN_MOVED_TO|unix.IN_CREATE|unix.IN_ONLYDIR)
}

// wait returns after d, or sooner once a watched folder changed; false
// once ctx ended.
func (w *tempWaker) wait(ctx context.Context, d time.Duration) bool {
	if w == nil {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	ms := int(d / time.Millisecond)
	for ms > 0 && ctx.Err() == nil {
		step := min(ms, 100) // ctx is looked at every 100 ms
		n, err := unix.Poll([]unix.PollFd{{Fd: int32(w.fd), Events: unix.POLLIN}}, step)
		if n > 0 {
			time.Sleep(clsWakeGap)
			var buf [4096]byte
			for {
				if k, _ := unix.Read(w.fd, buf[:]); k <= 0 {
					break
				}
			}
			break
		}
		if err != nil && err != unix.EINTR {
			time.Sleep(time.Duration(step) * time.Millisecond)
		}
		ms -= step
	}
	return ctx.Err() == nil
}

func (w *tempWaker) close() {
	if w != nil {
		unix.Close(w.fd)
	}
}
