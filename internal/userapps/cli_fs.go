package userapps

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

// The vos apps commands work on descriptors, one component at a time,
// never following a symlink: what a program in a prefix or an archive
// left there decides nothing about where they read or write.

const (
	atDirFlags  = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
	atReadFlags = unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
	// maxFoldNames bounds the names read to find one case aside.
	maxFoldNames = 20000
	// maxTreeDepth bounds the folders a purge or a count descends.
	maxTreeDepth = 256
)

var errAmbiguous = errors.New("more than one name matches case aside")

// openPlaceDir opens a place's folder: its base (vapor's home or the
// drive's mount point) by path, then each component below it.
func openPlaceDir(p gamedrive.Place) (int, error) {
	fd, err := unix.Open(p.Base, atDirFlags&^unix.O_NOFOLLOW, 0)
	if err != nil {
		return -1, fmt.Errorf("open %s: %w", p.Base, err)
	}
	return walkDirsAt(fd, splitRel(p.Rel))
}

func splitRel(rel string) []string {
	if rel == "" || rel == "." {
		return nil
	}
	return strings.Split(rel, "/")
}

// openDirAt opens the folder rel beneath dfd, exact names; dfd stays open.
func openDirAt(dfd int, rel string) (int, error) {
	fd, err := unix.Dup(dfd)
	if err != nil {
		return -1, err
	}
	unix.CloseOnExec(fd)
	return walkDirsAt(fd, splitRel(rel))
}

// walkDirsAt descends from dfd (which it takes over) through parts.
func walkDirsAt(dfd int, parts []string) (int, error) {
	for _, name := range parts {
		next, err := unix.Openat(dfd, name, atDirFlags, 0)
		unix.Close(dfd)
		if err != nil {
			return -1, fmt.Errorf("open %s: %w", name, err)
		}
		dfd = next
	}
	return dfd, nil
}

