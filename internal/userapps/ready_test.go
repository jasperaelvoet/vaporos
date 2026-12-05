package userapps

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

func TestReadyList(t *testing.T) {
	ids, files := map[string]bool{}, map[string]bool{}
	for i := range readyList {
		r := &readyList[i]
		if err := r.check(); err != nil {
			t.Error(err)
		}
		if ids[r.ID] || files[strings.ToLower(r.File)] {
			t.Errorf("%s or its file %s is there twice", r.ID, r.File)
		}
		ids[r.ID], files[strings.ToLower(r.File)] = true, true
		if ReadyByID(r.ID) != r {
			t.Errorf("ReadyByID(%s)", r.ID)
		}
		if !strings.HasSuffix(r.URL, "/"+r.File) {
			t.Errorf("%s: the URL does not end in %s", r.ID, r.File)
		}
	}
	if len(readyList) == 0 || ReadyByID("nope") != nil || ReadyByID("") != nil {
		t.Error("the list")
	}
	for _, bad := range []Ready{
		{ID: "Bad Id", Name: "n", About: "a", File: "a.exe", URL: "https://x/a.exe", Size: 1, SHA256: strings.Repeat("0", 64)},
		{ID: "a", Name: "n", About: "a", File: "a.msi", URL: "https://x/a.msi", Size: 1, SHA256: strings.Repeat("0", 64)},
		{ID: "a", Name: "n", About: "a", File: "a.exe", URL: "http://x/a.exe", Size: 1, SHA256: strings.Repeat("0", 64)},
		{ID: "a", Name: "n", About: "a", File: "a.exe", URL: "https://x/a.exe", Size: 0, SHA256: strings.Repeat("0", 64)},
		{ID: "a", Name: "n", About: "a", File: "a.exe", URL: "https://x/a.exe", Size: 1, SHA256: "00"},
		{ID: "a", Name: "n", About: "a", File: "a&b.exe", URL: "https://x/a.exe", Size: 1, SHA256: strings.Repeat("0", 64)},
		{ID: "a", Name: "n", About: "a", File: "a.exe", URL: "https://x/a.exe", Size: 1, SHA256: strings.Repeat("0", 64), Args: []string{"/q & del"}},
	} {
		if bad.check() == nil {
			t.Errorf("%+v passes", bad)
		}
	}
}

// readyServer serves body as a vendor would, counting the ranges asked.
type readyServer struct {
	*httptest.Server
	body    atomic.Pointer[[]byte]
	ranges  atomic.Int32
	noRange atomic.Bool
	status  atomic.Int32
	stall   chan struct{}
}

func newReadyServer(t *testing.T, body []byte) (*readyServer, *Ready) {
	t.Helper()
	rs := &readyServer{}
	rs.body.Store(&body)
	rs.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if code := int(rs.status.Load()); code != 0 {
			http.Error(w, "no", code)
			return
		}
		if r.Header.Get("User-Agent") != "VaporOS" {
			t.Errorf("User-Agent %q", r.Header.Get("User-Agent"))
		}
		if r.Header.Get("Range") != "" {
			rs.ranges.Add(1)
			if rs.noRange.Load() {
				r.Header.Del("Range")
			}
		}
		if rs.stall != nil {
			w.Header().Set("Content-Length", "8")
			w.WriteHeader(200)
			w.Write([]byte("ab"))
			w.(http.Flusher).Flush()
			select {
			case <-rs.stall:
			case <-r.Context().Done():
			}
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(*rs.body.Load()))
	}))
	t.Cleanup(rs.Close)
	client, stall, every := fetchClient, fetchStall, fetchEvery
	t.Cleanup(func() { fetchClient, fetchStall, fetchEvery = client, stall, every })
	fetchClient = rs.Client
	fetchEvery = 0
	sum := sha256.Sum256(body)
	return rs, &Ready{ID: "test-runtime", Name: "Test Runtime", About: "For tests.", File: "runtime.exe",
		URL: rs.URL + "/dl/runtime.exe", Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:]), Args: []string{"/install", "/passive"}}
}

