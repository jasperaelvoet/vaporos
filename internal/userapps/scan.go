package userapps

import (
	"context"
	"errors"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

// Scan's bounds (docs/CONTRACTS.md "Apps", *Scan*); tests lower the
// entries.
var maxScanEntries = 20000

const maxScanDepth = 12

// drive-c's own bounds, counted from pfx/drive_c; tests lower the
// entries.
var maxDriveCEntries = 10000

const maxDriveCDepth = 8

// ScanCandidate is a program a scan found. New: it (its .lnk for a
// shortcut) was modified after .vaporos/installing, so the install run
// made it.
type ScanCandidate struct {
	Candidate
	New bool `json:"new,omitempty"`
}

// ScanResult is `vos apps scan`'s line: the candidates, best first, and
// the bytes the root holds, left out when the time ran out first.
type ScanResult struct {
	Candidates []ScanCandidate `json:"candidates"`
	Used       *int64          `json:"used,omitempty"`
}

// CheckResult is `vos apps scan --check`'s line.
type CheckResult struct {
	Candidate *Candidate `json:"candidate"`
}

// AutoPick is the program vosd picks on its own, only when that is
// unambiguous: after an install run the one start-menu candidate the run
// made (with none, the one start-menu candidate at all; with no start-menu
// candidate, the one desktop shortcut the run made, all FitGirl's setups
// leave), and for a portable app its only candidate.
func AutoPick(cands []ScanCandidate, afterInstall bool) (Candidate, bool) {
	if !afterInstall {
		if len(cands) == 1 {
			return cands[0].Candidate, true
		}
		return Candidate{}, false
	}
	var all, made, desktop []Candidate
	for _, c := range cands {
		switch {
		case c.From == FromStartMenu:
			all = append(all, c.Candidate)
			if c.New {
				made = append(made, c.Candidate)
			}
		case c.From == FromDesktop && c.New:
			desktop = append(desktop, c.Candidate)
		}
	}
	switch {
	case len(made) == 1:
		return made[0], true
	case len(made) == 0 && len(all) == 1:
		return all[0], true
	case len(all) == 0 && len(desktop) == 1:
		return desktop[0], true
	}
	return Candidate{}, false
}

type scanSource struct {
	from     string
	dirs     []string
	lnk      bool
	portable bool     // only for a portable app
	skipTop  []string // folders (lower case) right below each dir it never opens
	// own: a budget of its own (maxDriveCEntries, maxDriveCDepth), on the
	// root's filesystem only, the shallowest program of each top folder
	// first.
	own bool
}

// wineStubDirs are the folders right below Program Files and Program Files
// (x86) where Wine's wine.inf puts its stub programs (iexplore, wmplayer,
// wordpad) and Proton its steam.exe: never the app's.
var wineStubDirs = []string{"internet explorer", "windows media player", "windows nt", "steam"}

var scanSources = []scanSource{
	{from: FromStartMenu, lnk: true, dirs: []string{
		"pfx/drive_c/ProgramData/Microsoft/Windows/Start Menu/Programs",
		"pfx/drive_c/users/steamuser/AppData/Roaming/Microsoft/Windows/Start Menu/Programs",
	}},
	{from: FromDesktop, lnk: true, dirs: []string{
		"pfx/drive_c/users/steamuser/Desktop",
		"pfx/drive_c/users/Public/Desktop",
	}},
	{from: FromFiles, portable: true, dirs: []string{"files"}},
	{from: FromProgramFiles, skipTop: wineStubDirs, dirs: []string{
		"pfx/drive_c/Program Files",
		"pfx/drive_c/Program Files (x86)",
	}},
	// C:\Games\ (FitGirl's) and C:\GOG Games\ (GOG's): the other top
	// folders of drive C.
	{from: FromDriveC, own: true, dirs: []string{"pfx/drive_c"},
		skipTop: []string{"windows", "users", "programdata", "program files", "program files (x86)"}},
}

// excludedPrefixes and excludedParts are names (case aside) a scan
// never offers: uninstallers, runtimes' setups and crash reporters.
var (
	excludedPrefixes = []string{"unins", "uninstall", "vcredist", "vc_redist", "dxsetup", "dotnet", "ue4prereqsetup",
		"dxwebsetup", "directx", "oalinst", "physx", "ueprereqsetup", "windowsdesktop-runtime", "ndp4",
		"easyanticheat", "beservice", "crashreportclient", "crashpad_handler"}
	excludedParts = []string{"crashhandler"}
	// redistDirs are folders (lower case) a scan for programs never
	// opens: runtimes' setups and anti-cheat services.
	redistDirs = []string{"_redist", "_commonredist", "redist", "redistributables", "directx", "__installer",
		"easyanticheat", "battleye"}
)

func excludedName(name string) bool {
	l := strings.ToLower(name)
	for _, p := range excludedPrefixes {
		if strings.HasPrefix(l, p) {
			return true
		}
	}
	for _, p := range excludedParts {
		if strings.Contains(l, p) {
			return true
		}
	}
	return false
}

type scanner struct {
	ctx    context.Context
	app    *App
	root   string
	rootfd int
	dev    uint64 // the root's filesystem
	left   int    // entries still to look at
	dIsC   bool   // D: is the install run's second name for C: (driveDRel)
	since  int64  // .vaporos/installing's mtime in ns, 0 without one
	found  []scanFound
}

type scanFound struct {
	c    ScanCandidate
	rank int
	sub  int    // within a rank: 0 first (drive-c's shallowest of a top folder)
	src  string // the .lnk's or the program's path, for the order
}

// walkOpts bound one walk.
type walkOpts struct {
	left     *int     // entries still to look at
	depth    int      // folders down at most
	skipTop  []string // folders (lower case) right below the start it never opens
	skipDirs []string // folders (lower case) at any depth it never opens
	dev      uint64   // a folder on another filesystem is not opened (0: any)
}

// scan looks for the programs in the app's root, as vapor.
func scan(ctx context.Context, a *App, p gamedrive.Place) (ScanResult, error) {
	fd, err := openPlaceDir(p)
	if err != nil {
		return ScanResult{}, jobFail(ErrScanFailed, "%v", err)
	}
	defer unix.Close(fd)
	s := &scanner{ctx: ctx, app: a, root: p.Dir(), rootfd: fd, left: maxScanEntries}
	var rst unix.Stat_t
	if err := unix.Fstat(fd, &rst); err == nil {
		s.dev = uint64(rst.Dev)
	}
	s.dIsC = driveDIsC(fd)
	if parts, st, err := resolveFold(fd, strings.Split(InstallingRel, "/")); err == nil && len(parts) > 0 && isRegStat(&st) {
		s.since = mtimeNanos(&st)
	}
	for rank, src := range scanSources {
		if src.portable && !a.Portable() {
			continue
		}
		for _, d := range src.dirs {
			if ctx.Err() != nil || (s.left <= 0 && !src.own) {
				break
			}
			s.source(rank, src, d)
		}
	}
	res := ScanResult{Candidates: s.ranked()}
	if ctx.Err() == nil {
		if n, ok := countUsed(ctx, fd); ok {
			res.Used = &n
		}
	}
	return res, nil
}

// source walks one source folder, found case aside.
func (s *scanner) source(rank int, src scanSource, dir string) {
	parts, st, err := resolveFold(s.rootfd, strings.Split(dir, "/"))
	if err != nil || !isDirStat(&st) {
		return
	}
	fd, err := openDirAt(s.rootfd, path.Join(parts...))
	if err != nil {
		return
	}
	defer unix.Close(fd)
	o := walkOpts{left: &s.left, depth: maxScanDepth, skipTop: src.skipTop}
	if !src.lnk {
		o.skipDirs = redistDirs
	}
	if src.own {
		left := maxDriveCEntries
		o.left, o.depth, o.dev = &left, maxDriveCDepth, s.dev
	}
	start := len(s.found)
	s.walk(fd, path.Join(parts...), o, func(dfd int, rel, name string, st *unix.Stat_t) {
		switch {
		case src.lnk && hasSuffixFold(name, ".lnk"):
			s.link(rank, src.from, dfd, rel, name, st)
		case !src.lnk && IsExe(name):
			s.program(rank, src.from, rel, st)
		}
	})
	if src.own {
		shallowestFirst(s.found[start:], path.Join(parts...))
	}
}

// shallowestFirst marks, among programs found below dir, each but the
// shallowest of its top folder as ranking after them.
func shallowestFirst(found []scanFound, dir string) {
	top := func(f scanFound) (string, int) {
		rel := strings.TrimPrefix(f.c.Target, dir+"/")
		first, _, _ := strings.Cut(rel, "/")
		if !strings.Contains(rel, "/") {
			first = ""
		}
		return foldKey(first), strings.Count(rel, "/")
	}
	least := map[string]int{}
	for _, f := range found {
		k, d := top(f)
		if m, ok := least[k]; !ok || d < m {
			least[k] = d
		}
	}
	for i := range found {
		if k, d := top(found[i]); d > least[k] {
			found[i].sub = 1
		}
	}
}

// walk calls visit for each regular file below dfd (whose path in the
// root is rel), level by level and in each folder its files before its
// folders, so a large data folder does not use up the budget before the
// programs beside it; at most o.depth folders down, dot names, the
// folders o.skipTop names (case aside) right below dfd and those
// o.skipDirs names anywhere left out. Each queued folder is opened again
// from dfd, one component at a time without following a symlink.
func (s *scanner) walk(dfd int, rel string, o walkOpts, visit func(dfd int, rel, name string, st *unix.Stat_t)) {
	type dir struct {
		sub   string // below dfd, "" for dfd itself
		depth int
	}
	queue := []dir{{"", 0}}
	for len(queue) > 0 && *o.left > 0 && s.ctx.Err() == nil {
		d := queue[0]
		queue = queue[1:]
		fd := dfd
		if d.sub != "" {
			var err error
			if fd, err = openDirAt(dfd, d.sub); err != nil {
				continue
			}
		}
		names, _ := readNamesAt(fd, *o.left)
		slices.Sort(names)
		var subs []string
		for _, n := range names {
			if *o.left--; *o.left < 0 || s.ctx.Err() != nil {
				break
			}
			if strings.HasPrefix(n, ".") {
				continue
			}
			st, err := lstatAt(fd, n)
			if err != nil {
				continue
			}
			switch {
			case isRegStat(&st):
				visit(fd, path.Join(rel, d.sub, n), n, &st)
			case isDirStat(&st) && d.depth < o.depth:
				l := strings.ToLower(n)
				if (d.depth == 0 && slices.Contains(o.skipTop, l)) || slices.Contains(o.skipDirs, l) ||
					(o.dev != 0 && uint64(st.Dev) != o.dev) {
					continue
				}
				subs = append(subs, path.Join(d.sub, n))
			}
		}
		for _, sub := range subs {
			queue = append(queue, dir{sub, d.depth + 1})
		}
		if fd != dfd {
			unix.Close(fd)
		}
	}
}

func (s *scanner) isNew(st *unix.Stat_t) bool {
	return s.since != 0 && mtimeNanos(st) >= s.since
}

// program offers the .exe at rel.
func (s *scanner) program(rank int, from, rel string, st *unix.Stat_t) {
	c := Candidate{Target: rel, Workdir: path.Dir(rel), Args: []string{}, Label: labelOf(path.Base(rel), ".exe"), From: from}
	s.offer(rank, rel, ScanCandidate{Candidate: c, New: s.isNew(st)})
}

// link offers what the .lnk name in dfd (at rel in the root) starts.
func (s *scanner) link(rank int, from string, dfd int, rel, name string, st *unix.Stat_t) {
	if st.Size > MaxLnk || excludedName(name) {
		return
	}
	b, err := readAt(dfd, name, MaxLnk)
	if err != nil {
		return
	}
	l, err := ParseLnk(b)
	if err != nil {
		return
	}
	var target []string
	var ok bool
	switch {
	case l.LocalPath != "":
		target, ok = s.windowsPath(l.LocalPath)
	case l.RelativePath != "":
		target, ok = relWindowsPath(strings.Split(path.Dir(rel), "/"), l.RelativePath)
	}
	if !ok {
		return
	}
	resolve := resolveFold
	if (l.LocalPath != "" && l.LocalPathANSI) || (l.LocalPath == "" && l.StringsANSI) {
		resolve = resolveFoldWild
	}
	parts, tst, err := resolve(s.rootfd, target)
	if err != nil || !isRegStat(&tst) {
		return
	}
	targetRel := path.Join(parts...)
	workdir := path.Dir(targetRel)
	if l.WorkingDir != "" {
		resolveWd := resolveFold
		if l.StringsANSI {
			resolveWd = resolveFoldWild
		}
		if wd, ok := s.windowsPath(l.WorkingDir); ok {
			if wparts, wst, err := resolveWd(s.rootfd, wd); err == nil && isDirStat(&wst) {
				workdir = path.Join(wparts...)
			}
		}
	}
	args := SplitWindowsArgs(l.Arguments)
	if CheckArgs(args) != nil {
		return
	}
	c := Candidate{Target: targetRel, Workdir: workdir, Args: args, Label: labelOf(name, ".lnk"), From: from}
	s.offer(rank, rel, ScanCandidate{Candidate: c, New: s.isNew(st)})
}

// offer keeps c unless a rule leaves it out.
func (s *scanner) offer(rank int, src string, c ScanCandidate) {
	// A setup's own files/ is never what it installed.
	if excludedName(path.Base(c.Target)) || c.validate(s.app.Installs()) != nil {
		return
	}
	s.found = append(s.found, scanFound{c: c, rank: rank, src: src})
}

// ranked is what the scan found, best first, each program with its
// arguments once at its best rank, at most MaxCandidates. Within a rank,
// what is new comes first, then fewer arguments (a shortcut's plain form
// before its variants), then the .lnk's or the program's path.
func (s *scanner) ranked() []ScanCandidate {
	slices.SortStableFunc(s.found, func(a, b scanFound) int {
		switch {
		case a.rank != b.rank:
			return a.rank - b.rank
		case a.sub != b.sub:
			return a.sub - b.sub
		case a.c.New != b.c.New:
			if a.c.New {
				return -1
			}
			return 1
		case len(a.c.Args) != len(b.c.Args):
			return len(a.c.Args) - len(b.c.Args)
		}
		return strings.Compare(a.src, b.src)
	})
	out := []ScanCandidate{}
	seen := map[string]bool{}
	for _, f := range s.found {
		// The same program with other arguments (a "Safe Mode" shortcut)
		// is a choice of its own.
		k := foldKey(f.c.Target) + "\x00" + strings.Join(f.c.Args, "\x00")
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, f.c)
		if len(out) == MaxCandidates {
			break
		}
	}
	return out
}

