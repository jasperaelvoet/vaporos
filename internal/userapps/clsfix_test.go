package userapps

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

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

// A CLS DLL that takes its prefix from Init_MapFile_ and its helper,
// which names its mappings Global\…: the pair FitGirl's setups unpack with.
var (
	clsDLL    = clsBinary("IO_MapFile_", "Init_MapFile_", "Read_MapFile_", "Can't open read file mapping!")
	clsHelper = clsBinary("IO_MapFile_", `Global\`, "Read_MapFile_", "Write_MapFile_")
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

// The watcher writes nothing but unarc.dll: not the CLS helpers, their
// DLLs, the setup or anything else in the temp folders.
func TestClsFixLeavesCLSAlone(t *testing.T) {
	b := newClsBox(t)
	in := unarcBinary(t, unarcCtorA, unarcCtorB, unarcSum)
	files := map[string][]byte{
		"is-ABCDE.tmp/CLS-srep.dll":         clsDLL,
		"is-ABCDE.tmp/cls-srep_x64.exe":     clsHelper,
		"is-ABCDE.tmp/cls-srep_x86.exe":     clsHelper,
		"is-ABCDE.tmp/cls-lollypop.dll":     clsDLL,
		"is-ABCDE.tmp/cls-lollypop_x64.exe": clsHelper,
		"is-ABCDE.tmp/facompress.dll":       in, // the probe's bytes, another name
		"is-ABCDE.tmp/unarc.dll.bak":        in,
		"is-ABCDE.tmp/sub/unarc.dll":        in, // two folders deep
		"is-QWERT.tmp/setup.tmp":            in,
		"cls-top_x86.exe":                   clsHelper,
		"cls-top.dll":                       clsDLL,
	}
	paths := map[string]string{}
	for rel, data := range files {
		paths[rel] = b.write(rel, data)
	}
	u := b.write("is-ABCDE.tmp/unarc.dll", in)
	// %TEMP% itself and Wine's windows/temp are looked in too.
	top := b.write("unarc.dll", in)
	win := filepath.Join(b.root, "pfx/drive_c/windows/temp/is-Q.tmp/unarc.dll")
	hookMust(t, os.MkdirAll(filepath.Dir(win), 0o755))
	hookMust(t, os.WriteFile(win, in, 0o644))
	// A symlinked temp folder is not followed.
	other := filepath.Join(b.root, "other")
	hookMust(t, os.MkdirAll(other, 0o755))
	hookMust(t, os.WriteFile(filepath.Join(other, "unarc.dll"), in, 0o644))
	hookMust(t, os.Symlink(other, filepath.Join(b.temp, "is-LINK.tmp")))

	c := newClsFixer(b.fd)
	c.pass()
	c.pass()
	for rel, want := range files {
		if got := b.read(paths[rel]); !bytes.Equal(got, want) {
			t.Errorf("%s was changed", rel)
		}
	}
	if got := b.read(filepath.Join(other, "unarc.dll")); !bytes.Equal(got, in) {
		t.Error("patched through a symlinked folder")
	}
	for _, p := range []string{u, top, win} {
		if got := b.read(p); !bytes.Equal(got, unarcBinary(t, unarcCtorAFixed, unarcCtorBFixed, unarcSumFixed)) {
			t.Errorf("%s not patched", p)
		}
	}
	if log := b.log(); strings.Count(log, "\n") != 3 || !strings.Contains(log, "is-ABCDE.tmp/unarc.dll (memory probe, 3 places)") {
		t.Fatalf("log:\n%s", log)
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
	writeProcChild(t, dir, pid, 1, state, start)
}

func writeProcChild(t *testing.T, dir string, pid, ppid int, state string, start uint64) {
	t.Helper()
	p := filepath.Join(dir, fmt.Sprint(pid), "stat")
	hookMust(t, os.MkdirAll(filepath.Dir(p), 0o755))
	fields := []string{state, fmt.Sprint(ppid), "1", "1", "0", "-1", "4194560", "0", "0", "0", "0", "0", "0", "0", "0", "20", "0", "1", "0",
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
	x := b.write("is-1.tmp/unarc.dll", unarcBinary(t, unarcCtorA, unarcCtorB, unarcSum))
	fixed := unarcBinary(t, unarcCtorAFixed, unarcCtorBFixed, unarcSumFixed)
	done := make(chan error, 1)
	go func() { done <- clsFix(context.Background(), p, 77) }()
	deadline := time.Now().Add(5 * time.Second)
	for !bytes.Equal(b.read(x), fixed) {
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

// Steam's reaper waits for every process of the run, the watcher too: the
// watcher ends once it is the reaper's only child left, but not before
// the run's own processes were there.
func TestClsFixLeftAlone(t *testing.T) {
	b := newClsBox(t)
	dir := t.TempDir()
	old, poll, alone, self := procDir, clsPoll, clsAlone, clsSelf
	t.Cleanup(func() { procDir, clsPoll, clsAlone, clsSelf = old, poll, alone, self })
	procDir, clsPoll, clsAlone = dir, 5*time.Millisecond, 40*time.Millisecond
	clsSelf = func() int { return 500 }
	p := gamedrive.Place{Base: b.root, Rel: "", System: true}
	hookMust(t, os.WriteFile(filepath.Join(dir, "uptime"), nil, 0o644))
	writeProcStat(t, dir, 77, "S", 1000)
	writeProcChild(t, dir, 500, 77, "S", 1001)
	writeProcChild(t, dir, 9, 1, "S", 3) // someone else's

	done := make(chan error, 1)
	go func() { done <- clsFix(context.Background(), p, 77) }()
	running := func(why string) {
		t.Helper()
		select {
		case err := <-done:
			t.Fatalf("ended %s: %v", why, err)
		case <-time.After(150 * time.Millisecond):
		}
	}
	running("before the run's processes were there")
	writeProcChild(t, dir, 600, 77, "S", 1002)
	writeProcChild(t, dir, 601, 77, "S", 1003)
	running("while the run's processes run")
	hookMust(t, os.RemoveAll(filepath.Join(dir, "600")))
	running("with one of them left")
	writeProcChild(t, dir, 601, 77, "Z", 1003) // a zombie the reaper has yet to reap
	select {
	case err := <-done:
		hookMust(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher kept the reaper waiting")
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