func TestFetchReady(t *testing.T) {
	body := bytes.Repeat([]byte("vendor installer "), 4096)
	rs, rd := newReadyServer(t, body)
	if err := rd.check(); err != nil {
		t.Fatal(err)
	}
	free := hookFree
	t.Cleanup(func() { hookFree = free })
	hookFree = func(string) (uint64, error) { return 1 << 40, nil }
	root := t.TempDir()
	p := gamedrive.Place{Base: root, System: true}
	rel := "added-1/runtime.exe"
	part := filepath.Join(root, "files", rel+partSuffix)
	hookMust(t, os.MkdirAll(filepath.Dir(part), 0o755))
	fetch := func() (string, error) {
		var progress bytes.Buffer
		err := fetchReady(context.Background(), p, rd, rel, &progress)
		return progress.String(), err
	}
	held := func() string {
		b, err := os.ReadFile(part)
		if err != nil {
			return "none"
		}
		return string(b)
	}

	// All of it, with its progress; the rename is vosd's.
	said, err := fetch()
	if err != nil || held() != string(body) || rs.ranges.Load() != 0 {
		t.Fatalf("fetch: %v, %d bytes, %d ranges", err, len(held()), rs.ranges.Load())
	}
	if !strings.Contains(said, `{"bytes":0,"total":69632}`) || !strings.HasSuffix(strings.TrimSpace(said), `{"bytes":69632,"total":69632}`) {
		t.Errorf("progress %q", said)
	}
	// A part that is all there is only checked.
	rs.status.Store(500)
	if _, err := fetch(); err != nil {
		t.Fatalf("a complete part: %v", err)
	}
	rs.status.Store(0)

	// It goes on from what the part holds.
	hookMust(t, os.WriteFile(part, body[:1000], 0o644))
	if _, err := fetch(); err != nil || held() != string(body) || rs.ranges.Load() != 1 {
		t.Fatalf("resumed: %v, %d ranges", err, rs.ranges.Load())
	}
	// A server that sends the whole file anyway starts it over.
	rs.noRange.Store(true)
	hookMust(t, os.WriteFile(part, append([]byte("junk"), body[4:1000]...), 0o644))
	if _, err := fetch(); err != nil || held() != string(body) {
		t.Fatalf("started over: %v", err)
	}
	rs.noRange.Store(false)
	// A part longer than the file starts over too.
	hookMust(t, os.WriteFile(part, append(slices.Clone(body), 'x'), 0o644))
	if _, err := fetch(); err != nil || held() != string(body) {
		t.Fatalf("too long: %v", err)
	}

	// What it kept is not the file: nothing of it stays.
	hookMust(t, os.WriteFile(part, append([]byte("JUNK"), body[4:1000]...), 0o644))
	if _, err := fetch(); jobCode(err, "") != CodeMismatch || held() != "none" {
		t.Fatalf("a part of another file: %v, holds %q", err, held())
	}
	// Another file there, of the same size or not.
	other := bytes.Repeat([]byte("another installer"), 4096)
	rs.body.Store(&other)
	if _, err := fetch(); jobCode(err, "") != CodeMismatch || held() != "none" {
		t.Fatalf("another file: %v, holds %d bytes", err, len(held()))
	}
	short := body[:100]
	rs.body.Store(&short)
	if _, err := fetch(); jobCode(err, "") != CodeMismatch || held() != "" {
		t.Fatalf("a shorter file: %v, holds %q", err, held())
	}
	hookMust(t, os.WriteFile(part, body[:1000], 0o644))
	if _, err := fetch(); jobCode(err, "") != CodeMismatch {
		t.Fatalf("a shorter file, resumed: %v", err)
	}
	rs.body.Store(&body)

	// The vendor says no; the drive is full; the download stalls.
	hookMust(t, os.WriteFile(part, body[:1000], 0o644))
	rs.status.Store(404)
	if _, err := fetch(); jobCode(err, "") != CodeFetchFailed || held() != string(body[:1000]) {
		t.Fatalf("404: %v", err)
	}
	rs.status.Store(0)
	hookFree = func(string) (uint64, error) { return uint64(Reserve(true)) + 10, nil }
	if _, err := fetch(); jobCode(err, "") != ErrNoSpace {
		t.Fatalf("no room: %v", err)
	}
	hookFree = func(string) (uint64, error) { return 1 << 40, nil }
	hookMust(t, os.Remove(part))
	fetchStall = 40 * time.Millisecond
	rs.stall = make(chan struct{})
	defer close(rs.stall)
	eight := &Ready{ID: "t", File: "runtime.exe", URL: rd.URL, Size: 8, SHA256: rd.SHA256}
	start := time.Now()
	if err := fetchReady(context.Background(), p, eight, rel, &bytes.Buffer{}); jobCode(err, "") != CodeFetchFailed || time.Since(start) > 5*time.Second {
		t.Fatalf("stalled: %v after %v", err, time.Since(start))
	}
	if held() != "ab" {
		t.Errorf("a stalled download kept %q", held())
	}

	// No folder is made: a drive that went leaves none.
	gone := gamedrive.Place{Base: t.TempDir(), System: true}
	if err := fetchReady(context.Background(), gone, rd, rel, &bytes.Buffer{}); err == nil {
		t.Fatal("fetched into a folder that is not there")
	}
	// A file vosd completed before is not fetched again.
	hookMust(t, os.WriteFile(strings.TrimSuffix(part, partSuffix), body, 0o644))
	rs.status.Store(500)
	if _, err := fetch(); err != nil {
		t.Fatalf("complete: %v", err)
	}
}

