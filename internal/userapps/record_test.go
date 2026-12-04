package userapps

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const testUUID = "a1b2c3d4-e5f6-4789-8abc-def012345678"

// contractRecord is the example in docs/CONTRACTS.md "Apps", with the
// elisions filled in.
const contractRecord = `{"schema":1,
 "retired":["apps/aq3x7kd2mwp"],
 "leftovers":[{"disk":"/var/mnt/SATA1TB","uuid":"` + testUUID + `","id":"ab2cd3ef4gh"}],
 "apps":[{"id":"aq3x7kd2mwp","key":"aq3x7kd2mwp-1","name":"Heroes of Might and Magic 3","kind":"windows",
          "source":"installer","disk":"/var/mnt/SATA1TB","uuid":"` + testUUID + `",
          "files_disk":"/var/mnt/SATA1TB","files_uuid":"` + testUUID + `",
          "files":[{"path":"setup_heroes_3_(12345).exe","size":1234567},{"path":"setup_heroes_3_(12345)-1.bin","size":987654321}],
          "installer":"setup_heroes_3_(12345).exe","installers":["setup_heroes_3_(12345).exe"],"checked":"unchecked","damaged":[],"state":"ready","error":"","phase":"play",
          "target":"pfx/drive_c/GOG Games/HoMM 3 Complete/HEROES3.exe","workdir":"pfx/drive_c/GOG Games/HoMM 3 Complete","args":[],
          "candidates":[{"target":"pfx/drive_c/GOG Games/HoMM 3 Complete/HEROES3.exe","workdir":"pfx/drive_c/GOG Games/HoMM 3 Complete","args":[],"label":"Heroes of Might and Magic 3","from":"start-menu"}],
          "used":1987654321,"files_used":0,"created":"2026-12-03T10:00:00Z","scanned_at":"2026-12-03T10:40:00Z","installed_at":"2026-12-03T10:40:00Z"}]}`

func portable() *App {
	return &App{
		ID: "az7tq2rkxva", Key: "az7tq2rkxva", Name: "Portable", Kind: KindWindows, Source: SourceArchive,
		Disk: "/var", FilesDisk: "/var", Files: []File{{"game.zip", 100}}, State: StateReceiving, Phase: PhasePlay,
		Created: "2026-12-03T11:00:00Z",
	}
}

func TestDecodeContractExample(t *testing.T) {
	r, err := Decode([]byte(contractRecord))
	if err != nil {
		t.Fatal(err)
	}
	a := r.ByKey("aq3x7kd2mwp-1")
	if a == nil || r.Find("aq3x7kd2mwp") != a || a.Name != "Heroes of Might and Magic 3" {
		t.Fatalf("app not found: %+v", r.Apps)
	}
	if !r.IsRetired("aq3x7kd2mwp") || r.IsRetired(a.Key) {
		t.Error("retired keys read wrong")
	}
	b, err := Encode(r)
	if err != nil {
		t.Fatal(err)
	}
	again, err := Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r, again) {
		t.Errorf("round trip changed the record:\n%+v\n%+v", r, again)
	}
}

func TestEncodeNeverNull(t *testing.T) {
	r := &Record{Apps: []*App{portable()}}
	b, err := Encode(r)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte("null")) {
		t.Errorf("null in %s", b)
	}
	for _, field := range []string{`"retired":[]`, `"leftovers":[]`, `"args":[]`, `"candidates":[]`, `"error":""`, `"uuid":""`} {
		if !bytes.Contains(b, []byte(field)) {
			t.Errorf("%s missing from %s", field, b)
		}
	}
	if !bytes.HasSuffix(b, []byte("}\n")) {
		t.Error("no final newline")
	}
}

