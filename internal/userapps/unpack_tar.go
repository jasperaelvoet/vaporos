package userapps

import (
	"archive/tar"
	"context"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// bsdtarPath is the bsdtar the sandboxed re-exec runs, never looked up in
// PATH (tests redirect it).
var bsdtarPath = "/usr/bin/bsdtar"

// newBsdtarCmd is bsdtarCommand (a seam for tests).
var newBsdtarCmd = bsdtarCommand

// bsdtarArgs is bsdtar's whole command line: the archive on fd 3 written
// out as one pax stream. Nothing of the person's is in it.
var bsdtarArgs = []string{"bsdtar", "-c", "-f", "-", "--format", "pax", "@/dev/fd/3"}

// bsdtarEnv is bsdtar's whole environment, one of two fixed ones: for a
// zip, its names without the UTF-8 flag are code page 437, as the zip
// format says (bsdtar gives TAR_READER_OPTIONS to an @archive's reader;
// the zip reader leaves flagged names as they are).
func bsdtarEnv(zip bool) []string {
	if zip {
		return []string{"LC_ALL=C.UTF-8", "TAR_READER_OPTIONS=zip:hdrcharset=CP437"}
	}
	return []string{"LC_ALL=C.UTF-8"}
}

// The exit status of a re-exec that could not set up its sandbox
// (without Landlock too): unpack-failed, not the archive's fault.
const sandboxFailed = 125

// maxBsdtarStderr is what is kept of bsdtar's stderr; any of it fails
// the unpack.
const maxBsdtarStderr = 16 << 10

// stderrBuffer keeps the first maxBsdtarStderr bytes written to it and
// takes the rest without keeping it, so bsdtar never blocks on it.
type stderrBuffer struct {
	mu  sync.Mutex
	b   []byte
	any bool
}

func (s *stderrBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.any = s.any || len(p) > 0
	if room := maxBsdtarStderr - len(s.b); room > 0 {
		s.b = append(s.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

func (s *stderrBuffer) text() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strconv.Quote(string(s.b)), s.any
}

// viaBsdtar unpacks the archive zf (size bytes) through bsdtar, which
// reads it in a sandbox and writes it out as a tar stream that Go checks
// entry by entry as it writes (runTar). Success is the stream's end, every
// entry whole, bsdtar's exit 0 and nothing on its stderr.
func (u *unpacker) viaBsdtar(zf *os.File, size int64, zip bool) error {
	ctx, cancel := context.WithCancel(u.ctx)
	defer cancel()
	if w := sandboxWarning(); w != "" && u.progress != nil {
		io.WriteString(u.progress, w+"\n")
	}
	// bsdtar dies with the thread that started it (Pdeathsig): this one,
	// until it is reaped.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	cmd := newBsdtarCmd(ctx, zf, zip)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return jobFail(ErrUnpackFailed, "%v", err)
	}
	var stderr stderrBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return jobFail(ErrUnpackFailed, "starting bsdtar: %v", err)
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		u.bsdtarProgress(done, cmd.Process.Pid, zf, size)
	}()
	stop := func() {
		close(done)
		wg.Wait()
	}

	err = u.runTar(stdout)
	if err != nil {
		// bsdtar is killed, its pipe closed and it reaped before the
		// caller removes what was written.
		cancel()
		stdout.Close()
		cmd.Wait()
		stop()
		if cerr := u.ctx.Err(); cerr != nil {
			// The time limit (or the command's stop) killed bsdtar mid-stream:
			// the torn stream is not the archive's fault.
			return jobFail(ErrUnpackFailed, "%v (%v)", cerr, err)
		}
		if text, any := stderr.text(); any {
			return jobFail(jobCode(err, ErrUnpackFailed), "%v (bsdtar: %s)", err, text)
		}
		return err
	}
	io.Copy(io.Discard, io.LimitReader(stdout, 1<<20))
	werr := cmd.Wait()
	stop()
	text, any := stderr.text()
	switch {
	case u.ctx.Err() != nil:
		return jobFail(ErrUnpackFailed, "%v", u.ctx.Err())
	case cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == sandboxFailed:
		return jobFail(ErrUnpackFailed, "bsdtar's sandbox could not be set up")
	case werr != nil:
		return jobFail(ErrBadArchive, "bsdtar: %v: %s", werr, text)
	case any:
		return jobFail(ErrBadArchive, "bsdtar warned: %s", text)
	}
	return nil
}

// bsdtarProgress prints, every second until done, how far bsdtar read
// the archive (its own descriptor's position), or without that the bytes
// written so far.
func (u *unpacker) bsdtarProgress(done <-chan struct{}, pid int, zf *os.File, size int64) {
	if u.progress == nil {
		return
	}
	var st unix.Stat_t
	if err := unix.Fstat(int(zf.Fd()), &st); err != nil {
		return
	}
	every := max(progressEvery, time.Second)
	if progressEvery == 0 {
		every = 10 * time.Millisecond
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return
		case <-tick.C:
		}
		if pos, ok := readPos(pid, uint64(st.Dev), uint64(st.Ino)); ok {
			printLine(u.progress, UnpackProgress{Bytes: min(pos, size), Total: size})
		} else {
			printLine(u.progress, UnpackProgress{Bytes: u.written.Load()})
		}
	}
}

