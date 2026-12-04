package userapps

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

func TestClsOffsets(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []int64
	}{
		{"", nil},
		{"\x00Global\\\x00", []int64{1}},
		{"Global\\\x00", nil},                    // nothing before it
		{"\x00Global\\", nil},                    // nothing after it
		{"\x00Global\\Read_MapFile_%s\x00", nil}, // part of a longer string
		{"\x00Local\\Global\\\x00", nil},
		{"\x00GLOBAL\\\x00", nil}, // the bytes, not the word
		{"\x00Global/\x00", nil},
		{"MZ\x00\x00Global\\\x00Read_MapFile_\x00", []int64{4}},
		{"\x00Global\\\x00Global\\\x00", []int64{1, 9}}, // one NUL between both
		{"\x00Global\\\x00\x00Global\\\x00", []int64{1, 10}},
		{"\x00G\x00lobal\\\x00", nil},
	} {
		if got := clsOffsets([]byte(c.in)); !slices.Equal(got, c.want) {
			t.Errorf("%q: %v, want %v", c.in, got, c.want)
		}
	}
}

// A synthetic PE: what matters is where the strings are.
func clsBinary(strs ...string) []byte {
	var b bytes.Buffer
	b.WriteString("MZ\x90\x00")
	b.Write(make([]byte, 60))
	for _, s := range strs {
		b.WriteByte(0)
		b.WriteString(s)
		b.WriteByte(0)
		b.Write(bytes.Repeat([]byte{0xCC}, 7))
	}
	return b.Bytes()
}