func TestDecodeRefuses(t *testing.T) {
	mut := func(f func(s string) string) string { return f(contractRecord) }
	repl := func(old, new string) string {
		if !strings.Contains(contractRecord, old) {
			t.Fatalf("%q not in the example", old)
		}
		return strings.Replace(contractRecord, old, new, 1)
	}
	cases := map[string]string{
		"empty":            "",
		"not json":         "{",
		"trailing":         contractRecord + "{}",
		"schema 2":         repl(`"schema":1`, `"schema":2`),
		"unknown field":    repl(`"schema":1,`, `"schema":1,"armed":null,`),
		"unknown app key":  repl(`"kind":"windows",`, `"kind":"windows","extra":1,`),
		"kind linux":       repl(`"kind":"windows"`, `"kind":"linux"`),
		"bad id":           repl(`"id":"aq3x7kd2mwp"`, `"id":"Aq3x7kd2mwp"`),
		"key of another":   repl(`"key":"aq3x7kd2mwp-1"`, `"key":"ab2cd3ef4gh"`),
		"retired key":      repl(`"key":"aq3x7kd2mwp-1"`, `"key":"aq3x7kd2mwp"`),
		"bad retired":      repl(`"apps/aq3x7kd2mwp"`, `"ext/aq3x7kd2mwp"`),
		"leftover is app":  repl(`"id":"ab2cd3ef4gh"`, `"id":"aq3x7kd2mwp"`),
		"leftover no uuid": repl(`"uuid":"`+testUUID+`","id"`, `"uuid":"","id"`),
		"bad name":         repl(`"name":"Heroes of Might and Magic 3"`, `"name":" padded"`),
		"source":           repl(`"source":"installer"`, `"source":"url"`),
		"disk spelling": repl(`"disk":"/var/mnt/SATA1TB","uuid":"`+testUUID+`",
          "files_disk"`, `"disk":"/mnt/SATA1TB","uuid":"`+testUUID+`",
          "files_disk"`),
		"disk unknown": repl(`"disk":"/var/mnt/SATA1TB","uuid":"`+testUUID+`",
          "files_disk"`, `"disk":"/home","uuid":"`+testUUID+`",
          "files_disk"`),
		"disk unsafe": repl(`"disk":"/var/mnt/SATA1TB","uuid":"`+testUUID+`",
          "files_disk"`, `"disk":"/var/mnt/SATA 1TB","uuid":"`+testUUID+`",
          "files_disk"`),
		"uuid missing": repl(`"uuid":"`+testUUID+`",
          "files_disk"`, `"uuid":"",
          "files_disk"`),
		"files_disk missing":  repl(`"files_disk":"/var/mnt/SATA1TB",`, `"files_disk":"",`),
		"files_disk spelling": repl(`"files_disk":"/var/mnt/SATA1TB",`, `"files_disk":"/mnt/SATA1TB",`),
		"files_uuid other":    repl(`"files_uuid":"`+testUUID+`"`, `"files_uuid":"b1b2c3d4-e5f6-4789-8abc-def012345678"`),
		"files_used unsplit":  repl(`"files_used":0`, `"files_used":5`),
		"installers empty":    repl(`"installers":["setup_heroes_3_(12345).exe"]`, `"installers":[]`),
		"installer unlisted":  repl(`"installers":["setup_heroes_3_(12345).exe"]`, `"installers":["setup_heroes_3_(12345)-2.exe"]`),
		"no-installer error":  repl(`"error":""`, `"error":"no-installer"`),
		"udf-disc error":      repl(`"error":""`, `"error":"udf-disc"`),
		"source zip":          repl(`"source":"installer"`, `"source":"zip"`),
		"state":               repl(`"state":"ready"`, `"state":"armed"`),
		"unpacking exe":       repl(`"state":"ready"`, `"state":"unpacking"`),
		"error":               repl(`"error":""`, `"error":"oops"`),
		"phase":               repl(`"phase":"play"`, `"phase":"installing"`),
		"target windows":      repl(`"target":"pfx/drive_c/GOG Games/HoMM 3 Complete/HEROES3.exe","workdir"`, `"target":"pfx/drive_c/windows/x.exe","workdir"`),
		"workdir abs":         repl(`"workdir":"pfx/drive_c/GOG Games/HoMM 3 Complete","args"`, `"workdir":"/tmp","args"`),
		"args quote": repl(`"args":[],
          "candidates"`, `"args":["a\"b"],
          "candidates"`),
		"candidate from":  repl(`"from":"start-menu"`, `"from":"registry"`),
		"candidate label": repl(`"label":"Heroes of Might and Magic 3"`, `"label":""`),
		"used":            repl(`"used":1987654321`, `"used":-1`),
		"created":         repl(`"created":"2026-12-03T10:00:00Z"`, `"created":"yesterday"`),
		"scanned_at":      repl(`"scanned_at":"2026-12-03T10:40:00Z"`, `"scanned_at":"2026-12-03"`),
		"installer":       repl(`"installer":"setup_heroes_3_(12345).exe"`, `"installer":"setup_heroes_3_(12345)-1.bin"`),
		"null app":        repl(`"apps":[{`, `"apps":[null,{`),
		"two of one":      mut(func(s string) string { i := strings.Index(s, `{"id":"aq3`); return s[:len(s)-2] + "," + s[i:] }),
	}
	for name, in := range cases {
		if _, err := Decode([]byte(in)); err == nil {
			t.Errorf("%s: Decode took it", name)
		}
	}
	if _, err := Decode(bytes.Repeat([]byte(" "), MaxRecord+1)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("Decode of more than 1 MiB = %v", err)
	}
}

