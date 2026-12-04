package userapps

import (
	"bytes"
	"encoding/hex"
	"errors"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

// FreeArc's unarc.dll, which FitGirl's setups unpack with, sizes its
// buffers by finding the largest block of address space it can reserve
// (docs/CONTRACTS.md "Apps", Launch hook, FitGirl's unarc.dll). Its
// binary search ends holding that block only when VirtualAlloc's limit
// falls on a page, as on Windows; under Wine it may end on a failed try,
// and the sum over every block of 10 MiB or more then finds the same
// block again until the thread's stack overflows: the setup hangs at
// 0%. Its midpoint (lo+hi)/2 also overflows when a 32-bit setup that may
// use 4 GiB reserves 2 GiB. Inno writes unarc.dll into %TEMP%\is-<…>.tmp\
// under a second before it loads it, so the watcher patches it as soon
// as it sees it, in place, where the bytes are exactly these.

const maxUnarc = 16 << 20

var unarcRe = regexp.MustCompile(`(?i)^unarc\.dll$`)

// unarcPatch is one function's code before and after; ".." is any byte,
// kept as it is (a call's offset).
type unarcPatch struct {
	old, new []byte
	free     []bool
}

func newUnarcPatch(old, new string) unarcPatch {
	parse := func(s string) ([]byte, []bool) {
		f := strings.Fields(s)
		b, free := make([]byte, len(f)), make([]bool, len(f))
		for i, x := range f {
			if x == ".." {
				free[i] = true
				continue
			}
			v, err := hex.DecodeString(x)
			if err != nil || len(v) != 1 {
				panic("unarc patch: " + x)
			}
			b[i] = v[0]
		}
		return b, free
	}
	o, oa := parse(old)
	n, na := parse(new)
	if len(o) != len(n) || !slices.Equal(oa, na) {
		panic("unarc patch: old and new differ in shape")
	}
	return unarcPatch{old: o, new: n, free: oa}
}

var unarcPatches = []unarcPatch{
	// The probe's constructor (unarc.dll has two copies): the midpoint
	// becomes mov ebx,ebp; add ebx,edi; rcr ebx,1 (the carry kept), and
	// after a failed try it tries lo again, so it ends holding its block
	// unless lo itself fails.
	newUnarcPatch(
		"55 57 56 53 83 ec 0c 8b 74 24 20 c7 06 00 00 00 00 bd 00 00 00 00 bf ff ff ff ff 89 34 24 e8 .. .. .. .. "+
			"8d 44 3d 00 89 c3 d1 eb 89 5c 24 04 89 34 24 e8 .. .. .. .. "+
			"83 3e 00 74 04 89 dd eb 02 89 df 89 f8 29 e8 83 f8 01 77 d0",
		"55 57 56 53 83 ec 0c 8b 74 24 20 c7 06 00 00 00 00 bd 00 00 00 00 bf ff ff ff ff 89 34 24 e8 .. .. .. .. "+
			"89 eb 01 fb d1 db 66 90 89 5c 24 04 89 34 24 e8 .. .. .. .. "+
			"83 3e 00 74 07 89 dd 8d 47 ff eb 04 89 df 89 f8 39 e8 77 d0"),
	// The sum: a block it does not hold ends it (xor eax,eax;
	// cmp [esi],eax; je), and size > 0x9fffff is the same test on the
	// size's upper half (cmp word [esi+6],0x9f; jbe).
	newUnarcPatch(
		"83 ec 2c 89 5c 24 24 89 74 24 28 8b 74 24 30 b8 00 00 00 00 81 7e 04 ff ff 9f 00 76 23 "+
			"8d 5c 24 10 89 1c 24 e8 .. .. .. .. 89 1c 24 e8 .. .. .. .. 03 46 04",
		"83 ec 2c 89 5c 24 24 89 74 24 28 8b 74 24 30 31 c0 39 06 74 2b 66 81 7e 06 9f 00 76 23 "+
			"8d 5c 24 10 89 1c 24 e8 .. .. .. .. 89 1c 24 e8 .. .. .. .. 03 46 04"),
}

// matchAt reports whether b at i holds pat (free's bytes aside).
func matchAt(b []byte, i int, pat []byte, free []bool) bool {
	if i < 0 || i+len(pat) > len(b) {
		return false
	}
	for j, x := range pat {
		if !free[j] && b[i+j] != x {
			return false
		}
	}
	return true
}

// find lists where pat occurs in b, searching by its first fixed bytes.
func find(b, pat []byte, free []bool) []int {
	n := 0
	for n < len(free) && !free[n] {
		n++
	}
	var at []int
	for i := 0; i < len(b); {
		j := bytes.Index(b[i:], pat[:n])
		if j < 0 {
			break
		}
		if matchAt(b, i+j, pat, free) {
			at = append(at, i+j)
		}
		i += j + 1
	}
	return at
}

// unarcEdit is one place to write.
type unarcEdit struct {
	off  int64
	data []byte
}

// unarcEdits returns the writes that patch b, and how many places were
// patched already.
func unarcEdits(b []byte) (edits []unarcEdit, done int) {
	for _, p := range unarcPatches {
		for _, i := range find(b, p.old, p.free) {
			data := bytes.Clone(b[i : i+len(p.old)])
			for j, x := range p.new {
				if !p.free[j] {
					data[j] = x
				}
			}
			edits = append(edits, unarcEdit{off: int64(i), data: data})
		}
		done += len(find(b, p.new, p.free))
	}
	return edits, done
}

// unarc patches the unarc.dll name in the folder dfd (rel from the root),
// once per version of it. It patches without waiting for the file to
// settle (Inno writes it front to back, so a pattern found was written
// already, and the setup loads it within a second); only a file with no
// known probe waits for clsSettle before it is noted.
func (c *clsFixer) unarc(dfd int, rel, name string) {
	st, err := lstatAt(dfd, name)
	if err != nil || !isRegStat(&st) || st.Size > maxUnarc {
		return
	}
	if c.done[rel] == stampOf(&st) {
		return
	}
	n, known, err := patchUnarc(dfd, name, &st)
	if err == nil && !known && !settled(&st) {
		return // maybe not all written yet: look again
	}
	var after unix.Stat_t
	if unix.Fstatat(dfd, name, &after, unix.AT_SYMLINK_NOFOLLOW) == nil {
		c.done[rel] = stampOf(&after)
	} else {
		c.done[rel] = stampOf(&st)
	}
	switch {
	case err != nil:
		c.log.line("cls-fix: %s: %v", rel, err)
	case n > 0:
		c.log.line("cls-fix: patched %s (memory probe, %d %s)", rel, n, plural(n, "place", "places"))
	case !known:
		c.log.line("cls-fix: %s: no memory probe it knows, left as it is", rel)
	}
}

// patchUnarc writes unarcEdits into name, opened without following a
// symlink relative to dfd, which must still be the file lstat saw. known
// is whether any place was found, patched now or before.
func patchUnarc(dfd int, name string, seen *unix.Stat_t) (n int, known bool, err error) {
	fd, err := unix.Openat(dfd, name, unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return 0, false, err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return 0, false, err
	}
	if !isRegStat(&st) || st.Ino != seen.Ino || st.Dev != seen.Dev || st.Size > maxUnarc {
		return 0, false, errors.New("changed while it was opened")
	}
	b := make([]byte, st.Size)
	for off := 0; off < len(b); {
		k, err := unix.Pread(fd, b[off:], int64(off))
		if err != nil {
			return 0, false, err
		}
		if k == 0 {
			b = b[:off]
			break
		}
		off += k
	}
	edits, done := unarcEdits(b)
	for i, e := range edits {
		if _, err := unix.Pwrite(fd, e.data, e.off); err != nil {
			return i, true, err
		}
	}
	return len(edits), len(edits)+done > 0, nil
}
