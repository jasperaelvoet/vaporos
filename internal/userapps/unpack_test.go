package userapps

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// zipItem is one entry testZip writes. raw writes the header as it is
// (sizes, flags and method included) with body as the stored bytes.
type zipItem struct {
	name   string
	body   string
	mode   fs.FileMode
	method uint16
	raw    *zip.FileHeader
}

var zipTime = time.Date(2019, 4, 1, 12, 30, 0, 0, time.UTC)

func testZip(t *testing.T, items ...zipItem) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, it := range items {
		if it.raw != nil {
			wr, err := w.CreateRaw(it.raw)
			cliMust(t, err)
			_, err = wr.Write([]byte(it.body))
			cliMust(t, err)
			continue
		}
		h := &zip.FileHeader{Name: it.name, Method: it.method, Modified: zipTime}
		if h.Method == 0 && !strings.HasSuffix(it.name, "/") {
			h.Method = zip.Deflate
		}
		if it.mode != 0 {
			h.SetMode(it.mode)
		}
		wr, err := w.CreateHeader(h)
		cliMust(t, err)
		_, err = wr.Write([]byte(it.body))
		cliMust(t, err)
	}
	cliMust(t, w.Close())
	return buf.Bytes()
}

func (b *cliBox) zipApp(z []byte) string {
	b.t.Helper()
	a := portable()
	a.Name, a.State = "Zipped", StateUnpacking
	root := b.add(a)
	cliWrite(b.t, filepath.Join(root, "files", "game.zip"), z)
	return root
}

func TestUnpack(t *testing.T) {
	b := newCLIBox(t)
	big := strings.Repeat("level data ", 50000)
	root := b.zipApp(testZip(t,
		zipItem{name: "Game/"},
		zipItem{name: "Game/game.exe", body: "MZ game"},
		zipItem{name: "Game/data/level1.pak", body: big, method: zip.Store},
		zipItem{name: `Game\bin\tool.exe`, body: "MZ tool"},
		zipItem{name: "Game/empty.txt"},
		zipItem{name: "Game/Docs/"},
		zipItem{name: "Game/run.sh", body: "#!/bin/sh", mode: 0o755},
		zipItem{name: "__MACOSX/Game/._game.exe", body: "junk"},
		zipItem{name: "Game/.DS_Store", body: "junk"},
		zipItem{name: ".hidden/x.txt", body: "junk"},
	))
	cliMust(t, os.MkdirAll(filepath.Join(root, "files", ".unpack-old", "x"), 0o755))
	progressEvery = 0
	t.Cleanup(func() { progressEvery = 250 * time.Millisecond })

	code, out, errs := b.run("unpack", "--files-root", root, "--archive=game.zip")
	if code != 0 || out != fmt.Sprintf(`{"bytes":%d}`+"\n", len("MZ game")+len(big)+len("MZ tool")+len("#!/bin/sh")) {
		t.Fatalf("exit %d, %q, stderr %q", code, out, errs)
	}
	files := filepath.Join(root, "files")
	names, _ := os.ReadDir(files)
	if len(names) != 1 || names[0].Name() != "game" {
		t.Fatalf("files/ holds %v, want only game/", names)
	}
	want := map[string]string{
		"game/Game/game.exe":        "MZ game",
		"game/Game/data/level1.pak": big,
		"game/Game/bin/tool.exe":    "MZ tool",
		"game/Game/empty.txt":       "",
		"game/Game/run.sh":          "#!/bin/sh",
	}
	for rel, body := range want {
		p := filepath.Join(files, rel)
		got, err := os.ReadFile(p)
		if err != nil || string(got) != body {
			t.Errorf("%s: %d bytes, %v", rel, len(got), err)
			continue
		}
		fi, _ := os.Lstat(p)
		if fi.Mode() != 0o644 {
			t.Errorf("%s: mode %v, want 0644 (no execute bits)", rel, fi.Mode())
		}
		if !fi.ModTime().Equal(zipTime) {
			t.Errorf("%s: modified %v, want %v", rel, fi.ModTime(), zipTime)
		}
	}
	for _, rel := range []string{"game/Game", "game/Game/Docs", "game/Game/data"} {
		fi, err := os.Lstat(filepath.Join(files, rel))
		if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o755 {
			t.Errorf("%s: %v, %v", rel, fi, err)
		}
	}
	if fi, _ := os.Lstat(filepath.Join(files, "game/Game/Docs")); !fi.ModTime().Equal(zipTime) {
		t.Errorf("Docs/ modified %v, want the zip's time", fi.ModTime())
	}
	for _, rel := range []string{"game/__MACOSX", "game/Game/.DS_Store", "game/.hidden"} {
		if _, err := os.Lstat(filepath.Join(files, rel)); err == nil {
			t.Errorf("%s was written", rel)
		}
	}
	var last UnpackProgress
	lines := strings.Split(strings.TrimSpace(errs), "\n")
	if len(lines) < 2 {
		t.Fatalf("progress: %q", errs)
	}
	cliMust(t, json.Unmarshal([]byte(lines[len(lines)-1]), &last))
	total := int64(len("MZ game") + len(big) + len("MZ tool") + len("#!/bin/sh"))
	if last.Bytes != total || last.Total != total {
		t.Errorf("last progress %+v, want %d of %d", last, total, total)
	}
}