func TestAppRules(t *testing.T) {
	a := portable()
	if err := a.Validate(); err != nil {
		t.Fatal(err)
	}
	a.Phase = PhaseInstall
	if err := a.Validate(); err == nil {
		t.Error("a portable app in phase install passed")
	}
	a = portable()
	a.UUID = testUUID
	if err := a.Validate(); err == nil {
		t.Error("the system drive with a uuid passed")
	}
	a = portable()
	a.Source, a.Files = SourceExe, []File{{"g.exe", 1}}
	a.State = StateFailed
	if err := a.Validate(); err == nil {
		t.Error("a failed exe passed")
	}
}

func TestRetireAndRemove(t *testing.T) {
	r, err := Decode([]byte(contractRecord))
	if err != nil {
		t.Fatal(err)
	}
	r.Apps = append(r.Apps, portable())
	if !r.Remove("aq3x7kd2mwp") || r.Remove("aq3x7kd2mwp") {
		t.Fatal("Remove")
	}
	if !r.IsRetired("aq3x7kd2mwp-1") || len(r.Apps) != 1 {
		t.Errorf("after Remove: %+v", r)
	}
	if l := r.Leftovers[len(r.Leftovers)-1]; l != (Leftover{Disk: "/var/mnt/SATA1TB", UUID: testUUID, ID: "aq3x7kd2mwp"}) {
		t.Errorf("leftover %+v", l)
	}
	if _, err := Encode(r); err != nil {
		t.Fatal(err)
	}

	r = &Record{}
	for i := range MaxRetired + 10 {
		r.Retire("aaaaaaaaaaa-" + itoa(i%999+1))
		r.Retire("bbbbbbbbbbb-" + itoa(i%999+1))
		r.Retire("ccccccccccc-" + itoa(i%999+1))
	}
	if len(r.Retired) != 2997 {
		t.Errorf("retired holds %d, want each key once", len(r.Retired))
	}
	for i := range 2000 {
		r.Retire(itoaKey(i))
	}
	if len(r.Retired) != MaxRetired || r.Retired[len(r.Retired)-1] != ShortcutRef(itoaKey(1999)) {
		t.Errorf("retired holds %d, last %q", len(r.Retired), r.Retired[len(r.Retired)-1])
	}
	r.AddLeftover(Leftover{Disk: "/var", ID: "aaaaaaaaaaa"})
	r.AddLeftover(Leftover{Disk: "/var", ID: "aaaaaaaaaaa"})
	if len(r.Leftovers) != 1 {
		t.Errorf("a leftover twice: %d", len(r.Leftovers))
	}
	leftID := func(i int) string {
		const alphabet = "abcdefghijklmnopqrstuvwxyz234567"
		return "a" + strings.Repeat("b", 8) + string(alphabet[i/32%32]) + string(alphabet[i%32])
	}
	for i := range MaxLeftovers + 5 {
		r.AddLeftover(Leftover{Disk: "/var", ID: leftID(i)})
	}
	if len(r.Leftovers) != MaxLeftovers || r.Leftovers[len(r.Leftovers)-1].ID != leftID(MaxLeftovers+4) {
		t.Errorf("leftovers %d", len(r.Leftovers))
	}
}

