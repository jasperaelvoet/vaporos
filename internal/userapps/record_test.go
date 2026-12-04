package userapps

import (
	"bytes"
	"errors"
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
          "files":[{"path":"setup_heroes_3_(12345).exe","size":1234567},{"path":"setup_heroes_3_(12345)-1.bin","size":987654321}],
          "installer":"setup_heroes_3_(12345).exe","state":"ready","error":"","phase":"play",
          "target":"pfx/drive_c/GOG Games/HoMM 3 Complete/HEROES3.exe","workdir":"pfx/drive_c/GOG Games/HoMM 3 Complete","args":[],
          "candidates":[{"target":"pfx/drive_c/GOG Games/HoMM 3 Complete/HEROES3.exe","workdir":"pfx/drive_c/GOG Games/HoMM 3 Complete","args":[],"label":"Heroes of Might and Magic 3","from":"start-menu"}],
          "used":1987654321,"created":"2026-12-03T10:00:00Z","scanned_at":"2026-12-03T10:40:00Z","installed_at":"2026-12-03T10:40:00Z"}]}`

func portable() *App {
	return &App{
		ID: "az7tq2rkxva", Key: "az7tq2rkxva", Name: "Portable", Kind: KindWindows, Source: SourceZip,
		Disk: "/var", Files: []File{{"game.zip", 100}}, State: StateReceiving, Phase: PhasePlay,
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
          "files"`, `"disk":"/mnt/SATA1TB","uuid":"`+testUUID+`",
          "files"`),
		"disk unknown": repl(`"disk":"/var/mnt/SATA1TB","uuid":"`+testUUID+`",
          "files"`, `"disk":"/home","uuid":"`+testUUID+`",
          "files"`),
		"disk unsafe": repl(`"disk":"/var/mnt/SATA1TB","uuid":"`+testUUID+`",
          "files"`, `"disk":"/var/mnt/SATA 1TB","uuid":"`+testUUID+`",
          "files"`),
		"uuid missing": repl(`"uuid":"`+testUUID+`",
          "files"`, `"uuid":"",
          "files"`),
		"state":          repl(`"state":"ready"`, `"state":"armed"`),
		"unpacking exe":  repl(`"state":"ready"`, `"state":"unpacking"`),
		"error":          repl(`"error":""`, `"error":"oops"`),
		"phase":          repl(`"phase":"play"`, `"phase":"installing"`),
		"target windows": repl(`"target":"pfx/drive_c/GOG Games/HoMM 3 Complete/HEROES3.exe","workdir"`, `"target":"pfx/drive_c/windows/x.exe","workdir"`),
		"workdir abs":    repl(`"workdir":"pfx/drive_c/GOG Games/HoMM 3 Complete","args"`, `"workdir":"/tmp","args"`),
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
	for range MaxLeftovers + 5 {
		r.AddLeftover(Leftover{Disk: "/var", ID: "aaaaaaaaaaa"})
	}
	if len(r.Leftovers) != MaxLeftovers {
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