// windowsPath maps a Windows path in the prefix to components relative
// to the root: C:\ is pfx/drive_c/, and so is D:\ while it is the install
// run's second name for it; Z:\ is /, which must lead into the root.
// Other drives, UNC paths and anything leaving them give nothing.
func (s *scanner) windowsPath(p string) ([]string, bool) {
	p = strings.ReplaceAll(p, "/", `\`)
	if len(p) < 3 || p[1] != ':' || p[2] != '\\' {
		return nil, false
	}
	parts, ok := cleanWindows(nil, p[3:])
	if !ok {
		return nil, false
	}
	drive := p[0] | 0x20
	if drive == 'd' && s.dIsC {
		drive = 'c'
	}
	switch drive {
	case 'c':
		if len(parts) == 0 {
			return nil, false
		}
		return append([]string{"pfx", "drive_c"}, parts...), true
	case 'z':
		rootParts := strings.Split(strings.TrimPrefix(s.root, "/"), "/")
		if len(parts) <= len(rootParts) || !slices.Equal(parts[:len(rootParts)], rootParts) {
			return nil, false
		}
		return parts[len(rootParts):], true
	}
	return nil, false
}

// relWindowsPath is the relative Windows path p from the folder base
// (components relative to the root), staying inside the root.
func relWindowsPath(base []string, p string) ([]string, bool) {
	if base = slices.Clone(base); len(base) == 1 && base[0] == "." {
		base = nil
	}
	p = strings.ReplaceAll(p, "/", `\`)
	if strings.HasPrefix(p, `\`) || (len(p) > 1 && p[1] == ':') {
		return nil, false
	}
	parts, ok := cleanWindows(base, p)
	return parts, ok && len(parts) > 0
}

// cleanWindows appends the components of the Windows path p to base,
// dropping empty and . components and taking .. back, never above base's
// start.
func cleanWindows(base []string, p string) ([]string, bool) {
	out := base
	for _, c := range strings.Split(p, `\`) {
		switch c {
		case "", ".":
		case "..":
			if len(out) == 0 {
				return nil, false
			}
			out = out[:len(out)-1]
		default:
			out = append(out, c)
		}
	}
	return out, true
}

// labelOf is a file's name less its extension, as text a label takes.
func labelOf(name, ext string) string {
	if hasSuffixFold(name, ext) {
		name = name[:len(name)-len(ext)]
	}
	name = strings.ToValidUTF8(name, "\uFFFD")
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	for len(name) > MaxLabelBytes {
		_, n := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-n]
	}
	if name == "" {
		return "Program"
	}
	return name
}

// readAt reads the regular file name in dfd, at most max bytes.
func readAt(dfd int, name string, max int64) ([]byte, error) {
	fd, err := unix.Openat(dfd, name, atReadFlags, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > max {
		return nil, errors.New("not a regular file of its size")
	}
	return io.ReadAll(io.LimitReader(f, max))
}

// countUsed is the bytes the files under the folder fd take, never
// leaving its filesystem; false when the time ran out first.
func countUsed(ctx context.Context, fd int) (int64, bool) {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return 0, false
	}
	var total int64
	links := map[uint64]bool{}
	var walk func(dfd int, depth int) bool
	walk = func(dfd int, depth int) bool {
		names, err := readNamesAt(dfd, 1<<20)
		if err != nil {
			return false
		}
		for _, n := range names {
			if ctx.Err() != nil {
				return false
			}
			cst, err := lstatAt(dfd, n)
			if err != nil {
				continue
			}
			if !isDirStat(&cst) && cst.Nlink > 1 {
				if links[cst.Ino] {
					continue
				}
				links[cst.Ino] = true
			}
			total += cst.Blocks * 512
			if !isDirStat(&cst) || uint64(cst.Dev) != uint64(st.Dev) || depth >= maxTreeDepth {
				continue
			}
			cfd, err := unix.Openat(dfd, n, atDirFlags, 0)
			if err != nil {
				continue
			}
			ok := walk(cfd, depth+1)
			unix.Close(cfd)
			if !ok {
				return false
			}
		}
		return true
	}
	if !walk(fd, 0) {
		return 0, false
	}
	return total + st.Blocks*512, true
}

// checkProgram judges one program a person typed, relative to the root
// (a setup's never in files/).
func checkProgram(p gamedrive.Place, rel string, installs bool) (*Candidate, error) {
	if err := CheckTarget(rel, installs); err != nil {
		return nil, jobFail(CodeNotAProgram, "%v", err)
	}
	fd, err := openPlaceDir(p)
	if err != nil {
		return nil, jobFail(ErrScanFailed, "%v", err)
	}
	defer unix.Close(fd)
	parts, st, err := resolveFold(fd, strings.Split(rel, "/"))
	if err != nil {
		return nil, jobFail(CodeNotAProgram, "%s: %v", rel, err)
	}
	if !isRegStat(&st) {
		return nil, jobFail(CodeNotAProgram, "%s is not a file", rel)
	}
	target := path.Join(parts...)
	c := &Candidate{Target: target, Workdir: path.Dir(target), Args: []string{}, Label: labelOf(path.Base(target), ".exe"), From: FromTyped}
	if err := c.validate(installs); err != nil {
		return nil, jobFail(CodeNotAProgram, "%v", err)
	}
	return c, nil
}