func TestUnpackRefuses(t *testing.T) {
	stored := func(name, body string, size uint64, flags uint16, method uint16) zipItem {
		return zipItem{raw: &zip.FileHeader{Name: name, Method: method, Flags: flags, CRC32: crc32.ChecksumIEEE([]byte(body)),
			CompressedSize64: uint64(len(body)), UncompressedSize64: size, Modified: zipTime}, body: body}
	}
	deep := strings.Repeat("d/", MaxEntryDepth) + "x.txt"
	for name, tc := range map[string]struct {
		items []zipItem
		code  string
	}{
		"slip":         {[]zipItem{{name: "ok.txt", body: "a"}, {name: "../evil.txt", body: "x"}}, ErrBadArchive},
		"slip inside":  {[]zipItem{{name: "a/../../evil.txt", body: "x"}}, ErrBadArchive},
		"absolute":     {[]zipItem{{name: "/evil.txt", body: "x"}}, ErrBadArchive},
		"symlink":      {[]zipItem{{name: "link", body: "/etc/passwd", mode: fs.ModeSymlink | 0o777}}, ErrBadArchive},
		"fifo":         {[]zipItem{{name: "pipe", mode: fs.ModeNamedPipe | 0o644}}, ErrBadArchive},
		"case twins":   {[]zipItem{{name: "Game/A.txt", body: "a"}, {name: "game/b.txt", body: "b"}}, ErrBadArchive},
		"file twice":   {[]zipItem{{name: "a.txt", body: "a"}, {name: "a.txt", body: "b"}}, ErrBadArchive},
		"file folder":  {[]zipItem{{name: "a", body: "a"}, {name: "a/b.txt", body: "b"}}, ErrBadArchive},
		"bad name":     {[]zipItem{{name: "Game/con:tent.txt", body: "a"}}, ErrBadArchive},
		"trailing dot": {[]zipItem{{name: "Game./a.txt", body: "a"}}, ErrBadArchive},
		"too deep":     {[]zipItem{{name: deep, body: "a"}}, ErrBadArchive},
		"encrypted":    {[]zipItem{stored("secret.txt", "xxxx", 4, 0x1, zip.Store)}, ErrBadArchive},
		"bomb":         {[]zipItem{stored("big.bin", "xxxx", 100<<30, 0, zip.Store)}, ErrBadArchive},
		"lies":         {[]zipItem{stored("a.txt", "hello world", 5, 0, zip.Store)}, ErrBadArchive},
		"short":        {[]zipItem{stored("a.txt", "hi", 5, 0, zip.Store)}, ErrBadArchive},
	} {
		t.Run(name, func(t *testing.T) {
			b := newCLIBox(t)
			root := b.zipApp(testZip(t, tc.items...))
			code, out, errs := b.run("unpack", "--files-root", root, "--archive=game.zip")
			if code != 1 || out != `{"refused":"`+tc.code+`"}`+"\n" {
				t.Fatalf("exit %d, %q, stderr %q", code, out, errs)
			}
			names, _ := os.ReadDir(filepath.Join(root, "files"))
			if len(names) != 1 || names[0].Name() != "game.zip" {
				t.Errorf("files/ holds %v, want only the zip", names)
			}
			for _, p := range []string{filepath.Join(root, "evil.txt"), filepath.Join(filepath.Dir(root), "evil.txt"), filepath.Join(b.root, "evil.txt")} {
				if _, err := os.Lstat(p); err == nil {
					t.Errorf("%s was written", p)
				}
			}
		})
	}
}

