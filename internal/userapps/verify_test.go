package userapps

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

func md5hex(s string) string {
	h := md5.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

func TestParseList(t *testing.T) {
	sum := md5hex("x")
	text := "\xef\xbb\xbf; FitGirl\r\n" +
		"# comment\r\n" +
		"\r\n" +
		sum + " *..\\fg-01.bin\r\n" +
		sum + "  ../Data/Sub\\x.dat  \r\n" +
		sum + " *setup.exe\n" +
		sum + " *..\\..\\outside.bin\n" + // above files/
		sum + " *C:\\abs.bin\n" +
		sum + " */abs.bin\n" +
		sum + " ..\\one-space.bin\n" +
		"zz" + sum[2:] + " *bad-hex.bin\n" +
		sum + " *\n" +
		sum + " *..\n" + // files/ itself
		sum + " *a/./b//c.bin\n"
	got := parseList([]byte(text), []string{"MD5"})
	var paths []string
	for _, l := range got {
		if hex.EncodeToString(l.sum[:]) != sum {
			t.Errorf("%v: sum %x", l.parts, l.sum)
		}
		paths = append(paths, strings.Join(l.parts, "/"))
	}
	want := []string{"fg-01.bin", "Data/Sub/x.dat", "MD5/setup.exe", "MD5/a/b/c.bin"}
	if !slices.Equal(paths, want) {
		t.Fatalf("paths %q, want %q", paths, want)
	}
}

// verifyBox is an installer's files/ as a FitGirl repack lays it out.
func verifyBox(t *testing.T) (gamedrive.Place, string) {
	t.Helper()
	root := t.TempDir()
	files := filepath.Join(root, "files")
	for name, body := range map[string]string{
		"setup.exe":                "MZ setup",
		"fg-01.bin":                "part one",
		"fg-02.bin":                "part two, damaged",
		"Fg-Optional-English.bin":  "english",
		"MD5/QuickSFV.exe":         "MZ",
		"Data/Movies.bin":          "movies",
		"Verify BIN files.bat":     "@echo off",
		".hidden/MD5/ignored.md5":  md5hex("nothing") + " *nothing.bin\n",
		"a/b/c/too-deep.md5":       md5hex("x") + " *x.bin\n",
		"Data/Movies.bin.vos-part": "",
	} {
		hookWrite(t, filepath.Join(files, name), body)
	}
	list := "; generated\r\n" +
		md5hex("MZ setup") + " *..\\setup.exe\r\n" +
		md5hex("part one") + " *..\\FG-01.BIN\r\n" + // case aside
		md5hex("part two") + " *..\\fg-02.bin\r\n" +
		md5hex("english") + " *..\\fg-optional-english.bin\r\n" +
		md5hex("russian") + " *..\\fg-optional-russian.bin\r\n" + // left out
		md5hex("movies") + " *..\\Data\\Movies.bin\r\n" +
		md5hex("movies") + " *..\\data\\movies.bin\r\n" + // the same file again
		md5hex("evil") + " *..\\..\\..\\etc\\passwd\r\n"
	hookWrite(t, filepath.Join(files, "MD5/fitgirl-bins.md5"), list)
	return gamedrive.Place{Base: root, System: true}, files
}

func TestVerifyFiles(t *testing.T) {
	p, files := verifyBox(t)
	// A symlink to a file outside, listed: never followed.
	outside := filepath.Join(t.TempDir(), "outside.bin")
	hookWrite(t, outside, "outside")
	hookMust(t, os.Symlink(outside, filepath.Join(files, "link.bin")))
	hookWrite(t, filepath.Join(files, "more.md5"), md5hex("outside")+" *link.bin\n")

	var lines strings.Builder
	res, err := verifyFiles(context.Background(), p, &lines)
	hookMust(t, err)
	if res.Checked != CheckedDamaged || !slices.Equal(res.Damaged, []string{"fg-02.bin"}) || res.Files != 5 {
		t.Fatalf("result %+v", res)
	}
	wantBytes := int64(len("MZ setup") + len("part one") + len("part two, damaged") + len("english") + len("movies"))
	if res.Bytes != wantBytes {
		t.Fatalf("bytes %d, want %d", res.Bytes, wantBytes)
	}
	last := lines.String()
	last = strings.TrimSpace(last[strings.LastIndex(strings.TrimSpace(last), "\n")+1:])
	if last != fmt.Sprintf(`{"bytes":%d,"total":%d}`, wantBytes, wantBytes) {
		t.Fatalf("progress %q", lines.String())
	}

	hookWrite(t, filepath.Join(files, "fg-02.bin"), "part two")
	res, err = verifyFiles(context.Background(), p, &lines)
	hookMust(t, err)
	if res.Checked != CheckedOK || len(res.Damaged) != 0 {
		t.Fatalf("after the fix %+v", res)
	}

	// Without lists, or with none of their files there: unchecked.
	hookMust(t, os.RemoveAll(filepath.Join(files, "MD5")))
	hookMust(t, os.Remove(filepath.Join(files, "more.md5")))
	res, err = verifyFiles(context.Background(), p, &lines)
	hookMust(t, err)
	if res.Checked != CheckedUnchecked || res.Damaged == nil {
		t.Fatalf("no list %+v", res)
	}
	hookWrite(t, filepath.Join(files, "list.md5"), md5hex("x")+" *missing.bin\n")
	if res, _ = verifyFiles(context.Background(), p, &lines); res.Checked != CheckedUnchecked {
		t.Fatalf("nothing listed there %+v", res)
	}

	// A check cut short refuses.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	hookWrite(t, filepath.Join(files, "list.md5"), md5hex("x")+" *fg-01.bin\n")
	if _, err := verifyFiles(ctx, p, &lines); jobCode(err, "") != CodeVerifyFailed {
		t.Fatalf("cut short: %v", err)
	}
}

func TestVerifyDamagedCap(t *testing.T) {
	root := t.TempDir()
	files := filepath.Join(root, "files")
	var list strings.Builder
	for i := range 60 {
		name := fmt.Sprintf("p%02d.bin", i)
		hookWrite(t, filepath.Join(files, name), "x")
		fmt.Fprintf(&list, "%s *%s\n", md5hex("y"), name)
	}
	hookWrite(t, filepath.Join(files, "all.md5"), list.String())
	res, err := verifyFiles(context.Background(), gamedrive.Place{Base: root, System: true}, &strings.Builder{})
	hookMust(t, err)
	if res.Checked != CheckedDamaged || len(res.Damaged) != MaxDamaged || res.Damaged[0] != "p00.bin" || res.Files != 60 {
		t.Fatalf("result %d damaged of %d", len(res.Damaged), res.Files)
	}
}

func TestHasChecksums(t *testing.T) {
	for _, c := range []struct {
		files []File
		want  bool
	}{
		{[]File{{"setup.exe", 1}}, false},
		{[]File{{"setup.exe", 1}, {"MD5/fitgirl-bins.md5", 100}}, true},
		{[]File{{"Repack/MD5/FITGIRL-BINS.MD5", 100}}, true},
		{[]File{{"a/b/c/x.md5", 100}}, false},
		{[]File{{"x.md5", maxListBytes + 1}}, false},
	} {
		if got := HasChecksums(c.files); got != c.want {
			t.Errorf("%v: %v", c.files, got)
		}
	}
}

func TestCleanDamaged(t *testing.T) {
	got := CleanDamaged([]string{"fg-01.bin", "../x", "fg-01.bin", "/abs", "a/.b", "ok/two.bin"})
	if !slices.Equal(got, []string{"fg-01.bin", "ok/two.bin"}) {
		t.Fatalf("cleaned %q", got)
	}
	var long []string
	for i := range 80 {
		long = append(long, fmt.Sprintf("%s/%d.bin", strings.Repeat("d", 200), i))
	}
	got = CleanDamaged(long)
	if b, _ := json.Marshal(got); len(got) == 0 || len(got) > MaxDamaged || len(b) > MaxDamagedBytes {
		t.Fatalf("%d paths, %d bytes", len(got), len(b))
	}
}

func TestVerifyLimit(t *testing.T) {
	for _, c := range []struct {
		size int64
		want time.Duration
	}{
		{0, 2 * time.Hour},
		{1, 2*time.Hour + time.Minute},
		{60e9, 3 * time.Hour},
		{1 << 40, 20*time.Hour + 20*time.Minute},
		{2 << 40, 24 * time.Hour},
	} {
		if got := verifyLimit(c.size); got != c.want {
			t.Errorf("verifyLimit(%d) = %v, want %v", c.size, got, c.want)
		}
	}
}

// svcVerify answers vos apps verify with out, or blocks until its
// context ends when out is "".
func (b *svcBox) svcVerify(out string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.verify = func(ctx context.Context, args []string, progress func([]byte)) ([]byte, error) {
		if out == "" {
			progress([]byte(`{"bytes":5,"total":10}`))
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if strings.Contains(out, "refused") {
			return []byte(out), errors.New("exit status 1")
		}
		return []byte(out), nil
	}
}

// fitgirl adds and uploads an installer with an MD5 list, and finishes it.
func (b *svcBox) fitgirl() DocApp {
	b.t.Helper()
	var x DocApp
	files := []File{{"setup.exe", 2}, {"fg-01.bin", 2}, {"MD5/fitgirl-bins.md5", 2}}
	b.want(b.do("POST", "/apps", map[string]any{"name": "Repack", "source": "installer", "disk": "/var", "files": files}), 201, &x)
	if x.Checked != CheckedNone || len(x.Damaged) != 0 {
		b.t.Fatalf("added %+v", x)
	}
	for i := range files {
		b.want(b.do("PUT", fmt.Sprintf("/apps/%s/files/%d?offset=0", x.ID, i), []byte("MZ")), 200, nil)
	}
	b.want(b.do("POST", "/apps/"+x.ID+"/finish", map[string]any{}), 200, &x)
	return x
}

func TestVerifyAfterFinish(t *testing.T) {
	b := newSvcBox(t)
	b.svcVerify(`{"checked":"damaged","damaged":["fg-01.bin","../evil"],"files":2,"bytes":4}`)
	x := b.fitgirl()
	// The answer may come before or after the check (it runs at once).
	if x.State != StateReady || x.Phase != PhaseInstall || x.Checked == CheckedUnchecked {
		t.Fatalf("finished %+v", x)
	}
	b.settle()
	jobs := b.jobList()
	a := b.load().Find(x.ID)
	if len(jobs) != 1 || !slices.Equal(jobs[0], []string{"verify", "--files-root", a.FilesRoot()}) {
		t.Fatalf("jobs %q", jobs)
	}
	if a.Checked != CheckedDamaged || !slices.Equal(a.Damaged, []string{"fg-01.bin"}) {
		t.Fatalf("recorded %+v", a)
	}
	if d := b.docApp(x.ID); d.Checked != CheckedDamaged || !slices.Equal(d.Damaged, []string{"fg-01.bin"}) || d.Job != nil {
		t.Fatalf("document %+v", d)
	}
	// The hook refuses its install run.
	if _, err := b.start(a.Key, true); refusalOf(err) != CodeDamaged {
		t.Fatalf("hook: %v", err)
	}

	// Check files again: ok now.
	b.svcVerify(`{"checked":"ok","damaged":[],"files":2,"bytes":4}`)
	var d DocApp
	b.want(b.do("POST", "/apps/"+x.ID+"/verify", nil), 200, &d)
	if (d.Checked != CheckedNone && d.Checked != CheckedOK) || len(d.Damaged) != 0 {
		t.Fatalf("check again answered %+v", d)
	}
	b.settle()
	if a := b.load().Find(x.ID); a.Checked != CheckedOK || len(a.Damaged) != 0 {
		t.Fatalf("after the check again %+v", a)
	}

	// A check that fails is unchecked; one the files' drive cut short
	// records nothing.
	b.svcVerify(`{"refused":"verify-failed"}`)
	b.want(b.do("POST", "/apps/"+x.ID+"/verify", nil), 200, nil)
	b.settle()
	if a := b.load().Find(x.ID); a.Checked != CheckedUnchecked {
		t.Fatalf("failed check %+v", a)
	}
	b.svcVerify(`{"refused":"drive-not-connected"}`)
	b.want(b.do("POST", "/apps/"+x.ID+"/verify", nil), 200, nil)
	b.settle()
	if a := b.load().Find(x.ID); a.Checked != CheckedNone {
		t.Fatalf("cut short %+v", a)
	}
	b.svcVerify(`{"checked":"something"}`)
	b.s.resume()
	b.settle()
	if a := b.load().Find(x.ID); a.Checked != CheckedUnchecked {
		t.Fatalf("resumed with an answer it cannot take %+v", a)
	}
}

// An installer without a list is unchecked at once.
func TestVerifyNoList(t *testing.T) {
	b := newSvcBox(t)
	var x DocApp
	b.want(b.do("POST", "/apps", map[string]any{"name": "Plain", "source": "installer", "disk": "/var",
		"files": []File{{"setup.exe", 2}}}), 201, &x)
	b.want(b.do("PUT", "/apps/"+x.ID+"/files/0?offset=0", []byte("MZ")), 200, nil)
	b.want(b.do("POST", "/apps/"+x.ID+"/finish", map[string]any{}), 200, &x)
	b.settle()
	if x.Checked != CheckedUnchecked || x.Job != nil || len(b.jobList()) != 0 {
		t.Fatalf("finished %+v, jobs %q", x, b.jobList())
	}
	// Check again, still no list: the answer says unchecked, with no job
	// and no command.
	var y DocApp
	b.want(b.do("POST", "/apps/"+x.ID+"/verify", nil), 200, &y)
	if y.Checked != CheckedUnchecked || y.Job != nil || len(y.Damaged) != 0 {
		t.Fatalf("answered %+v", y)
	}
	b.settle()
	if a := b.load().Find(x.ID); a.Checked != CheckedUnchecked || len(b.jobList()) != 0 {
		t.Fatalf("again %+v, jobs %q", a, b.jobList())
	}
}

func TestVerifyRefusals(t *testing.T) {
	b := newSvcBox(t)
	b.want(b.do("POST", "/apps/anope2nope2/verify", nil), 404, nil)
	var e map[string]string
	b.want(b.do("POST", "/apps/"+folderID+"/verify", nil), 400, &e)
	if e["error"] != "Portable Game has no installer to check" {
		t.Fatalf("portable: %v", e)
	}
	var x DocApp
	b.want(b.do("POST", "/apps", map[string]any{"name": "Up", "source": "installer", "disk": "/var",
		"files": []File{{"setup.exe", 2}}}), 201, &x)
	b.reason(b.do("POST", "/apps/"+x.ID+"/verify", nil), 409, "not-ready")

	b.mu.Lock()
	b.running = []uint64{uint64(AppID(setupID))}
	b.mu.Unlock()
	b.reason(b.do("POST", "/apps/"+setupID+"/verify", nil), 409, "running")
	b.mu.Lock()
	b.running = nil
	b.mu.Unlock()

	b.mount(false)
	b.reason(b.do("POST", "/apps/"+msiID+"/verify", nil), 409, "drive-not-connected")
	b.mount(true)

	// Busy while a check runs, and busy is all it says.
	a := b.app(setupID)
	a.Files = append(a.Files, File{"MD5/list.md5", 2})
	b.save()
	hookWrite(t, filepath.Join(a.Root(), "files/MD5/list.md5"), "MZ")
	b.svcVerify("")
	b.want(b.do("POST", "/apps/"+setupID+"/verify", nil), 200, nil)
	b.reason(b.do("POST", "/apps/"+setupID+"/verify", nil), 409, "busy")
	b.reason(b.do("PUT", "/apps/"+setupID, map[string]any{"name": "Renamed"}), 409, "busy")
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		d := b.docApp(setupID)
		if d.Job == nil || d.Job.Kind != "verify" {
			t.Fatalf("document %+v", d.Job)
		}
		if d.Job.Total != nil && *d.Job.Total == 10 && *d.Job.Bytes == 5 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no progress in %+v", d.Job)
		}
	}
	if busy, why := b.s.Busy(); !busy || why != "setting up an app" {
		t.Fatalf("Busy() = %v %q", busy, why)
	}
	// The hook refuses while it runs.
	if _, err := b.start(setupID, true); refusalOf(err) != CodeVerifying {
		t.Fatalf("hook: %v", err)
	}
	// Removing the app stops the check.
	b.want(b.do("DELETE", "/apps/"+setupID, nil), 200, nil)
	b.settle()
	if b.load().Find(setupID) != nil {
		t.Fatal("still there")
	}
}