// readNamesAt reads at most max names in the folder dfd (dfd keeps its
// place: the names come from a descriptor of its own).
func readNamesAt(dfd int, max int) ([]string, error) {
	fd, err := unix.Openat(dfd, ".", atDirFlags, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), ".")
	defer f.Close()
	var out []string
	for len(out) < max {
		n := min(1024, max-len(out))
		names, err := f.Readdirnames(n)
		out = append(out, names...)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

// lstatAt is name in dfd as it is, a symlink not followed.
func lstatAt(dfd int, name string) (unix.Stat_t, error) {
	var st unix.Stat_t
	err := unix.Fstatat(dfd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
	return st, err
}

func isDirStat(st *unix.Stat_t) bool   { return st.Mode&unix.S_IFMT == unix.S_IFDIR }
func isRegStat(st *unix.Stat_t) bool   { return st.Mode&unix.S_IFMT == unix.S_IFREG }
func mtimeNanos(st *unix.Stat_t) int64 { return st.Mtim.Nano() }

// lookupFold is name in dfd as it is, else the one name equal to it case
// aside, as Wine finds it.
func lookupFold(dfd int, name string) (string, error) {
	_, err := lstatAt(dfd, name)
	if err != nil && !errors.Is(err, unix.ENOENT) {
		return "", err
	}
	// The listing, even when the name is there: a filesystem that ignores
	// case finds it under another spelling.
	names, lerr := readNamesAt(dfd, maxFoldNames)
	if lerr != nil {
		if err == nil {
			return name, nil
		}
		return "", lerr
	}
	match, want := "", foldKey(name)
	for _, n := range names {
		if n == name {
			return name, nil
		}
		if foldKey(n) == want {
			if match != "" {
				return "", errAmbiguous
			}
			match = n
		}
	}
	switch {
	case match != "":
		return match, nil
	case err == nil:
		return name, nil
	}
	return "", unix.ENOENT
}

// lookupWild is the one name in dfd that matches pattern rune by rune,
// case aside, where '?' matches any one rune: in a path a .lnk holds in
// the code page, '?' stands for a character the code page could not hold
// (a Windows name never has one).
func lookupWild(dfd int, pattern string) (string, error) {
	names, err := readNamesAt(dfd, maxFoldNames)
	if err != nil {
		return "", err
	}
	want := []rune(pattern)
	match := ""
	for _, n := range names {
		got := []rune(n)
		if len(got) != len(want) {
			continue
		}
		ok := true
		for i, r := range want {
			if r != '?' && !strings.EqualFold(string(r), string(got[i])) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		if match != "" {
			return "", errAmbiguous
		}
		match = n
	}
	if match == "" {
		return "", unix.ENOENT
	}
	return match, nil
}

// resolveFold finds parts beneath dfd, each component as it is or else
// case aside, without following a symlink: the names as they are on
// disk, and what the last one is.
func resolveFold(dfd int, parts []string) ([]string, unix.Stat_t, error) {
	return resolveWith(dfd, parts, false)
}

// resolveFoldWild is resolveFold for a path read in the code page: a
// component with a '?' is found by lookupWild.
func resolveFoldWild(dfd int, parts []string) ([]string, unix.Stat_t, error) {
	return resolveWith(dfd, parts, true)
}

func resolveWith(dfd int, parts []string, wild bool) ([]string, unix.Stat_t, error) {
	var st unix.Stat_t
	if len(parts) == 0 {
		return nil, st, errors.New("empty path")
	}
	cur, err := unix.Dup(dfd)
	if err != nil {
		return nil, st, err
	}
	unix.CloseOnExec(cur)
	defer func() { unix.Close(cur) }()
	out := make([]string, 0, len(parts))
	for i, p := range parts {
		look := lookupFold
		if wild && strings.Contains(p, "?") {
			look = lookupWild
		}
		name, err := look(cur, p)
		if err != nil {
			return nil, st, err
		}
		out = append(out, name)
		if i == len(parts)-1 {
			st, err = lstatAt(cur, name)
			return out, st, err
		}
		next, err := unix.Openat(cur, name, atDirFlags, 0)
		if err != nil {
			return nil, st, err
		}
		unix.Close(cur)
		cur = next
	}
	return out, st, nil
}

// removeTreeAt deletes name in dfd and everything under it, as rm -rf
// --one-file-system does: never following a symlink, never descending
// into a folder on another filesystem than dev (which then stays, and is
// an error).
func removeTreeAt(ctx context.Context, dfd int, name string, dev uint64) error {
	return removeTree(ctx, dfd, name, dev, 0)
}

func removeTree(ctx context.Context, dfd int, name string, dev uint64, depth int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fd, err := unix.Openat(dfd, name, atDirFlags, 0)
	switch {
	case errors.Is(err, unix.ENOENT):
		return nil
	case errors.Is(err, unix.ENOTDIR), errors.Is(err, unix.ELOOP):
		if err := unix.Unlinkat(dfd, name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return fmt.Errorf("remove %s: %w", name, err)
		}
		return nil
	case err != nil:
		return fmt.Errorf("open %s: %w", name, err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		unix.Close(fd)
		return err
	}
	if uint64(st.Dev) != dev {
		unix.Close(fd)
		return fmt.Errorf("%s is on another filesystem; left as it is", name)
	}
	if depth >= maxTreeDepth {
		unix.Close(fd)
		return fmt.Errorf("%s is more than %d folders deep", name, maxTreeDepth)
	}
	// A folder a program made read-only is still vapor's to empty.
	if st.Mode&0o700 != 0o700 {
		unix.Fchmod(fd, uint32(st.Mode&0o7777|0o700))
	}
	var first error
	for {
		names, err := readNamesAt(fd, 4096)
		if err != nil && first == nil {
			first = err
		}
		progress := false
		for _, n := range names {
			cst, err := lstatAt(fd, n)
			if errors.Is(err, unix.ENOENT) {
				continue
			}
			if err == nil && isDirStat(&cst) {
				err = removeTree(ctx, fd, n, dev, depth+1)
			} else if err == nil {
				err = unix.Unlinkat(fd, n, 0)
			}
			if err != nil {
				if first == nil {
					first = fmt.Errorf("%s/%s: %w", name, n, err)
				}
				continue
			}
			progress = true
		}
		if len(names) < 4096 || !progress {
			break
		}
	}
	unix.Close(fd)
	if first != nil {
		return first
	}
	if err := unix.Unlinkat(dfd, name, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("remove %s: %w", name, err)
	}
	return nil
}