// itoaKey is a distinct valid key per i.
func itoaKey(i int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz234567"
	id := []byte("adddddddddd")
	for j := 1; j < 11 && i > 0; j++ {
		id[j] = alphabet[i%32]
		i /= 32
	}
	return string(id)
}

func TestClone(t *testing.T) {
	r, err := Decode([]byte(contractRecord))
	if err != nil {
		t.Fatal(err)
	}
	c := r.Clone()
	c.Apps[0].Candidates[0].Args = append(c.Apps[0].Candidates[0].Args, "x")
	c.Apps[0].Files[0].Size = 1
	c.Retired[0] = "apps/x"
	if !reflect.DeepEqual(r, mustDecode(t, contractRecord)) {
		t.Error("Clone shares memory with the record")
	}
}

func mustDecode(t *testing.T, s string) *Record {
	t.Helper()
	r, err := Decode([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestLoadSave(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "apps.json")
	r, err := Load(p)
	if err != nil || len(r.Apps) != 0 || r.Schema != Schema {
		t.Fatalf("missing file: %+v, %v", r, err)
	}
	r = mustDecode(t, contractRecord)
	if err := Save(p, r); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v, %v", fi.Mode(), err)
	}
	got, err := Load(p)
	if err != nil || !reflect.DeepEqual(got, r) {
		t.Fatalf("Load after Save: %v", err)
	}

	bad := r.Clone()
	bad.Apps[0].Name = ""
	if err := Save(p, bad); err == nil {
		t.Error("Save wrote an invalid record")
	}
	if got, err := Load(p); err != nil || got.Apps[0].Name == "" {
		t.Error("a refused Save changed the file")
	}

	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(p, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(link); err == nil {
		t.Error("Load followed a symlink")
	}
	if _, err := Load(dir); err == nil {
		t.Error("Load read a directory")
	}
	big := filepath.Join(dir, "big.json")
	if err := os.WriteFile(big, bytes.Repeat([]byte(" "), MaxRecord+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(big); !errors.Is(err, ErrTooLarge) {
		t.Errorf("Load of a large file = %v", err)
	}
}

func TestEncodeTooLarge(t *testing.T) {
	r := &Record{}
	for i := range 40 {
		a := portable()
		a.ID = itoaKey(i + 1)
		a.Key = a.ID
		a.Source = SourceFolder
		a.Files = nil
		for j := range MaxFiles {
			a.Files = append(a.Files, File{Path: "dir/" + itoa(j) + ".exe", Size: 1})
		}
		r.Apps = append(r.Apps, a)
	}
	if _, err := Encode(r); !errors.Is(err, ErrTooLarge) {
		t.Errorf("Encode = %v, want ErrTooLarge", err)
	}
}

// FuzzDecode checks that Decode never panics and that what it takes
// encodes and reads back the same.
func FuzzDecode(f *testing.F) {
	f.Add([]byte(contractRecord))
	f.Add([]byte(`{"schema":1,"retired":[],"leftovers":[],"apps":[]}`))
	f.Add([]byte(`{"schema":1,"apps":null}`))
	f.Add([]byte(`{"schema":1,"apps":[{"id":"aaaaaaaaaaa"}]}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		r, err := Decode(b)
		if err != nil {
			return
		}
		out, err := Encode(r.Clone())
		if err != nil {
			t.Fatalf("Decode took what Encode refuses: %v", err)
		}
		again, err := Decode(out)
		if err != nil {
			t.Fatalf("Encode wrote what Decode refuses: %v\n%s", err, out)
		}
		if !reflect.DeepEqual(r, again) {
			t.Fatalf("round trip changed the record")
		}
		for _, a := range r.Apps {
			if root := a.Root(); root == "" || !strings.HasSuffix(root, "/"+a.ID) {
				t.Fatalf("app %q has root %q", a.ID, root)
			}
		}
	})
}

// sourceApp is a valid app of each source on the system drive, in state.
func sourceApp(source, state string) *App {
	a := &App{ID: "az7tq2rkxva", Key: "az7tq2rkxva", Name: "App", Kind: KindWindows, Source: source,
		Disk: "/var", FilesDisk: "/var", State: state, Phase: PhasePlay, Created: "2026-12-03T11:00:00Z"}
	switch source {
	case SourceInstaller:
		a.Files = []File{{"setup.exe", 1}, {"setup-1.bin", 1}}
		a.Installer, a.Installers = "setup.exe", []string{"setup.exe"}
	case SourceExe:
		a.Files = []File{{"g.exe", 1}}
	case SourceArchive, SourceInstallerArchive:
		a.Files = []File{{"g.7z", 1}}
		if source == SourceInstallerArchive && state == StateReady {
			a.Installer, a.Installers = "setup/setup.exe", []string{"setup/setup.exe", "setup/MD5/QuickSFV.EXE"}
		}
	case SourceFolder:
		a.Files = []File{{"G/g.exe", 1}}
	}
	return a
}

// Every source × state × phase × error: what the record takes.
func TestAppRulesMatrix(t *testing.T) {
	sources := []string{SourceInstaller, SourceExe, SourceArchive, SourceInstallerArchive, SourceFolder}
	states := []string{StateReceiving, StateUnpacking, StateReady, StateFailed}
	errs := []string{"", ErrBadArchive, ErrNoSpace, ErrUnpackFailed, ErrNothingFound, ErrScanFailed, ErrNoInstaller, ErrUDFDisc, ErrMultiPart}
	for _, src := range sources {
		installs := src == SourceInstaller || src == SourceInstallerArchive
		unpacks := src == SourceArchive || src == SourceInstallerArchive
		for _, state := range states {
			for _, phase := range []string{PhaseInstall, PhasePlay} {
				for _, e := range errs {
					a := sourceApp(src, state)
					a.Phase, a.Error = phase, e
					want := true
					switch {
					case (state == StateUnpacking || state == StateFailed) && !unpacks:
						want = false
					case phase == PhaseInstall && !installs:
						want = false
					case (e == ErrBadArchive || e == ErrUDFDisc || e == ErrMultiPart || e == ErrUnpackFailed) && !unpacks:
						want = false
					case e == ErrNoInstaller && (src != SourceInstallerArchive || state != StateFailed):
						want = false
					}
					if got := a.Validate() == nil; got != want {
						t.Errorf("%s %s %s %q: valid %v, want %v (%v)", src, state, phase, e, got, want, a.Validate())
					}
				}
			}
		}
	}
	if Installs(SourceArchive) || !Installs(SourceInstallerArchive) || !Unpacks(SourceInstallerArchive) || Unpacks(SourceFolder) {
		t.Error("the source predicates")
	}
}

func TestAppSplit(t *testing.T) {
	game := "/var/mnt/SATA1TB"
	split := func(src string) *App {
		a := sourceApp(src, StateReady)
		a.FilesDisk, a.FilesUUID = game, testUUID
		return a
	}
	for _, src := range []string{SourceInstaller, SourceInstallerArchive} {
		a := split(src)
		if err := a.Validate(); err != nil || !a.Split() {
			t.Errorf("%s split: %v", src, err)
		}
		a.FilesUsed = 5
		if err := a.Validate(); err != nil {
			t.Errorf("%s files_used: %v", src, err)
		}
	}
	for _, src := range []string{SourceExe, SourceArchive, SourceFolder} {
		if err := split(src).Validate(); err == nil {
			t.Errorf("a split %s passed", src)
		}
	}
	for name, f := range map[string]func(a *App){
		"files_uuid missing":   func(a *App) { a.FilesUUID = "" },
		"files_disk unknown":   func(a *App) { a.FilesDisk = "/home" },
		"files_disk spelling":  func(a *App) { a.FilesDisk = "/mnt/SATA1TB" },
		"files_disk empty":     func(a *App) { a.FilesDisk, a.FilesUUID = "", "" },
		"same disk other uuid": func(a *App) { a.Disk, a.UUID = game, "b1b2c3d4-e5f6-4789-8abc-def012345678" },
		"negative files_used":  func(a *App) { a.FilesUsed = -1 },
	} {
		a := split(SourceInstaller)
		f(a)
		if err := a.Validate(); err == nil {
			t.Errorf("%s passed", name)
		}
	}
	a := sourceApp(SourceInstaller, StateReady)
	a.FilesUsed = 1
	if err := a.Validate(); err == nil {
		t.Error("files_used on one drive passed")
	}

	r := &Record{Schema: Schema, Apps: []*App{split(SourceInstaller)}}
	if !r.Remove("az7tq2rkxva") || len(r.Leftovers) != 2 ||
		r.Leftovers[0] != (Leftover{Disk: "/var", ID: "az7tq2rkxva"}) ||
		r.Leftovers[1] != (Leftover{Disk: game, UUID: testUUID, ID: "az7tq2rkxva"}) {
		t.Errorf("a split app's leftovers: %+v", r.Leftovers)
	}
	if _, err := Encode(r); err != nil {
		t.Error(err)
	}
}

func TestAppInstallers(t *testing.T) {
	for name, f := range map[string]func(a *App){
		"not a file":        func(a *App) { a.Installers = append(a.Installers, "other.exe") },
		"twice case aside":  func(a *App) { a.Installers = append(a.Installers, "SETUP.exe") },
		"installer missing": func(a *App) { a.Installers = []string{} },
		"bin":               func(a *App) { a.Installers = append(a.Installers, "setup-1.bin") },
		"too many": func(a *App) {
			for i := range MaxInstallers {
				p := fmt.Sprintf("d/%d.exe", i)
				a.Files = append(a.Files, File{p, 1})
				a.Installers = append(a.Installers, p)
			}
		},
	} {
		a := sourceApp(SourceInstaller, StateReady)
		f(a)
		if err := a.Validate(); err == nil {
			t.Errorf("installer: %s passed", name)
		}
	}
	for name, f := range map[string]func(a *App){
		"outside setup/": func(a *App) { a.Installers = append(a.Installers, "other/setup.exe") },
		"too deep":       func(a *App) { a.Installers = append(a.Installers, "setup/a/b/c/d/e/f/g/x.exe") },
		"unlisted":       func(a *App) { a.Installer = "setup/other.exe" },
		"none":           func(a *App) { a.Installer, a.Installers = "", []string{} },
		"cmd character":  func(a *App) { a.Installers = append(a.Installers, "setup/a,b.exe") },
	} {
		a := sourceApp(SourceInstallerArchive, StateReady)
		f(a)
		if err := a.Validate(); err == nil {
			t.Errorf("installer-archive: %s passed", name)
		}
	}
	a := sourceApp(SourceInstallerArchive, StateReady)
	a.Installers = append(a.Installers, "setup/a/b/c/d/e/f/x.exe")
	if err := a.Validate(); err != nil {
		t.Errorf("8 deep: %v", err)
	}
	for _, state := range []string{StateReceiving, StateUnpacking, StateFailed} {
		a := sourceApp(SourceInstallerArchive, state)
		a.Installer, a.Installers = "setup/setup.exe", []string{"setup/setup.exe"}
		if err := a.Validate(); err == nil {
			t.Errorf("installer-archive %s with an installer passed", state)
		}
	}
	for _, src := range []string{SourceExe, SourceArchive, SourceFolder} {
		a := sourceApp(src, StateReady)
		a.Installers = []string{a.Files[0].Path}
		if err := a.Validate(); err == nil {
			t.Errorf("%s with installers passed", src)
		}
	}
}

// What a setup installed is never in files/, which holds the setup.
func TestAppTargetsOfSetups(t *testing.T) {
	c := Candidate{Target: "files/setup.exe", Workdir: "files", Args: []string{}, Label: "Setup", From: FromTyped}
	for name, f := range map[string]func(a *App){
		"target":    func(a *App) { a.Target = "files/setup.exe" },
		"workdir":   func(a *App) { a.Target, a.Workdir = "pfx/drive_c/G/g.exe", "files" },
		"candidate": func(a *App) { a.Candidates = []Candidate{c} },
	} {
		a := sourceApp(SourceInstaller, StateReady)
		f(a)
		if err := a.Validate(); err == nil {
			t.Errorf("a setup's %s in files/ passed", name)
		}
		p := sourceApp(SourceFolder, StateReady)
		f(p)
		if p.Target == "files/setup.exe" {
			p.Files = []File{{"setup.exe", 1}}
		}
		if err := p.Validate(); err != nil {
			t.Errorf("a portable app's %s in files/: %v", name, err)
		}
	}
}

// roundOneRecord is what the first apps release (v20261204.004034)
// wrote: no files_disk, files_uuid, installers or files_used, and the
// source zip.
const roundOneRecord = `{"schema":1,
 "retired":["apps/aq3x7kd2mwp"],
 "leftovers":[{"disk":"/var/mnt/SATA1TB","uuid":"` + testUUID + `","id":"ab2cd3ef4gh"}],
 "apps":[{"id":"aq3x7kd2mwp","key":"aq3x7kd2mwp-1","name":"Heroes of Might and Magic 3","kind":"windows",
          "source":"installer","disk":"/var/mnt/SATA1TB","uuid":"` + testUUID + `",
          "files":[{"path":"setup_heroes_3_(12345).exe","size":1234567},{"path":"setup_heroes_3_(12345)-1.bin","size":987654321},{"path":"extras/setup_bonus.exe","size":5}],
          "installer":"setup_heroes_3_(12345).exe","state":"ready","error":"","phase":"play",
          "target":"pfx/drive_c/GOG Games/HoMM 3 Complete/HEROES3.exe","workdir":"pfx/drive_c/GOG Games/HoMM 3 Complete","args":[],
          "candidates":[{"target":"pfx/drive_c/GOG Games/HoMM 3 Complete/HEROES3.exe","workdir":"pfx/drive_c/GOG Games/HoMM 3 Complete","args":[],"label":"Heroes of Might and Magic 3","from":"start-menu"}],
          "used":1987654321,"created":"2026-12-03T10:00:00Z","scanned_at":"2026-12-03T10:40:00Z","installed_at":"2026-12-03T10:40:00Z"},
         {"id":"az7tq2rkxva","key":"az7tq2rkxva","name":"Portable","kind":"windows","source":"zip","disk":"/var","uuid":"",
          "files":[{"path":"game.zip","size":100}],"installer":"","state":"failed","error":"bad-archive","phase":"play",
          "target":"","workdir":"","args":[],"candidates":[],"used":0,"created":"2026-12-03T11:00:00Z","scanned_at":"","installed_at":""},
         {"id":"ab4cd3ef4gh","key":"ab4cd3ef4gh","name":"Late","kind":"windows","source":"installer","disk":"/var","uuid":"",
          "files":[{"path":"a/b/install.exe","size":1},{"path":"setup.exe","size":1}],"installer":"a/b/install.exe","state":"ready","error":"","phase":"install",
          "target":"","workdir":"","args":[],"candidates":[],"used":0,"created":"2026-12-03T11:00:00Z","scanned_at":"","installed_at":""}]}`

func TestDecodeRoundOne(t *testing.T) {
	r, err := Decode([]byte(roundOneRecord))
	if err != nil {
		t.Fatal(err)
	}
	h, z, late := r.Apps[0], r.Apps[1], r.Apps[2]
	if h.FilesDisk != h.Disk || h.FilesUUID != testUUID || h.Split() || h.FilesUsed != 0 ||
		!reflect.DeepEqual(h.Installers, []string{"setup_heroes_3_(12345).exe", "extras/setup_bonus.exe"}) {
		t.Errorf("installer app: %+v", h)
	}
	if z.Source != SourceArchive || z.FilesDisk != "/var" || z.FilesUUID != "" || z.State != StateFailed || z.Error != ErrBadArchive ||
		len(z.Installers) != 0 {
		t.Errorf("zip app: %+v", z)
	}
	for _, a := range r.Apps {
		if a.Checked != CheckedNone || a.Damaged == nil || len(a.Damaged) != 0 {
			t.Errorf("%s: checked %q, damaged %v", a.ID, a.Checked, a.Damaged)
		}
	}
	if !reflect.DeepEqual(late.Installers, []string{"a/b/install.exe", "setup.exe"}) {
		t.Errorf("an installer ranked lower goes first: %q", late.Installers)
	}
	b, err := Encode(r)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"source":"archive"`)) || !bytes.Contains(b, []byte(`"files_disk":"/var/mnt/SATA1TB"`)) {
		t.Errorf("encoded %s", b)
	}
	again, err := Decode(b)
	if err != nil || !reflect.DeepEqual(again, r) {
		t.Errorf("round trip: %v\n%+v\n%+v", err, again, r)
	}
}

// checked and damaged: only an installing app's, damaged only with
// checked damaged, and paths by the rules.
func TestAppChecked(t *testing.T) {
	ok := func(f func(a *App)) error {
		a := installerApp()
		f(a)
		return a.Validate()
	}
	for name, f := range map[string]func(a *App){
		"ok":                     func(a *App) { a.Checked = CheckedOK },
		"unchecked":              func(a *App) { a.Checked = CheckedUnchecked },
		"none":                   func(a *App) {},
		"damaged":                func(a *App) { a.Checked, a.Damaged = CheckedDamaged, []string{"fg-01.bin", "Data/x.bin"} },
		"damaged without a path": func(a *App) { a.Checked = CheckedDamaged },
	} {
		if err := ok(f); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, f := range map[string]func(a *App){
		"unknown":              func(a *App) { a.Checked = "fine" },
		"paths without damage": func(a *App) { a.Checked, a.Damaged = CheckedOK, []string{"fg-01.bin"} },
		"path above files":     func(a *App) { a.Checked, a.Damaged = CheckedDamaged, []string{"../x.bin"} },
		"absolute path":        func(a *App) { a.Checked, a.Damaged = CheckedDamaged, []string{"/x.bin"} },
		"twice":                func(a *App) { a.Checked, a.Damaged = CheckedDamaged, []string{"x.bin", "x.bin"} },
		"too many": func(a *App) {
			a.Checked = CheckedDamaged
			for i := range MaxDamaged + 1 {
				a.Damaged = append(a.Damaged, fmt.Sprintf("p%d.bin", i))
			}
		},
	} {
		if err := ok(f); err == nil {
			t.Errorf("%s passed", name)
		}
	}
	a := portable()
	a.Checked = CheckedUnchecked
	if err := a.Validate(); err == nil {
		t.Error("a portable app's files were checked")
	}
}