// A removal waits for the check it stopped at most removeWait.
func TestRemoveStuckVerify(t *testing.T) {
	b := newSvcBox(t)
	old := removeWait
	t.Cleanup(func() { removeWait = old })
	removeWait = 20 * time.Millisecond
	release := make(chan struct{})
	b.mu.Lock()
	b.verify = func(ctx context.Context, _ []string, _ func([]byte)) ([]byte, error) {
		<-release // ignores its context
		return nil, ctx.Err()
	}
	b.mu.Unlock()
	a := b.app(setupID)
	a.Files = append(a.Files, File{"MD5/list.md5", 2})
	b.save()
	hookWrite(t, filepath.Join(a.Root(), "files/MD5/list.md5"), "MZ")
	b.want(b.do("POST", "/apps/"+setupID+"/verify", nil), 200, nil)
	b.reason(b.do("DELETE", "/apps/"+setupID, nil), 409, "busy")
	close(release)
	b.settle()
	b.want(b.do("DELETE", "/apps/"+setupID, nil), 200, nil)
}

// At start, an installing app in phase install never checked is: one
// recorded before checks existed, or one whose check vosd's stop cut
// short.
func TestVerifyResume(t *testing.T) {
	b := newSvcBox(t)
	a := b.app(setupID) // no list: unchecked without the command
	a.Checked = CheckedNone
	m := b.app(msiID) // a list: the command runs
	m.Checked, m.Files = CheckedNone, append(m.Files, File{"list.md5", 2})
	hookWrite(t, filepath.Join(m.Root(), "files/list.md5"), "MZ")
	h := b.app(heroesID) // phase play: not due
	h.Checked = CheckedNone
	b.save()
	b.svcVerify(`{"checked":"ok","damaged":[],"files":1,"bytes":2}`)
	b.s.resume()
	b.settle()
	r := b.load()
	if r.Find(setupID).Checked != CheckedUnchecked || r.Find(msiID).Checked != CheckedOK || r.Find(heroesID).Checked != CheckedNone {
		t.Fatalf("after resume %+v %+v %+v", r.Find(setupID), r.Find(msiID), r.Find(heroesID))
	}
	if jobs := b.jobList(); len(jobs) != 1 || jobs[0][0] != "verify" || jobs[0][2] != m.FilesRoot() {
		t.Fatalf("jobs %q", jobs)
	}
}

