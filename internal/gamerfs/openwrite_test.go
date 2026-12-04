//go:build unix

package gamerfs

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestOpenWriteAt(t *testing.T) {
	withUmask(t, 0o077)
	root := t.TempDir()
	me := os.Geteuid()
	f, err := OpenWriteAt(root, "apps/a1/files/Setup.exe.vos-part", 0o644, me, os.Getegid(), DirPerm(0o755))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("hello"), 0); err != nil {
		t.Fatal(err)
	}
	f.Close()
	path := filepath.Join(root, "apps", "a1", "files", "Setup.exe.vos-part")
	if st := stat(t, path); st.Mode&0o777 != 0o644 || int(st.Uid) != me {
		t.Fatalf("mode %o uid %d", st.Mode&0o777, st.Uid)
	}
	if st := stat(t, filepath.Join(root, "apps", "a1")); st.Mode&0o777 != 0o755 {
		t.Fatalf("dir mode %o", st.Mode&0o777)
	}

	// Reopening never truncates, and writes land at the offset given.
	f, err = OpenWriteAt(root, "apps/a1/files/Setup.exe.vos-part", 0o600, me, -1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte(" world"), 5); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("J"), 0); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if b, _ := os.ReadFile(path); string(b) != "Jello world" {
		t.Fatalf("content %q", b)
	}
	if st := stat(t, path); st.Mode&0o777 != 0o644 {
		t.Fatalf("existing file's mode changed: %o", st.Mode&0o777)
	}

	// The caller's own file when uid is -1.
	if f, err := OpenWriteAt(root, "apps/a1/files/Setup.exe.vos-part", 0o644, -1, -1); err != nil {
		t.Fatal(err)
	} else {
		f.Close()
	}
}

func TestOpenWriteAtRefuses(t *testing.T) {
	root := t.TempDir()
	me := os.Geteuid()
	mustWrite(t, filepath.Join(root, "files", "keep"), "")

	// A symlink, at the file or on the way, is never followed.
	victim := filepath.Join(t.TempDir(), "victim")
	mustWrite(t, victim, "secret")
	mustSymlink(t, victim, filepath.Join(root, "files", "link"))
	if _, err := OpenWriteAt(root, "files/link", 0o644, me, -1); err == nil {
		t.Fatal("opened through a symlink")
	}
	mustSymlink(t, filepath.Dir(victim), filepath.Join(root, "dirlink"))
	if _, err := OpenWriteAt(root, "dirlink/victim", 0o644, me, -1); err == nil {
		t.Fatal("opened through a symlinked directory")
	}
	if _, err := OpenWriteAt(root, "dirlink/new", 0o644, me, -1); err == nil {
		t.Fatal("created through a symlinked directory")
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(victim), "new")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("created beyond the link: %v", err)
	}

	// A hard link could carry the writes to a file elsewhere.
	if err := os.Link(victim, filepath.Join(root, "files", "hard")); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenWriteAt(root, "files/hard", 0o644, me, -1); err == nil {
		t.Fatal("opened a hard link")
	}
	if b, _ := os.ReadFile(victim); string(b) != "secret" {
		t.Fatalf("victim %q", b)
	}

	// A FIFO fails at once instead of hanging.
	if err := unix.Mkfifo(filepath.Join(root, "files", "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		f, err := OpenWriteAt(root, "files/fifo", 0o644, me, -1)
		if err == nil {
			f.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNotRegular) {
			t.Fatalf("fifo: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a FIFO hangs OpenWriteAt")
	}

	// A directory is not a file.
	if _, err := OpenWriteAt(root, "files", 0o644, me, -1); err == nil {
		t.Fatal("opened a directory")
	}

	// A file that is not uid's is not the upload.
	if !isRoot() {
		if _, err := OpenWriteAt(root, "files/keep", 0o644, me+1, -1); err == nil {
			t.Fatal("opened another owner's file")
		}
	} else {
		if err := os.Chown(filepath.Join(root, "files", "keep"), 4242, 4242); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenWriteAt(root, "files/keep", 0o644, 1000, 1000); err == nil {
			t.Fatal("opened another owner's file")
		}
	}

	for _, rel := range []string{"", ".", "../x", "/etc/passwd"} {
		if _, err := OpenWriteAt(root, rel, 0o644, me, -1); err == nil {
			t.Fatalf("opened %q", rel)
		}
	}
}

func TestOpenWriteAtNoMkdir(t *testing.T) {
	root := t.TempDir()
	me := os.Geteuid()
	_, err := OpenWriteAt(root, "VaporOS/apps/a1/files/x.vos-part", 0o644, me, -1, NoMkdir())
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing folder: %v", err)
	}
	if names, _ := os.ReadDir(root); len(names) != 0 {
		t.Fatalf("made %v", names)
	}
	if err := os.MkdirAll(filepath.Join(root, "VaporOS/apps/a1/files"), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := OpenWriteAt(root, "VaporOS/apps/a1/files/x.vos-part", 0o644, me, -1, NoMkdir())
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
}