// useReady puts r in the list for the test.
func useReady(t *testing.T, r Ready) {
	t.Helper()
	old := readyList
	t.Cleanup(func() { readyList = old })
	readyList = append(slices.Clone(old), r)
}

func TestCLIFetch(t *testing.T) {
	body := []byte("MZ the runtime")
	_, rd := newReadyServer(t, body)
	useReady(t, *rd)
	free := hookFree
	t.Cleanup(func() { hookFree = free })
	hookFree = func(string) (uint64, error) { return 1 << 40, nil }
	b := newCLIBox(t)
	a := installerApp()
	root := b.add(a)
	if code, out, _ := b.run("fetch", "--files-root", root); code != 2 || out != "" {
		t.Fatalf("no setup being added: exit %d, %q", code, out)
	}
	a.Adding = &Adding{Files: []File{{"added-1/runtime.exe", int64(len(body))}}, Installer: "added-1/runtime.exe",
		Created: "2026-12-05T10:00:00Z", Ready: "gone-from-the-list"}
	cliMust(t, Save(config.AppsFile(), b.rec))
	if code, out, _ := b.run("fetch", "--files-root", root); code != 2 || out != "" {
		t.Fatalf("not in the list: exit %d, %q", code, out)
	}
	a.Adding.Ready = rd.ID
	cliMust(t, Save(config.AppsFile(), b.rec))
	// vosd makes the folder; without it nothing is written.
	if code, out, _ := b.run("fetch", "--files-root", root); code != 1 || !strings.Contains(out, `"refused":"`+CodeFetchFailed+`"`) {
		t.Fatalf("no folder: exit %d, %q", code, out)
	}
	cliMust(t, os.MkdirAll(filepath.Join(root, "files/added-1"), 0o755))
	code, out, errs := b.run("fetch", "--files-root", root)
	if code != 0 || out != "{}\n" || !strings.Contains(errs, `{"bytes":14,"total":14}`) {
		t.Fatalf("fetch: exit %d, %q, %q", code, out, errs)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "files/added-1/runtime.exe"+partSuffix)); string(got) != string(body) {
		t.Fatalf("the part holds %q", got)
	}
	a.Adding.Files[0].Size++
	cliMust(t, Save(config.AppsFile(), b.rec))
	rd2 := *rd
	rd2.Size++
	readyList[len(readyList)-1] = rd2
	if code, out, _ := b.run("fetch", "--files-root", root); code != 1 || !strings.Contains(out, `"refused":"`+CodeMismatch+`"`) {
		t.Fatalf("another size: exit %d, %q", code, out)
	}
}

// svcFetch makes the fetch job write body as the ready-made setup's part,
// or fail as the command would.
func (b *svcBox) svcFetch(body []byte, refused string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fetch = func(_ context.Context, args []string, progress func([]byte)) ([]byte, error) {
		progress([]byte(`{"bytes":3,"total":9}`))
		if refused != "" {
			return []byte(`{"refused":"` + refused + `"}` + "\n"), errors.New("exit status 1")
		}
		a := b.load().Find(heroesID)
		part := filepath.Join(args[2], "files", a.Adding.Files[0].Path+partSuffix)
		if err := os.WriteFile(part, body, 0o644); err != nil {
			return nil, err
		}
		return []byte("{}\n"), nil
	}
}