// An installer's archive is checked once unpacked.
func TestVerifyAfterUnpack(t *testing.T) {
	b, x := installerArchiveBox(t, `{"bytes":7,"installers":["setup/setup.exe"]}`)
	a := b.load().Find(x.ID)
	if a.State != StateReady || a.Checked != CheckedUnchecked {
		t.Fatalf("unpacked %+v", a) // the box's verify answers nothing it takes
	}
	var kinds []string
	for _, j := range b.jobList() {
		kinds = append(kinds, j[0])
	}
	if !slices.Equal(kinds, []string{"unpack", "verify"}) {
		t.Fatalf("jobs %q", b.jobList())
	}
}

// Running the installer again on an app whose files were never checked
// (one added before checks) checks them first.
func TestVerifyOnInstallAgain(t *testing.T) {
	b := newSvcBox(t)
	h := b.app(heroesID)
	h.Checked, h.Files = CheckedNone, append(h.Files, File{"list.md5", 2})
	hookWrite(t, filepath.Join(h.Root(), "files/list.md5"), "MZ")
	b.save()
	b.svcVerify(`{"checked":"ok","damaged":[],"files":1,"bytes":2}`)
	b.want(b.do("PUT", "/apps/"+heroesID, map[string]any{"phase": "install"}), 200, nil)
	b.settle()
	if a := b.load().Find(heroesID); a.Phase != PhaseInstall || a.Checked != CheckedOK {
		t.Fatalf("after install again %+v", a)
	}
	// Checked before: no new check.
	b.want(b.do("PUT", "/apps/"+heroesID, map[string]any{"phase": "play"}), 200, nil)
	b.want(b.do("PUT", "/apps/"+heroesID, map[string]any{"phase": "install"}), 200, nil)
	b.settle()
	if n := len(b.jobList()); n != 1 {
		t.Fatalf("jobs %q", b.jobList())
	}
}
