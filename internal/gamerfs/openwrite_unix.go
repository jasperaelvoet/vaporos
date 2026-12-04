//go:build unix

package gamerfs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"golang.org/x/sys/unix"
)

// O_NONBLOCK so a FIFO fails at once (ENXIO without a reader) instead of
// hanging the open.
const writeFlags = unix.O_WRONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC

func openWriteAt(root string, parts []string, perm os.FileMode, mk mkdirSpec, mkdirs bool) (*os.File, error) {
	rootfd, err := openRoot(root, mk.uid)
	if err != nil {
		return nil, err
	}
	last := len(parts) - 1
	walk := &mk
	if !mkdirs {
		walk = nil
	}
	dfd, err := walkDirs(rootfd, root, parts[:last], walk)
	if err != nil {
		return nil, err
	}
	defer unix.Close(dfd)
	path := join(root, parts)
	// O_EXCL tells whether this call made the file, and so may set its owner.
	fd, err := unix.Openat(dfd, parts[last], writeFlags|unix.O_CREAT|unix.O_EXCL, 0o600)
	created := err == nil
	if errors.Is(err, unix.EEXIST) {
		fd, err = unix.Openat(dfd, parts[last], writeFlags, 0)
	}
	if errors.Is(err, unix.ENXIO) {
		err = ErrNotRegular
	}
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	fail := func(op string, err error) (*os.File, error) {
		unix.Close(fd)
		return nil, &fs.PathError{Op: op, Path: path, Err: err}
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fail("stat", err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return fail("open", ErrNotRegular)
	}
	if st.Nlink != 1 {
		return fail("open", fmt.Errorf("%d links to the file", st.Nlink))
	}
	if created {
		// chown before chmod: chown clears set-id bits.
		if mk.uid >= 0 || mk.gid >= 0 {
			if err := unix.Fchown(fd, mk.uid, mk.gid); err != nil {
				unix.Unlinkat(dfd, parts[last], 0)
				return fail("chown", err)
			}
		}
		if err := unix.Fchmod(fd, uint32(perm)); err != nil {
			unix.Unlinkat(dfd, parts[last], 0)
			return fail("chmod", err)
		}
	} else {
		owner := mk.uid
		if owner < 0 {
			owner = os.Geteuid()
		}
		if int(st.Uid) != owner {
			return fail("open", fmt.Errorf("owned by uid %d, not %d", st.Uid, owner))
		}
	}
	if err := unix.SetNonblock(fd, false); err != nil {
		return fail("fcntl", err)
	}
	return os.NewFile(uintptr(fd), path), nil
}
