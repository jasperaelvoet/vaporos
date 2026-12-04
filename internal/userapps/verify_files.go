package userapps

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

// `vos apps verify`: an installing app's files against the MD5 lists
// among them (docs/CONTRACTS.md "Apps", Checking the files).

const (
	maxListBytes   = 1 << 20 // one .md5 list
	maxLists       = 16
	maxListDepth   = 2 // folders below files/
	maxVerifyFiles = 100000
	verifyWorkers  = 4
)

// verifyEvery throttles the progress lines (a variable for tests).
var verifyEvery = time.Second

// VerifyResult is the line `vos apps verify` prints.
type VerifyResult struct {
	Checked string   `json:"checked"`
	Damaged []string `json:"damaged"`
	Files   int      `json:"files"`
	Bytes   int64    `json:"bytes"`
	// unread counts the damaged files that could not be read, so the
	// command judges the files place again (a drive lost mid-check).
	unread int
}

// listed is one line of a list: a path relative to files/, before it is
// looked up, and the sum it should have.
type listed struct {
	parts []string
	sum   [md5.Size]byte
}

// verifyEntry is a listed file found on the disk.
type verifyEntry struct {
	rel  string // relative to files/, spelled as on the disk
	size int64
	sum  [md5.Size]byte
}

// verifyFiles checks the files under p's files/ against its lists,
// writing progress lines to progress.
func verifyFiles(ctx context.Context, p gamedrive.Place, progress io.Writer) (VerifyResult, error) {
	res := VerifyResult{Checked: CheckedUnchecked, Damaged: []string{}}
	rootfd, err := openPlaceDir(p)
	if err != nil {
		return res, jobFail(CodeVerifyFailed, "%v", err)
	}
	defer unix.Close(rootfd)
	filesfd, err := openDirAt(rootfd, filesDir)
	if err != nil {
		return res, jobFail(CodeVerifyFailed, "%v", err)
	}
	defer unix.Close(filesfd)

	var entries []verifyEntry
	seen := map[string]bool{}
	for _, list := range findLists(filesfd) {
		if len(entries) >= maxVerifyFiles {
			break
		}
		dir, name := path.Split(list)
		dfd, err := openDirAt(filesfd, strings.TrimSuffix(dir, "/"))
		if err != nil {
			continue
		}
		b, err := readAt(dfd, name, maxListBytes)
		unix.Close(dfd)
		if err != nil {
			continue
		}
		for _, l := range parseList(b, splitRel(strings.TrimSuffix(dir, "/"))) {
			names, st, err := resolveFold(filesfd, l.parts)
			if err != nil || !isRegStat(&st) {
				continue // not among the uploads: a part left out
			}
			rel := strings.Join(names, "/")
			if seen[rel] {
				continue
			}
			seen[rel] = true
			entries = append(entries, verifyEntry{rel: rel, size: st.Size, sum: l.sum})
			if len(entries) >= maxVerifyFiles {
				break
			}
		}
	}
	if len(entries) == 0 {
		return res, nil
	}

	var total int64
	for _, e := range entries {
		total += e.size
	}
	var done atomic.Int64
	stopLines := make(chan struct{})
	linesDone := make(chan struct{})
	go func() {
		defer close(linesDone)
		t := time.NewTicker(verifyEvery)
		defer t.Stop()
		for {
			printLine(progress, UnpackProgress{Bytes: done.Load(), Total: total})
			select {
			case <-stopLines:
				return
			case <-t.C:
			}
		}
	}()

	work := make(chan verifyEntry)
	var mu sync.Mutex
	var damaged []string
	var unread int
	var wg sync.WaitGroup
	for range verifyWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for e := range work {
				ok, err := hashMatches(ctx, filesfd, e, &done)
				if ctx.Err() != nil {
					continue
				}
				if err != nil || !ok {
					mu.Lock()
					damaged = append(damaged, e.rel)
					if err != nil {
						unread++
					}
					mu.Unlock()
				}
			}
		}()
	}
	for _, e := range entries {
		if ctx.Err() != nil {
			break
		}
		work <- e
	}
	close(work)
	wg.Wait()
	close(stopLines)
	<-linesDone
	if err := ctx.Err(); err != nil {
		return res, jobFail(CodeVerifyFailed, "%v", err)
	}
	printLine(progress, UnpackProgress{Bytes: done.Load(), Total: total})
	res.Files, res.Bytes, res.unread = len(entries), done.Load(), unread
	res.Checked = CheckedOK
	if len(damaged) > 0 {
		slices.Sort(damaged)
		res.Checked, res.Damaged = CheckedDamaged, damaged[:min(len(damaged), MaxDamaged)]
	}
	return res, nil
}

