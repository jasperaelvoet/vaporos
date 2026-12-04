package userapps

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	hookMust(t, err)
	return b
}

// unarc.dll's three functions as FitGirl's setups carry it (FreeArc,
// 2015), with their calls' offsets, before and after the patch.
const (
	unarcCtorA = "5557565383ec0c8b742420c70600000000bd00000000bfffffffff893424e8ff010000" +
		"8d443d0089c3d1eb895c2404893424e8b1010000833e00740489ddeb0289df89f829e883f80177d0"
	unarcCtorAFixed = "5557565383ec0c8b742420c70600000000bd00000000bfffffffff893424e8ff010000" +
		"89eb01fbd1db6690895c2404893424e8b1010000833e00740789dd8d47ffeb0489df89f839e877d0"
	unarcCtorB = "5557565383ec0c8b742420c70600000000bd00000000bfffffffff893424e8ab010000" +
		"8d443d0089c3d1eb895c2404893424e85d010000833e00740489ddeb0289df89f829e883f80177d0"
	unarcCtorBFixed = "5557565383ec0c8b742420c70600000000bd00000000bfffffffff893424e8ab010000" +
		"89eb01fbd1db6690895c2404893424e85d010000833e00740789dd8d47ffeb0489df89f839e877d0"
	unarcSum = "83ec2c895c2424897424288b742430b800000000817e04ffff9f007623" +
		"8d5c2410891c24e883ffffff891c24e8cfffffff034604"
	unarcSumFixed = "83ec2c895c2424897424288b74243031c03906742b66817e069f007623" +
		"8d5c2410891c24e883ffffff891c24e8cfffffff034604"
)

func unarcBinary(t *testing.T, parts ...string) []byte {
	var b bytes.Buffer
	b.WriteString("MZ\x90\x00")
	for _, p := range parts {
		b.Write(bytes.Repeat([]byte{0x90}, 13))
		b.Write(unhex(t, p))
	}
	b.Write(bytes.Repeat([]byte{0xCC}, 64))
	return b.Bytes()
}

func TestUnarcEdits(t *testing.T) {
	in := unarcBinary(t, unarcCtorA, unarcCtorB, unarcSum)
	want := unarcBinary(t, unarcCtorAFixed, unarcCtorBFixed, unarcSumFixed)
	edits, done := unarcEdits(in)
	if len(edits) != 3 || done != 0 {
		t.Fatalf("%d edits, %d done", len(edits), done)
	}
	got := bytes.Clone(in)
	for _, e := range edits {
		copy(got[e.off:], e.data)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("patched:\n%x\nwant:\n%x", got, want)
	}
	if edits, done := unarcEdits(got); len(edits) != 0 || done != 3 {
		t.Fatalf("patched again: %d edits, %d done", len(edits), done)
	}
	// Code that differs by a byte is not touched.
	other := unarcBinary(t, strings.Replace(unarcCtorA, "d1eb", "d1ea", 1), unarcSum[:len(unarcSum)-2]+"05")
	if edits, done := unarcEdits(other); len(edits) != 0 || done != 0 {
		t.Fatalf("other code: %d edits, %d done", len(edits), done)
	}
	if edits, _ := unarcEdits(in[:len(in)-70]); len(edits) != 2 {
		t.Fatalf("a file cut inside the sum: %d edits", len(edits))
	}
}

func TestClsFixUnarc(t *testing.T) {
	b := newClsBox(t)
	clsSettle = time.Hour // nothing has settled: unarc.dll does not wait
	in := unarcBinary(t, unarcCtorA, unarcCtorB, unarcSum)
	fixed := unarcBinary(t, unarcCtorAFixed, unarcCtorBFixed, unarcSumFixed)
	u := b.write("is-1.tmp/unarc.dll", in)
	upper := b.write("is-2.tmp/UNARC.DLL", in)
	done := b.write("is-3.tmp/unarc.dll", fixed)
	unknown := b.write("is-4.tmp/unarc.dll", []byte("MZ\x90\x00 another unarc"))
	outside := filepath.Join(b.root, "outside.dll")
	hookMust(t, os.WriteFile(outside, in, 0o644))
	hookMust(t, os.MkdirAll(filepath.Join(b.temp, "is-5.tmp"), 0o755))
	hookMust(t, os.Symlink(outside, filepath.Join(b.temp, "is-5.tmp/unarc.dll")))
	big := b.write("is-6.tmp/unarc.dll", in)
	hookMust(t, os.Truncate(big, maxUnarc+1))
	bigBefore := b.read(big)

	c := newClsFixer(b.fd)
	c.pass()
	for _, p := range []string{u, upper, done} {
		if got := b.read(p); !bytes.Equal(got, fixed) {
			t.Errorf("%s not patched", p)
		}
	}
	for p, want := range map[string][]byte{outside: in, big: bigBefore, unknown: []byte("MZ\x90\x00 another unarc")} {
		if got := b.read(p); !bytes.Equal(got, want) {
			t.Errorf("%s was changed", p)
		}
	}
	log := b.log()
	if strings.Count(log, "\n") != 2 ||
		!strings.Contains(log, " cls-fix: patched pfx/drive_c/users/steamuser/AppData/Local/Temp/is-1.tmp/unarc.dll (memory probe, 3 places)\n") ||
		!strings.Contains(log, "is-2.tmp/UNARC.DLL (memory probe, 3 places)\n") {
		t.Fatalf("log:\n%s", log)
	}

	// Once the unknown one has settled, it is noted once.
	c.pass()
	clsNow = func() time.Time { return time.Now().Add(2 * time.Hour) }
	c.pass()
	c.pass()
	log2 := b.log()
	if extra := strings.TrimPrefix(log2, log); strings.Count(extra, "\n") != 1 ||
		!strings.Contains(extra, "is-4.tmp/unarc.dll: no memory probe it knows, left as it is\n") {
		t.Fatalf("log:\n%s", log2)
	}
}

// An unarc.dll Inno wrote, against the same file as the patch should
// leave it (checked by running both in an x86 emulator under Wine's and
// Windows' VirtualAlloc). Not in the repository: set VOS_UNARC_DLL and
// VOS_UNARC_FIXED to their paths.
func TestUnarcRealDLL(t *testing.T) {
	in, fixed := os.Getenv("VOS_UNARC_DLL"), os.Getenv("VOS_UNARC_FIXED")
	if in == "" || fixed == "" {
		t.Skip("VOS_UNARC_DLL and VOS_UNARC_FIXED not set")
	}
	b, err := os.ReadFile(in)
	hookMust(t, err)
	want, err := os.ReadFile(fixed)
	hookMust(t, err)
	edits, _ := unarcEdits(b)
	if len(edits) != 3 {
		t.Fatalf("%d edits", len(edits))
	}
	for _, e := range edits {
		copy(b[e.off:], e.data)
	}
	if !bytes.Equal(b, want) {
		t.Fatal("patched differently")
	}
}