func TestAddReadySetup(t *testing.T) {
	b := newSvcBox(t)
	body := []byte("MZruntime")
	useReady(t, Ready{ID: "test-runtime", Name: "Test Runtime", About: "For tests.", File: "runtime.exe",
		URL: "https://vendor.example/runtime.exe", Size: int64(len(body)), SHA256: strings.Repeat("0", 64), Args: []string{"/install", "/passive"}})
	root := b.app(heroesID).Root()
	base := "/apps/" + heroesID + "/setup"

	d, err := b.s.Document()
	hookMust(t, err)
	last := d.Ready[len(d.Ready)-1]
	if len(d.Ready) != len(readyList) || last != (DocReady{ID: "test-runtime", Name: "Test Runtime", About: "For tests.", File: "runtime.exe", Size: 9}) {
		t.Fatalf("the document's list %+v", d.Ready)
	}
	b.want(b.do("POST", base, map[string]any{"ready": "nope"}), 400, nil)
	b.want(b.do("POST", base, map[string]any{"ready": "test-runtime", "files": []File{{"a.exe", 1}}}), 400, nil)
	b.want(b.do("POST", base, map[string]any{"ready": "test-runtime", "installer": "a.exe"}), 400, nil)
	b.want(b.do("POST", "/apps/"+folderID+"/setup", map[string]any{"ready": "test-runtime"}), 400, nil)
	b.reason(b.do("POST", base+"/fetch", map[string]any{}), 409, "no-setup")

	// The download fails: the setup stays, says why, and takes no bytes
	// from a browser.
	b.svcFetch(nil, CodeMismatch)
	var x DocApp
	b.want(b.do("POST", base, map[string]any{"ready": "test-runtime"}), 201, &x)
	if ad := x.Adding; ad == nil || ad.Ready != "test-runtime" || ad.Folder != "added-1" || ad.Installer != "added-1/runtime.exe" || ad.Bytes != 9 {
		t.Fatalf("adding %+v", x.Adding)
	}
	b.settle()
	x = b.docApp(heroesID)
	if x.Adding == nil || x.Adding.Error != CodeMismatch || x.Job != nil || x.Phase != PhasePlay {
		t.Fatalf("after a failed download %+v, job %+v", x.Adding, x.Job)
	}
	b.reason(b.do("PUT", base+"/files/0?offset=0", []byte("MZ")), 409, "no-setup")
	b.want(b.do("POST", base+"/finish", map[string]any{}), 200, &x)
	if x.Adding == nil || x.Phase != PhasePlay {
		t.Fatalf("finish added a ready-made setup: %+v", x)
	}
	// A restart forgets why, and a failed one is not started by a drive
	// that came back.
	b.s.resume()
	b.settle()
	if n := len(b.jobList()); n != 1 {
		t.Fatalf("%d jobs after resume of a failed download", n)
	}
	b.svcFetch(nil, "something-else")
	b.want(b.do("POST", base+"/fetch", map[string]any{}), 200, &x)
	if x.Adding == nil || x.Adding.Error != "" {
		t.Fatalf("trying again %+v", x.Adding)
	}
	b.settle()
	if x = b.docApp(heroesID); x.Adding.Error != CodeFetchFailed {
		t.Fatalf("a failure with no code VaporOS knows: %+v", x.Adding)
	}

	// It comes through: added like an uploaded one, with its arguments.
	b.svcFetch(body, "")
	b.want(b.do("POST", base+"/fetch", map[string]any{}), 200, nil)
	b.settle()
	x = b.docApp(heroesID)
	if x.Adding != nil || x.Phase != PhaseInstall || x.Installer != "added-1/runtime.exe" || x.Job != nil ||
		!slices.Equal(x.Installers, []string{"setup.exe", "added-1/runtime.exe"}) {
		t.Fatalf("added %+v", x)
	}
	a := b.load().Find(heroesID)
	if a.Ready["added-1/runtime.exe"] != "test-runtime" || len(a.Added) != 1 || !slices.Equal(readyArgs(a), []string{"/install", "/passive"}) {
		t.Fatalf("recorded %+v", a)
	}
	if got := hookRead(t, filepath.Join(root, "files/added-1/runtime.exe")); got != string(body) {
		t.Fatalf("the installer holds %q", got)
	}
	jobs := b.jobList()
	if last := jobs[len(jobs)-1]; !slices.Equal(last, []string{"fetch", "--files-root", a.FilesRoot()}) {
		t.Fatalf("the job %q", last)
	}
	b.reason(b.do("POST", base+"/fetch", map[string]any{}), 409, "no-setup")
	// The app's own installer takes no arguments.
	a.Installer = "setup.exe"
	if readyArgs(a) != nil {
		t.Error("arguments for the app's own installer")
	}
}