// The DLL inside the setup, without Global\, and its helpers, with it.
var (
	clsDLL    = clsBinary("Read_MapFile_%s", "CLS-srep%02d", "Can't open read file mapping!")
	clsDLLGl  = clsBinary(`Global\`, "Read_MapFile_%s")
	clsHelper = clsBinary("Read_MapFile_%s", `Global\`, "CLS-srep%02d", `Global\`)
	// The same helper as the patch leaves it: only the two G's are NUL.
	clsHelperFixed = bytes.ReplaceAll(clsHelper, []byte("\x00Global\\\x00"), []byte("\x00\x00lobal\\\x00"))
	clsLonger      = clsBinary(`Global\Read_MapFile_%s`, "x")
)

type clsBox struct {
	t    *testing.T
	root string
	temp string
	fd   int
}

func newClsBox(t *testing.T) *clsBox {
	t.Helper()
	settle, now := clsSettle, clsNow
	t.Cleanup(func() { clsSettle, clsNow = settle, now })
	clsSettle = 0
	root := t.TempDir()
	b := &clsBox{t: t, root: root, temp: filepath.Join(root, "pfx/drive_c/users/steamuser/AppData/Local/Temp")}
	hookMust(t, os.MkdirAll(b.temp, 0o755))
	hookMust(t, os.MkdirAll(filepath.Join(root, ".vaporos"), 0o755))
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	hookMust(t, err)
	t.Cleanup(func() { unix.Close(fd) })
	b.fd = fd
	return b
}

func (b *clsBox) write(rel string, data []byte) string {
	p := filepath.Join(b.temp, rel)
	hookMust(b.t, os.MkdirAll(filepath.Dir(p), 0o755))
	hookMust(b.t, os.WriteFile(p, data, 0o644))
	return p
}

func (b *clsBox) read(p string) []byte {
	got, err := os.ReadFile(p)
	hookMust(b.t, err)
	return got
}

func (b *clsBox) log() string {
	got, _ := os.ReadFile(filepath.Join(b.root, installLogRel))
	return string(got)
}

func TestClsFixPass(t *testing.T) {
	b := newClsBox(t)
	// Mismatched: the DLL has no Global\, the helpers do (case aside).
	dll := b.write("is-ABCDE.tmp/CLS-srep.dll", clsDLL)
	x64 := b.write("is-ABCDE.tmp/cls-srep_x64.exe", clsHelper)
	x86 := b.write("is-ABCDE.tmp/CLS-SREP_X86.EXE", clsHelper)
	// Consistent: both have it.
	m2 := b.write("is-ABCDE.tmp/cls-magic2.dll", clsDLLGl)
	m2x := b.write("is-ABCDE.tmp/cls-magic2_x64.exe", clsHelper)
	// A helper whose Global\ is part of a longer string.
	ldll := b.write("is-ABCDE.tmp/cls-lolly.dll", clsDLL)
	lx := b.write("is-ABCDE.tmp/cls-lolly_x64.exe", clsLonger)
	// A helper with no DLL beside it.
	lone := b.write("is-ABCDE.tmp/cls-zstd_x64.exe", clsHelper)
	// Directly in %TEMP% too, and in Wine's windows/temp.
	top := b.write("cls-top_x86.exe", clsHelper)
	b.write("cls-top.dll", clsDLL)
	win := filepath.Join(b.root, "pfx/drive_c/windows/temp/is-Q.tmp")
	hookMust(t, os.MkdirAll(win, 0o755))
	hookMust(t, os.WriteFile(filepath.Join(win, "cls-w.dll"), clsDLL, 0o644))
	hookMust(t, os.WriteFile(filepath.Join(win, "cls-w_x64.exe"), clsHelper, 0o644))
	// Two folders deep is out of reach.
	deep := b.write("is-ABCDE.tmp/sub/cls-deep_x64.exe", clsHelper)
	b.write("is-ABCDE.tmp/sub/cls-deep.dll", clsDLL)

	c := newClsFixer(b.fd)
	c.pass()
	for _, p := range []string{x64, x86, top, filepath.Join(win, "cls-w_x64.exe")} {
		if got := b.read(p); !bytes.Equal(got, clsHelperFixed) {
			t.Errorf("%s not patched:\n%q", p, got)
		}
	}
	for p, want := range map[string][]byte{dll: clsDLL, m2: clsDLLGl, m2x: clsHelper, ldll: clsDLL, lx: clsLonger, lone: clsHelper, deep: clsHelper} {
		if got := b.read(p); !bytes.Equal(got, want) {
			t.Errorf("%s was changed", p)
		}
	}
	log := b.log()
	if n := strings.Count(log, "cls-fix: patched "); n != 4 ||
		!strings.Contains(log, "patched pfx/drive_c/users/steamuser/AppData/Local/Temp/is-ABCDE.tmp/cls-srep_x64.exe (2 Global\\ strings)\n") {
		t.Fatalf("log:\n%s", log)
	}

	// Again: nothing left to patch, nothing written, nothing logged.
	fi, _ := os.Stat(x64)
	c.pass()
	newClsFixer(b.fd).pass() // a watcher that starts over finds them done too
	if again, _ := os.Stat(x64); !again.ModTime().Equal(fi.ModTime()) || b.log() != log {
		t.Fatalf("a second pass wrote: %s", b.log())
	}
	if got := b.read(x64); !bytes.Equal(got, clsHelperFixed) {
		t.Fatal("a second pass changed the helper")
	}
}

func TestClsFixLeavesAlone(t *testing.T) {
	b := newClsBox(t)
	outside := filepath.Join(b.root, "outside.exe")
	hookMust(t, os.WriteFile(outside, clsHelper, 0o644))
	dllOut := filepath.Join(b.root, "outside.dll")
	hookMust(t, os.WriteFile(dllOut, clsDLL, 0o644))
	// A symlinked helper, a helper beside a symlinked DLL, and helpers
	// and DLLs past their size caps (sparse).
	b.write("is-1.tmp/cls-a.dll", clsDLL)
	hookMust(t, os.Symlink(outside, filepath.Join(b.temp, "is-1.tmp/cls-a_x64.exe")))
	bx := b.write("is-2.tmp/cls-b_x64.exe", clsHelper)
	hookMust(t, os.Symlink(dllOut, filepath.Join(b.temp, "is-2.tmp/cls-b.dll")))
	b.write("is-3.tmp/cls-c.dll", clsDLL)
	big := b.write("is-3.tmp/cls-c_x64.exe", clsHelper)
	hookMust(t, os.Truncate(big, maxClsHelper+1))
	bigDLL := b.write("is-4.tmp/cls-d.dll", clsDLL)
	hookMust(t, os.Truncate(bigDLL, maxClsDLL+1))
	dx := b.write("is-4.tmp/cls-d_x64.exe", clsHelper)
	// A symlinked temp folder.
	other := filepath.Join(b.root, "other")
	hookMust(t, os.MkdirAll(other, 0o755))
	hookMust(t, os.WriteFile(filepath.Join(other, "cls-e.dll"), clsDLL, 0o644))
	hookMust(t, os.WriteFile(filepath.Join(other, "cls-e_x64.exe"), clsHelper, 0o644))
	hookMust(t, os.Symlink(other, filepath.Join(b.temp, "is-5.tmp")))
	bigBefore := b.read(big)

	newClsFixer(b.fd).pass()
	for p, want := range map[string][]byte{outside: clsHelper, bx: clsHelper, dx: clsHelper,
		filepath.Join(other, "cls-e_x64.exe"): clsHelper, big: bigBefore} {
		if got := b.read(p); !bytes.Equal(got, want) {
			t.Errorf("%s was changed", p)
		}
	}
	if log := b.log(); log != "" {
		t.Errorf("log:\n%s", log)
	}
}

// Files still being written wait for clsSettle.
func TestClsFixSettle(t *testing.T) {
	b := newClsBox(t)
	clsSettle = time.Hour
	b.write("is-1.tmp/cls-a.dll", clsDLL)
	x := b.write("is-1.tmp/cls-a_x64.exe", clsHelper)
	c := newClsFixer(b.fd)
	c.pass()
	if got := b.read(x); !bytes.Equal(got, clsHelper) {
		t.Fatal("patched a file still being written")
	}
	clsNow = func() time.Time { return time.Now().Add(2 * time.Hour) }
	c.pass()
	if got := b.read(x); !bytes.Equal(got, clsHelperFixed) {
		t.Fatal("not patched once settled")
	}
}

func TestInstallLogCap(t *testing.T) {
	b := newClsBox(t)
	l := &installLog{rootfd: b.fd}
	long := strings.Repeat("x", 1000)
	for range 100 {
		l.line("%s", long)
	}
	if n := len(b.log()); n > maxInstallLog || n < maxInstallLog-1100 || !l.full {
		t.Fatalf("log of %d bytes, full %v", n, l.full)
	}
	// A symlink in its place is never followed.
	hookMust(t, os.Remove(filepath.Join(b.root, installLogRel)))
	target := filepath.Join(b.root, "target")
	hookMust(t, os.WriteFile(target, nil, 0o644))
	hookMust(t, os.Symlink(target, filepath.Join(b.root, installLogRel)))
	(&installLog{rootfd: b.fd}).line("hello")
	if got, _ := os.ReadFile(target); len(got) != 0 {
		t.Fatalf("wrote through a symlink: %q", got)
	}
}

func writeProcStat(t *testing.T, dir string, pid int, state string, start uint64) {
	t.Helper()
	p := filepath.Join(dir, fmt.Sprint(pid), "stat")
	hookMust(t, os.MkdirAll(filepath.Dir(p), 0o755))
	fields := []string{state, "1", "1", "1", "0", "-1", "4194560", "0", "0", "0", "0", "0", "0", "0", "0", "20", "0", "1", "0",
		fmt.Sprint(start), "1000", "100"}
	hookMust(t, os.WriteFile(p, []byte(fmt.Sprintf("%d (wine (x) %s) %s\n", pid, ") ", strings.Join(fields, " "))), 0o644))
}

func TestProcStart(t *testing.T) {
	dir := t.TempDir()
	old := procDir
	t.Cleanup(func() { procDir = old })
	procDir = dir
	writeProcStat(t, dir, 42, "S", 123456)
	if s, ok := procStart(42); !ok || s != 123456 {
		t.Fatalf("procStart = %d %v", s, ok)
	}
	writeProcStat(t, dir, 43, "Z", 9)
	if _, ok := procStart(43); ok {
		t.Fatal("a zombie runs")
	}
	if _, ok := procStart(44); ok {
		t.Fatal("a missing pid runs")
	}
	if _, err := os.Stat("/proc/self/stat"); err == nil {
		procDir = "/proc"
		if _, ok := procStart(os.Getpid()); !ok {
			t.Fatal("this process does not run")
		}
	}
}

// The watcher patches while its pid runs, and ends once it is gone or
// was reused.
func TestClsFixWatch(t *testing.T) {
	b := newClsBox(t)
	dir := t.TempDir()
	old, poll := procDir, clsPoll
	t.Cleanup(func() { procDir, clsPoll = old, poll })
	procDir, clsPoll = dir, 10*time.Millisecond
	p := gamedrive.Place{Base: b.root, Rel: "", System: true}

	if err := clsFix(context.Background(), p, 77); err != nil {
		t.Fatalf("no such pid: %v", err)
	}

	writeProcStat(t, dir, 77, "S", 1000)
	b.write("is-1.tmp/cls-a.dll", clsDLL)
	x := b.write("is-1.tmp/cls-a_x64.exe", clsHelper)
	done := make(chan error, 1)
	go func() { done <- clsFix(context.Background(), p, 77) }()
	deadline := time.Now().Add(5 * time.Second)
	for !bytes.Equal(b.read(x), clsHelperFixed) {
		if time.Now().After(deadline) {
			t.Fatal("the watcher did not patch")
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case err := <-done:
		t.Fatalf("ended while its pid runs: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	writeProcStat(t, dir, 77, "S", 2000) // another process with the pid
	select {
	case err := <-done:
		hookMust(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher outlived its pid")
	}

	writeProcStat(t, dir, 78, "S", 5)
	go func() { done <- clsFix(context.Background(), p, 78) }()
	time.Sleep(30 * time.Millisecond)
	hookMust(t, os.RemoveAll(filepath.Join(dir, "78")))
	select {
	case err := <-done:
		hookMust(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher outlived its pid")
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() { done <- clsFix(ctx, p, 77) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher ignored SIGTERM")
	}
}

// The hook starts the watcher with its own pid, in /, with LC_ALL only,
// and does not wait for it.
func TestStartClsFix(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	script := filepath.Join(dir, "vos")
	hookMust(t, os.WriteFile(script, []byte("#!/bin/sh\n"+
		"{ printf '%s\\n' \"$*\"; pwd; printf '%s|%s\\n' \"$LC_ALL\" \"$HOME\"; } > "+out+".tmp && mv "+out+".tmp "+out+"\n"), 0o755))
	old := clsFixExe
	t.Cleanup(func() { clsFixExe = old })
	clsFixExe = script
	t.Setenv("HOME", "/somewhere")
	hookMust(t, startClsFix("/var/home/vapor/.local/share/vaporos/apps/ab2cd3ef4gh"))
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, err := os.ReadFile(out)
		if err == nil {
			want := fmt.Sprintf("apps cls-fix --root /var/home/vapor/.local/share/vaporos/apps/ab2cd3ef4gh --watch %d\n/\nC.UTF-8|\n", os.Getpid())
			if string(got) != want {
				t.Fatalf("the watcher got\n%q\nwant\n%q", got, want)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the watcher never ran")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// With the real /proc (Linux): the watcher ends once the process it
// watches has ended and been reaped.
func TestClsFixWatchRealProcess(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	b := newClsBox(t)
	poll := clsPoll
	t.Cleanup(func() { clsPoll = poll })
	clsPoll = 10 * time.Millisecond
	cmd := exec.Command("sleep", "30")
	hookMust(t, cmd.Start())
	done := make(chan error, 1)
	go func() {
		done <- clsFix(context.Background(), gamedrive.Place{Base: b.root, System: true}, cmd.Process.Pid)
	}()
	select {
	case err := <-done:
		t.Fatalf("ended while its pid runs: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	hookMust(t, cmd.Process.Kill())
	_ = cmd.Wait()
	select {
	case err := <-done:
		hookMust(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher outlived its pid")
	}
}