func TestUnpackNoSpace(t *testing.T) {
	b := newCLIBox(t)
	root := b.zipApp(testZip(t, zipItem{name: "a.txt", body: "hello"}))
	t.Cleanup(func() { unpackFree = freeAt })
	unpackFree = func(int) int64 { return Reserve(true) + 2 }
	if code, out, _ := b.run("unpack", "--files-root", root, "--archive=game.zip"); code != 1 || out != `{"refused":"no-space"}`+"\n" {
		t.Fatalf("exit %d, %q", code, out)
	}
	unpackFree = func(int) int64 { return Reserve(true) + 5 }
	if code, out, _ := b.run("unpack", "--files-root", root, "--archive=game.zip"); code != 0 || out != `{"bytes":5}`+"\n" {
		t.Fatalf("just enough: exit %d, %q", code, out)
	}
}

// A run cut short after the rename leaves the folder and the zip: the
// next one replaces the folder.
func TestUnpackAgain(t *testing.T) {
	b := newCLIBox(t)
	root := b.zipApp(testZip(t, zipItem{name: "new.txt", body: "new"}))
	cliWrite(t, filepath.Join(root, "files", "game", "old.txt"), []byte("old"))
	if code, out, errs := b.run("unpack", "--files-root", root, "--archive=game.zip"); code != 0 {
		t.Fatalf("exit %d, %q, %q", code, out, errs)
	}
	if _, err := os.Lstat(filepath.Join(root, "files", "game", "old.txt")); err == nil {
		t.Error("the earlier run's folder stayed")
	}
	if got, _ := os.ReadFile(filepath.Join(root, "files", "game", "new.txt")); string(got) != "new" {
		t.Errorf("new.txt: %q", got)
	}
}

func TestUnpackedName(t *testing.T) {
	for in, want := range map[string]string{
		"game.zip":       "game",
		"My Game v1.ZIP": "My Game v1",
		"game. .zip":     "game",
		"x.zip.zip":      "x.zip",
	} {
		if got := unpackedName(in); got != want {
			t.Errorf("unpackedName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCP437(t *testing.T) {
	if len(cp437High) != 128 {
		t.Fatalf("cp437High has %d runes", len(cp437High))
	}
	if got := cp437("Caf\x82/\x94.txt"); got != "Café/ö.txt" {
		t.Errorf("cp437: %q", got)
	}
}

func FuzzPlanZip(f *testing.F) {
	f.Add([]byte("PK\x05\x06" + strings.Repeat("\x00", 18)))
	f.Fuzz(func(t *testing.T, b []byte) {
		zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
		if err != nil && zr == nil {
			return
		}
		entries, _, err := planZip(zr.File)
		if err != nil {
			return
		}
		for _, e := range entries {
			if err := CheckEntryPath(strings.Join(e.parts, "/")); err != nil {
				t.Fatalf("planZip kept %q: %v", e.f.Name, err)
			}
		}
	})
}