// findLists are the .md5 lists in files/ (the folder filesfd) and at most
// maxListDepth folders below it, relative to files/: regular files no
// symlink leads to, their names not starting with a dot, at most
// maxLists, shallowest first.
func findLists(filesfd int) []string {
	var lists []string
	level := []string{""}
	for depth := 0; depth <= maxListDepth && len(level) > 0; depth++ {
		var next []string
		for _, dir := range level {
			fd, err := openDirAt(filesfd, dir)
			if err != nil {
				continue
			}
			names, _ := readNamesAt(fd, maxFoldNames)
			slices.Sort(names)
			for _, n := range names {
				if strings.HasPrefix(n, ".") {
					continue
				}
				st, err := lstatAt(fd, n)
				if err != nil {
					continue
				}
				rel := path.Join(dir, n)
				switch {
				case isRegStat(&st) && hasSuffixFold(n, ".md5") && st.Size <= maxListBytes:
					if len(lists) < maxLists {
						lists = append(lists, rel)
					}
				case isDirStat(&st) && depth < maxListDepth:
					next = append(next, rel)
				}
			}
			unix.Close(fd)
		}
		level = next
	}
	return lists
}

// parseList reads an .md5 list whose folder is dir (relative to files/):
// `<32 hex> *<path>` or `<32 hex>  <path>` per line, `\` or `/` between
// folders, `..` never above files/. Anything else is skipped.
func parseList(b []byte, dir []string) []listed {
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	var out []listed
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimRight(line, "\r \t")
		if line == "" || line[0] == ';' || line[0] == '#' || len(line) < 35 {
			continue
		}
		if line[32] != ' ' || (line[33] != '*' && line[33] != ' ') {
			continue
		}
		var l listed
		if n, err := hex.Decode(l.sum[:], []byte(line[:32])); err != nil || n != md5.Size {
			continue
		}
		parts, ok := listedPath(dir, line[34:])
		if !ok {
			continue
		}
		l.parts = parts
		out = append(out, l)
	}
	return out
}

// listedPath is p, a list's path, from the list's folder dir: false for
// an absolute path, a drive letter, or one that leaves files/.
func listedPath(dir []string, p string) ([]string, bool) {
	p = strings.ReplaceAll(p, `\`, "/")
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, ":") || strings.ContainsRune(p, 0) {
		return nil, false
	}
	parts := slices.Clone(dir)
	for _, c := range strings.Split(p, "/") {
		switch c {
		case "", ".":
		case "..":
			if len(parts) == 0 {
				return nil, false
			}
			parts = parts[:len(parts)-1]
		default:
			parts = append(parts, c)
		}
	}
	return parts, len(parts) > 0
}

// hashMatches reads e (no symlink followed) and compares its MD5,
// counting the bytes read into done.
func hashMatches(ctx context.Context, filesfd int, e verifyEntry, done *atomic.Int64) (bool, error) {
	dir, name := path.Split(e.rel)
	dfd, err := openDirAt(filesfd, strings.TrimSuffix(dir, "/"))
	if err != nil {
		return false, err
	}
	fd, err := unix.Openat(dfd, name, atReadFlags, 0)
	unix.Close(dfd)
	if err != nil {
		return false, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() {
		return false, errors.New("not a regular file")
	}
	h := md5.New()
	buf := make([]byte, 1<<20)
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		n, err := f.Read(buf)
		h.Write(buf[:n])
		done.Add(int64(n))
		if err == io.EOF {
			break
		}
		if err != nil {
			return false, err
		}
	}
	return bytes.Equal(h.Sum(nil), e.sum[:]), nil
}