// runTar writes the entries of the tar stream r: each checked as it
// arrives (names, types, case, depth, counts and bytes), nothing applied
// of its modes, owners or extended attributes.
func (u *unpacker) runTar(r io.Reader) error {
	tr := tar.NewReader(r)
	for n := 0; ; n++ {
		if err := u.ctx.Err(); err != nil {
			return jobFail(ErrUnpackFailed, "%v", err)
		}
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return jobFail(ErrBadArchive, "the archive's stream: %v", err)
		}
		if n >= maxZipEntries {
			return jobFail(ErrBadArchive, "more than %d entries", maxZipEntries)
		}
		if err := u.claims.name(h.Name); err != nil {
			return err
		}
		if h.Size < 0 || h.Size > u.limit-u.read {
			return jobFail(ErrBadArchive, "the archive holds more than %d bytes", u.limit)
		}
		u.read += h.Size
		if err := u.entry(tr, h); err != nil {
			return err
		}
	}
	u.setDirTimes()
	return nil
}

// entry writes one tar entry.
func (u *unpacker) entry(tr *tar.Reader, h *tar.Header) error {
	name, dir := entryName(h.Name)
	if name == "" || name == "." {
		return nil // an ISO's root
	}
	parts, skip, err := entryParts(h.Name, name)
	if err != nil || skip {
		return err
	}
	switch h.Typeflag {
	case tar.TypeReg, '\x00':
	case tar.TypeDir:
		dir = true
	case tar.TypeLink:
	default:
		return jobFail(ErrBadArchive, "the entry %q is no file or folder (type %q)", h.Name, h.Typeflag)
	}
	if dir && h.Typeflag != tar.TypeDir {
		return jobFail(ErrBadArchive, "the entry %q is a file named as a folder", h.Name)
	}
	if err := CheckEntryPath(name); err != nil {
		return jobFail(ErrBadArchive, "%v", err)
	}
	if err := u.claims.path(parts, dir); err != nil {
		return err
	}
	if dir {
		fd, err := u.dirs(parts)
		if err != nil {
			return err
		}
		unix.Close(fd)
		u.dirTimes = append(u.dirTimes, dirTime{parts, h.ModTime})
		return nil
	}
	if h.Typeflag == tar.TypeLink {
		return u.link(h, parts)
	}
	return u.file(parts, tr, h.Size, h.ModTime, true)
}

// link writes a hardlink as a copy of the file this unpack already wrote
// that it names; any other link is bad-archive.
func (u *unpacker) link(h *tar.Header, parts []string) error {
	target, _ := entryName(h.Linkname)
	exact, ok := u.exact[foldKey(target)]
	if !ok {
		return jobFail(ErrBadArchive, "the entry %q links to %q, no file before it", h.Name, h.Linkname)
	}
	tparts := strings.Split(exact, "/")
	dfd, err := u.dirs(tparts[:len(tparts)-1])
	if err != nil {
		return err
	}
	fd, err := unix.Openat(dfd, tparts[len(tparts)-1], atReadFlags, 0)
	unix.Close(dfd)
	if err != nil {
		return jobFail(ErrUnpackFailed, "open %s: %v", exact, err)
	}
	src := os.NewFile(uintptr(fd), exact)
	defer src.Close()
	fi, err := src.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return jobFail(ErrUnpackFailed, "%s is not a regular file", exact)
	}
	if fi.Size() > u.limit-u.read {
		return jobFail(ErrBadArchive, "the archive holds more than %d bytes", u.limit)
	}
	u.read += fi.Size()
	return u.file(parts, src, fi.Size(), h.ModTime, true)
}