// A download that runs is stopped by Cancel setup and by a removal, and
// one a restart cut short goes on at the next start.
func TestReadySetupStopAndResume(t *testing.T) {
	b := newSvcBox(t)
	body := []byte("MZruntime")
	useReady(t, Ready{ID: "test-runtime", Name: "Test Runtime", About: "For tests.", File: "runtime.exe",
		URL: "https://vendor.example/runtime.exe", Size: int64(len(body)), SHA256: strings.Repeat("0", 64)})
	root := b.app(heroesID).Root()
	base := "/apps/" + heroesID + "/setup"
	started := make(chan struct{}, 4)
	hang := func(ctx context.Context, args []string, progress func([]byte)) ([]byte, error) {
		hookWrite(t, filepath.Join(args[2], "files/added-1/runtime.exe"+partSuffix), "MZr")
		progress([]byte(`{"bytes":3,"total":9}`))
		started <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	b.mu.Lock()
	b.fetch = hang
	b.mu.Unlock()
	b.want(b.do("POST", base, map[string]any{"ready": "test-runtime"}), 201, nil)
	<-started
	x := b.docApp(heroesID)
	if x.Job == nil || x.Job.Kind != "fetch" || *x.Job.Bytes != 3 || x.Adding.Received != 3 || x.Adding.Error != "" {
		t.Fatalf("downloading: job %+v, adding %+v", x.Job, x.Adding)
	}
	if busy, why := b.s.Busy(); !busy || why != "setting up an app" {
		t.Errorf("Busy() = %v %q", busy, why)
	}
	b.reason(b.do("POST", base+"/fetch", map[string]any{}), 409, "busy")
	b.want(b.do("DELETE", base, nil), 200, &x)
	if x.Adding != nil {
		t.Fatalf("cancelled %+v", x.Adding)
	}
	b.settle()
	if _, err := os.Stat(filepath.Join(root, "files/added-1")); !os.IsNotExist(err) {
		t.Fatalf("the cancelled download's folder: %v", err)
	}

	// vosd stops during a download: nothing is said, and the next start
	// goes on with it.
	b.want(b.do("POST", base, map[string]any{"ready": "test-runtime"}), 201, nil)
	<-started
	b.s.cancel()
	b.settle()
	if x = b.docApp(heroesID); x.Adding == nil || x.Adding.Error != "" || x.Adding.Received != 3 {
		t.Fatalf("after vosd's stop %+v", x.Adding)
	}
	b.forget()
	b.s.base, b.s.cancel = context.WithCancel(context.Background())
	b.svcFetch(body, "")
	b.s.repair()
	b.s.resume()
	b.settle()
	if x = b.docApp(heroesID); x.Adding != nil || x.Phase != PhaseInstall || x.Installer != "added-1/runtime.exe" {
		t.Fatalf("after the restart %+v", x)
	}

	// A removal stops the download of the next one.
	b.installed(heroesID)
	b.s.watchInstalls()
	b.settle()
	b.mu.Lock()
	b.fetch = hang
	b.mu.Unlock()
	b.want(b.do("POST", base, map[string]any{"ready": "test-runtime"}), 201, &x)
	if x.Adding == nil || x.Adding.Folder != "added-2" {
		t.Fatalf("the second %+v", x.Adding)
	}
	<-started
	b.want(b.do("DELETE", "/apps/"+heroesID, nil), 200, nil)
	b.settle()
	if b.load().Find(heroesID) != nil {
		t.Fatal("the app stayed")
	}
}

// A list that lost the setup being added drops it at the next start.
func TestReadySetupGoneFromList(t *testing.T) {
	b := newSvcBox(t)
	a := b.app(heroesID)
	a.Adding = &Adding{Files: []File{{"added-1/old.exe", 5}}, Installer: "added-1/old.exe", Created: Timestamp(time.Now()), Ready: "old-runtime"}
	b.save()
	hookWrite(t, filepath.Join(a.Root(), "files/added-1/old.exe"+partSuffix), "MZ")
	b.s.resume()
	b.settle()
	if x := b.load().Find(heroesID); x.Adding != nil {
		t.Fatalf("still adding %+v", x.Adding)
	}
	if _, err := os.Stat(filepath.Join(a.Root(), "files/added-1")); !os.IsNotExist(err) {
		t.Fatalf("its folder: %v", err)
	}
	if len(b.jobList()) != 0 {
		t.Fatalf("jobs %q", b.jobList())
	}
}

func TestLaunchReadySetup(t *testing.T) {
	b := newHookBox(t)
	useReady(t, Ready{ID: "test-runtime", Name: "Test Runtime", About: "For tests.", File: "runtime.exe",
		URL: "https://vendor.example/runtime.exe", Size: 2, SHA256: strings.Repeat("0", 64), Args: []string{"/install", "/passive", "/norestart"}})
	a := b.app(setupID)
	a.Added = []File{{"added-1/runtime.exe", 2}, {"added-2/other.exe", 2}}
	a.Installers = append(a.Installers, "added-1/runtime.exe", "added-2/other.exe")
	a.Installer = "added-1/runtime.exe"
	a.Ready = map[string]string{"added-1/runtime.exe": "test-runtime"}
	b.save()
	root := a.Root()
	hookWrite(t, filepath.Join(root, "files/added-1/runtime.exe"), "MZ")
	hookWrite(t, filepath.Join(root, "files/added-2/other.exe"), "MZ")
	hookFree = func(string) (uint64, error) { return 1 << 40, nil }
	l, err := b.start(setupID, true)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(l.Argv); n < 4 || !slices.Equal(l.Argv[n-4:], []string{hookDos(root) + `\files\added-1\runtime.exe`, "/install", "/passive", "/norestart"}) {
		t.Fatalf("runs %q", l.Argv)
	}
	// One uploaded by hand, and one whose setup left the list, run as they are.
	hookMust(t, os.Remove(filepath.Join(root, InstallingRel)))
	a.Installer = "added-2/other.exe"
	b.save()
	if l, err = b.start(setupID, true); err != nil || l.Argv[len(l.Argv)-1] != hookDos(root)+`\files\added-2\other.exe` {
		t.Fatalf("an uploaded setup runs %q, %v", l.Argv, err)
	}
	hookMust(t, os.Remove(filepath.Join(root, InstallingRel)))
	a.Installer, a.Ready = "added-1/runtime.exe", map[string]string{"added-1/runtime.exe": "left-the-list"}
	b.save()
	if l, err = b.start(setupID, true); err != nil || l.Argv[len(l.Argv)-1] != hookDos(root)+`\files\added-1\runtime.exe` {
		t.Fatalf("one that left the list runs %q, %v", l.Argv, err)
	}
}

func TestCheckReady(t *testing.T) {
	base := func() *App {
		return &App{ID: heroesID, Key: heroesID, Name: "G", Kind: KindWindows, Source: SourceInstaller,
			Disk: gamedrive.SystemDisk, FilesDisk: gamedrive.SystemDisk, Files: []File{{"setup.exe", 2}}, Installer: "setup.exe",
			Installers: []string{"setup.exe", "added-1/r.exe"}, Added: []File{{"added-1/r.exe", 2}, {"added-1/notes.txt", 2}},
			State: StateReady, Phase: PhasePlay, Checked: CheckedUnchecked,
			Damaged: []string{}, Args: []string{}, Candidates: []Candidate{}, Created: "2026-12-03T10:00:00Z"}
	}
	a := base()
	a.Ready = map[string]string{"added-1/r.exe": "dotnet-desktop-8"}
	a.Adding = &Adding{Files: []File{{"added-2/x.exe", 1}}, Installer: "added-2/x.exe", Created: "2026-12-04T10:00:00Z", Ready: "left-the-list"}
	if err := a.Validate(); err != nil {
		t.Fatal(err)
	}
	c := a.Clone()
	c.Ready["added-1/r.exe"] = "changed"
	if a.Ready["added-1/r.exe"] != "dotnet-desktop-8" {
		t.Error("Clone shares the map")
	}
	for name, change := range map[string]func(*App){
		"not an added file":   func(a *App) { a.Ready = map[string]string{"setup.exe": "x"} },
		"not an installer":    func(a *App) { a.Ready = map[string]string{"added-1/notes.txt": "x"} },
		"a bad id":            func(a *App) { a.Ready = map[string]string{"added-1/r.exe": "Bad Id"} },
		"adding: a bad id":    func(a *App) { a.Adding.Ready = "../x" },
		"adding: two files":   func(a *App) { a.Adding.Files = append(a.Adding.Files, File{"added-2/y.bin", 1}) },
		"adding: a long id":   func(a *App) { a.Adding.Ready = strings.Repeat("a", 41) },
		"a long id, recorded": func(a *App) { a.Ready = map[string]string{"added-1/r.exe": strings.Repeat("a", 41)} },
	} {
		x := a.Clone()
		change(x)
		if x.Validate() == nil {
			t.Errorf("%s passes", name)
		}
	}
}
