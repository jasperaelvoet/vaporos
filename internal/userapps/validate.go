package userapps

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits of docs/CONTRACTS.md "Apps".
const (
	MaxNameRunes   = 60
	MaxNameBytes   = 128 // prepare refuses a shortcut name longer than this
	MaxFiles       = 4096
	MaxTotalBytes  = 1 << 40
	MaxUploadDepth = 16
	MaxEntryDepth  = 32 // a zip entry's
	MaxTargetDepth = 40 // files/, the zip's folder and an entry, with room to spare
	MaxPathBytes   = 4096
	MaxComponent   = 255
	MaxArgs        = 16
	MaxArgBytes    = 256
	MaxCandidates  = 50
	// MaxCandidateBytes is what one app's candidates may take in
	// apps.json, as JSON: a program the person installed writes them.
	MaxCandidateBytes = 64 << 10
	MaxLabelBytes     = 255
	MaxRetired        = 4096
	MaxLeftovers      = 256
	MaxKeyN           = 999
	// MaxInstallers and MaxInstallersBytes bound an app's installers.
	MaxInstallers      = 50
	MaxInstallersBytes = 16 << 10
	// MaxSetupDepth is how deep an installer inside an archive may be:
	// setup/, 6 folders and the file.
	MaxSetupDepth = 8
)

// setupDir is the folder below files/ an installer's archive unpacks to.
const setupDir = "setup"

// MaxAdded is the highest n of an added setup's folder, added-<n>.
const MaxAdded = 999

// AddedName is the folder below files/ of the n-th setup added later.
func AddedName(n int) string { return "added-" + strconv.Itoa(n) }

var addedRe = regexp.MustCompile(`^added-[1-9][0-9]{0,2}$`)

// AddedFolder is the added-<n> folder the path p is in, "" when it is
// in none.
func AddedFolder(p string) string {
	top, _, ok := strings.Cut(p, "/")
	if !ok || !addedRe.MatchString(top) {
		return ""
	}
	return top
}

// usesTop reports whether a file of a, received or still to come, is in
// the top folder top case aside (Wine looks names up without case).
func (a *App) usesTop(top string) bool {
	lists := [][]File{a.Files, a.Added}
	if a.Adding != nil {
		lists = append(lists, a.Adding.Files)
	}
	for _, list := range lists {
		for _, f := range list {
			if t, _, ok := strings.Cut(f.Path, "/"); ok && strings.EqualFold(t, top) {
				return true
			}
		}
	}
	return false
}

// checkAdded checks the setups added to an app and the one being added
// (docs/CONTRACTS.md "Apps", Adding a setup): only an app that installs
// has them, each file is in an added-<n>/ folder none of the app's own
// files is in, no two paths are the same case aside, and the setup being
// added has a folder of its own with its installer in it.
func (a *App) checkAdded() error {
	if len(a.Added) == 0 && a.Adding == nil {
		return nil
	}
	if !a.Installs() {
		return fmt.Errorf("a %s source takes no added setup", a.Source)
	}
	tops := map[string]bool{}
	seen := map[string]bool{}
	var total int64
	check := func(f File) (string, error) {
		if err := CheckUploadPath(f.Path); err != nil {
			return "", err
		}
		top := AddedFolder(f.Path)
		switch {
		case top == "":
			return "", fmt.Errorf("the added file %q is in no added-<n> folder", f.Path)
		case f.Size < 0 || f.Size > MaxTotalBytes:
			return "", fmt.Errorf("%q: bad size %d", f.Path, f.Size)
		case seen[foldKey(f.Path)]:
			return "", fmt.Errorf("%q is there twice", f.Path)
		}
		if total += f.Size; total > MaxTotalBytes {
			return "", errors.New("the added files are larger than 1 TiB in all")
		}
		seen[foldKey(f.Path)] = true
		return top, nil
	}
	if len(a.Added) > MaxFiles {
		return fmt.Errorf("more than %d added files", MaxFiles)
	}
	for _, f := range a.Added {
		top, err := check(f)
		if err != nil {
			return err
		}
		tops[top] = true
	}
	if ad := a.Adding; ad != nil {
		if len(a.Added)+len(ad.Files) > MaxFiles {
			return fmt.Errorf("more than %d added files", MaxFiles)
		}
		if a.State != StateReady {
			return fmt.Errorf("a %s app takes no setup", a.State)
		}
		if !validTime(ad.Created) {
			return fmt.Errorf("adding: bad created %q", ad.Created)
		}
		if err := CheckFiles(SourceInstaller, ad.Files, ad.Installer); err != nil {
			return fmt.Errorf("adding: %w", err)
		}
		if !IsInstaller(ad.Installer) {
			return fmt.Errorf("adding: %q is no installer", ad.Installer)
		}
		own := ""
		for _, f := range ad.Files {
			top, err := check(f)
			switch {
			case err != nil:
				return err
			case tops[top]:
				return fmt.Errorf("the setup being added is in %s, which holds one added before", top)
			case own != "" && top != own:
				return errors.New("the setup being added is in more than one folder")
			}
			own = top
		}
		tops[own] = true
		if ad.Ready != "" && (!readyIDRe.MatchString(ad.Ready) || len(ad.Ready) > 40 || len(ad.Files) != 1) {
			return fmt.Errorf("adding: bad ready-made setup %q", ad.Ready)
		}
	}
	if len(a.Ready) > MaxAdded {
		return fmt.Errorf("more than %d ready-made setups", MaxAdded)
	}
	for p, id := range a.Ready {
		if !containsPath(a.Added, p) || !IsInstaller(p) || !readyIDRe.MatchString(id) || len(id) > 40 {
			return fmt.Errorf("the ready-made setup %q of %q is none of the added installers", id, p)
		}
	}
	for _, f := range a.Files {
		if t, _, ok := strings.Cut(f.Path, "/"); ok && tops[strings.ToLower(t)] {
			return fmt.Errorf("%q is in an added setup's folder", f.Path)
		}
	}
	return nil
}

// ErrMultiPartText is the refusal of an archive in parts.
const ErrMultiPartText = "VaporOS takes an archive in one file. Unpack it on your computer and add the folder instead."

var (
	idRe  = regexp.MustCompile(`^a[a-z2-7]{10}$`)
	keyRe = regexp.MustCompile(`^(a[a-z2-7]{10})(?:-([1-9][0-9]{0,2}))?$`)
	// installerRe is what cmd's command line takes unquoted: no %, &, ^,
	// comma or semicolon.
	installerRe = regexp.MustCompile(`^[A-Za-z0-9 ._()+\[\]~'-]{1,128}$`)
	// partRes are the names of an archive's second and later parts.
	partRes = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\.part0*([2-9]|[1-9]\d+)\.rar$`),
		regexp.MustCompile(`(?i)\.r\d\d$`),
		regexp.MustCompile(`(?i)\.\d{3}$`),
		regexp.MustCompile(`(?i)\.z\d\d$`),
	}
	binPartRe = regexp.MustCompile(`^(.+)-\d+\.bin$`)
)

// ValidID reports whether s is an app id.
func ValidID(s string) bool { return idRe.MatchString(s) }

// ValidKey reports whether s is a shortcut key an app may have: its id,
// or <id>-<n> with n 1–999.
func ValidKey(s string) bool { return keyRe.MatchString(s) }

// keyID is the id a valid key belongs to.
func keyID(key string) string {
	if m := keyRe.FindStringSubmatch(key); m != nil {
		return m[1]
	}
	return ""
}

// CleanName trims a name a person typed and checks it.
func CleanName(s string) (string, error) {
	s = strings.TrimSpace(s)
	if err := checkName(s); err != nil {
		return "", err
	}
	return s, nil
}

func checkName(s string) error {
	switch {
	case s == "":
		return errors.New("the name is empty")
	case !utf8.ValidString(s):
		return errors.New("the name is not UTF-8")
	case utf8.RuneCountInString(s) > MaxNameRunes:
		return fmt.Errorf("the name is longer than %d characters", MaxNameRunes)
	case len(s) > MaxNameBytes:
		return fmt.Errorf("the name is longer than %d bytes", MaxNameBytes)
	case strings.ContainsFunc(s, unicode.IsControl):
		return errors.New("the name holds a control character")
	case strings.TrimSpace(s) != s:
		return errors.New("the name starts or ends with a space")
	}
	return nil
}

// validComponent is the rule for one component of any path in an app:
// what Windows can open and Wine can find, with the leading dot kept for
// VaporOS's own names.
func validComponent(c string) bool {
	if c == "" || len(c) > MaxComponent || !utf8.ValidString(c) {
		return false
	}
	if c[0] == '.' || strings.HasSuffix(c, " ") || strings.HasSuffix(c, ".") {
		return false
	}
	return !strings.ContainsFunc(c, func(r rune) bool {
		return unicode.IsControl(r) || strings.ContainsRune(`\/:*?"<>|`, r)
	})
}

// checkRel checks a relative, slash-separated path of at most depth
// components, each following validComponent.
func checkRel(p string, depth int) error {
	switch {
	case p == "":
		return errors.New("empty path")
	case len(p) > MaxPathBytes:
		return fmt.Errorf("path longer than %d bytes", MaxPathBytes)
	}
	parts := strings.Split(p, "/")
	if len(parts) > depth {
		return fmt.Errorf("%q is more than %d folders deep", p, depth)
	}
	for _, c := range parts {
		if !validComponent(c) {
			return fmt.Errorf("%q: the name %q is not allowed", p, c)
		}
	}
	return nil
}

func checkFile(p string, depth int) error {
	if err := checkRel(p, depth); err != nil {
		return err
	}
	if hasSuffixFold(p, ".vos-part") {
		return fmt.Errorf("%q ends in .vos-part", p)
	}
	return nil
}

// CheckUploadPath checks the path of an uploaded file.
func CheckUploadPath(p string) error { return checkFile(p, MaxUploadDepth) }

// CheckEntryPath checks the path of a file or folder in a zip, without a
// folder's trailing slash.
func CheckEntryPath(p string) error { return checkFile(p, MaxEntryDepth) }

// CheckInstallerPath checks the installer's path: an upload's path whose
// every component also goes unquoted onto cmd's command line, naming an
// .exe or .msi.
func CheckInstallerPath(p string) error {
	if err := CheckUploadPath(p); err != nil {
		return err
	}
	for _, c := range strings.Split(p, "/") {
		if !installerRe.MatchString(c) {
			return fmt.Errorf("the installer's path %q holds a character cmd would misread", p)
		}
	}
	if !IsInstaller(p) {
		return fmt.Errorf("%q is not an .exe or .msi", p)
	}
	return nil
}

// IsInstaller reports whether p names an .exe or .msi, case aside.
func IsInstaller(p string) bool { return hasSuffixFold(p, ".exe") || hasSuffixFold(p, ".msi") }

// IsMSI reports whether p names an .msi, case aside.
func IsMSI(p string) bool { return hasSuffixFold(p, ".msi") }

// IsExe reports whether p names an .exe, case aside.
func IsExe(p string) bool { return hasSuffixFold(p, ".exe") }

// IsZip reports whether p names a .zip, case aside.
func IsZip(p string) bool { return hasSuffixFold(p, ".zip") }

// archiveExts are the archives an app's upload may be, as Go and bsdtar
// read them.
var archiveExts = []string{".zip", ".7z", ".rar", ".iso"}

// IsArchive reports whether p names a .zip, .7z, .rar or .iso, case
// aside.
func IsArchive(p string) bool { return archiveExt(p) != "" }

// archiveExt is p's archive extension in lower case, "" for none.
func archiveExt(p string) string {
	for _, e := range archiveExts {
		if hasSuffixFold(p, e) {
			return e
		}
	}
	return ""
}

// IsMultiPart reports whether name is one part of an archive in several
// files, other than the first of a .partN.rar set.
func IsMultiPart(name string) bool {
	for _, re := range partRes {
		if re.MatchString(name) {
			return true
		}
	}
	return false
}

// underFiles says p is files/ or in it.
func underFiles(p string) bool { return p == filesDir || strings.HasPrefix(p, filesDir+"/") }

// CheckTarget checks a program the tile may start: an .exe relative to
// the root, under pfx/drive_c/ (outside Wine's own windows/) or files/;
// a setup's (installs) never under files/, which holds the setup.
func CheckTarget(p string, installs bool) error {
	if err := checkRel(p, MaxTargetDepth); err != nil {
		return err
	}
	l := strings.ToLower(p)
	switch {
	case !IsExe(p):
		return fmt.Errorf("%q is not an .exe", p)
	case strings.HasPrefix(l, "pfx/drive_c/windows/"):
		return fmt.Errorf("%q is part of Wine", p)
	case !strings.HasPrefix(p, "pfx/drive_c/") && !strings.HasPrefix(p, "files/"):
		return fmt.Errorf("%q is not under pfx/drive_c/ or files/", p)
	case installs && underFiles(p):
		return fmt.Errorf("%q is part of the setup, not what it installed", p)
	}
	return nil
}

// CheckWorkdir checks the folder a program starts in, relative to the
// root; "" is the program's own folder. A setup's is never files/.
func CheckWorkdir(p string, installs bool) error {
	if p == "" {
		return nil
	}
	if installs && underFiles(p) {
		return fmt.Errorf("%q is part of the setup, not what it installed", p)
	}
	return checkRel(p, MaxTargetDepth)
}

// CheckArgs checks the words a program gets as its arguments.
func CheckArgs(args []string) error {
	if len(args) > MaxArgs {
		return fmt.Errorf("more than %d arguments", MaxArgs)
	}
	for _, a := range args {
		switch {
		case a == "" || len(a) > MaxArgBytes:
			return fmt.Errorf("an argument must be 1 to %d bytes", MaxArgBytes)
		case !utf8.ValidString(a) || strings.ContainsFunc(a, func(r rune) bool {
			return r == '"' || r == '%' || unicode.IsControl(r)
		}):
			return fmt.Errorf("the argument %q holds \", %% or a control character", a)
		}
	}
	return nil
}

// foldKey is a path as Wine looks it up: case aside.
func foldKey(p string) string { return strings.ToLower(p) }

func hasSuffixFold(s, suffix string) bool {
	return len(s) >= len(suffix) && strings.EqualFold(s[len(s)-len(suffix):], suffix)
}

// CheckFiles checks a source's files and its installer: the rules for
// each path, their number and size, that no two are the same or one a
// folder of another case aside, and what the source holds.
func CheckFiles(source string, files []File, installer string) error {
	if len(files) == 0 || len(files) > MaxFiles {
		return fmt.Errorf("1 to %d files", MaxFiles)
	}
	var total int64
	seen := map[string]bool{}
	dirs := map[string]bool{}
	exes := 0
	for _, f := range files {
		if err := CheckUploadPath(f.Path); err != nil {
			return err
		}
		if f.Size < 0 || f.Size > MaxTotalBytes {
			return fmt.Errorf("%q: bad size %d", f.Path, f.Size)
		}
		if total += f.Size; total > MaxTotalBytes {
			return errors.New("the files are larger than 1 TiB in all")
		}
		k := foldKey(f.Path)
		if seen[k] || dirs[k] {
			return fmt.Errorf("%q is there twice, or is a folder too", f.Path)
		}
		seen[k] = true
		for d := path.Dir(k); d != "."; d = path.Dir(d) {
			if seen[d] {
				return fmt.Errorf("%q is in a folder that is also a file", f.Path)
			}
			dirs[d] = true
		}
		if IsExe(f.Path) {
			exes++
		}
	}
	switch source {
	case SourceInstaller:
		if !seen[foldKey(installer)] || !containsPath(files, installer) {
			return fmt.Errorf("the installer %q is none of the files", installer)
		}
		return CheckInstallerPath(installer)
	case SourceExe:
		if len(files) != 1 || exes != 1 {
			return errors.New("an .exe source is one .exe")
		}
	case SourceArchive, SourceInstallerArchive:
		if err := checkArchive(source, files); err != nil {
			return err
		}
	case SourceFolder:
		if exes == 0 {
			return errors.New("the folder holds no .exe")
		}
	default:
		return fmt.Errorf("unknown source %q", source)
	}
	if installer != "" {
		return errors.New("only an installer source names an installer")
	}
	return nil
}

// checkArchive checks an archive source's one file: at the top, a .zip,
// .7z, .rar or .iso, and not a part of a set.
func checkArchive(source string, files []File) error {
	if len(files) != 1 {
		return errors.New("an archive source is one archive")
	}
	name := files[0].Path
	switch {
	case strings.Contains(name, "/"):
		return fmt.Errorf("the archive %q is in a folder", name)
	case IsMultiPart(name):
		return errors.New(ErrMultiPartText)
	case !IsArchive(name):
		return fmt.Errorf("%q is not a .zip, .7z, .rar or .iso", name)
	case source == SourceInstallerArchive && foldKey(name) == setupDir:
		return fmt.Errorf("the archive may not be named %q", name)
	}
	return nil
}

func containsPath(files []File, p string) bool {
	for _, f := range files {
		if f.Path == p {
			return true
		}
	}
	return false
}

// RankInstallers lists the installers among files, best first: the
// .exe and .msi files whose path cmd takes (for an installer's archive,
// those in setup/, at most MaxSetupDepth deep), shallowest first, then
// a name starting with setup, then install, then others, autorun and
// launcher last, then the most -N.bin parts beside it (GOG's main setup
// before its DLCs'), then the largest, then the path's byte order. At
// most MaxInstallers, and MaxInstallersBytes as JSON.
func RankInstallers(source string, files []File) []string {
	parts := map[string]int{}
	for _, f := range files {
		base := strings.ToLower(path.Base(f.Path))
		if m := binPartRe.FindStringSubmatch(base); m != nil {
			parts[path.Dir(f.Path)+"\x00"+m[1]]++
		}
	}
	type ranked struct {
		path                string
		depth, class, parts int
		size                int64
	}
	var list []ranked
	for _, f := range files {
		if !IsInstaller(f.Path) || CheckInstallerPath(f.Path) != nil {
			continue
		}
		depth := strings.Count(f.Path, "/") + 1
		if source == SourceInstallerArchive && (!strings.HasPrefix(f.Path, setupDir+"/") || depth > MaxSetupDepth) {
			continue
		}
		base := strings.ToLower(path.Base(f.Path))
		stem := base[:strings.LastIndexByte(base, '.')]
		list = append(list, ranked{path: f.Path, depth: depth, class: installerClass(base),
			parts: parts[path.Dir(f.Path)+"\x00"+stem], size: f.Size})
	}
	slices.SortFunc(list, func(a, b ranked) int {
		return cmp.Or(cmp.Compare(a.depth, b.depth), cmp.Compare(a.class, b.class), cmp.Compare(b.parts, a.parts),
			cmp.Compare(b.size, a.size), strings.Compare(a.path, b.path))
	})
	out := []string{}
	for _, r := range list {
		out = append(out, r.path)
	}
	return capInstallers(out)
}

// installerClass orders an installer by its lower-case name: setup
// first, then install, then any other, autorun and launcher last.
func installerClass(base string) int {
	switch {
	case strings.HasPrefix(base, "setup"):
		return 0
	case strings.HasPrefix(base, "install"):
		return 1
	case strings.HasPrefix(base, "autorun"), strings.HasPrefix(base, "launcher"):
		return 3
	}
	return 2
}

// capInstallers drops installers from the end until the list fits.
func capInstallers(list []string) []string {
	if len(list) > MaxInstallers {
		list = list[:MaxInstallers]
	}
	for len(list) > 0 {
		if b, _ := json.Marshal(list); len(b) <= MaxInstallersBytes {
			break
		}
		list = list[:len(list)-1]
	}
	return list
}

// checkInstallers checks an app's installers against its source and
// state (docs/CONTRACTS.md "Apps", Record).
func (a *App) checkInstallers() error {
	if len(a.Installers) > MaxInstallers {
		return fmt.Errorf("more than %d installers", MaxInstallers)
	}
	if b, _ := json.Marshal(a.Installers); len(b) > MaxInstallersBytes {
		return fmt.Errorf("the installers take more than %d bytes", MaxInstallersBytes)
	}
	seen := map[string]bool{}
	for _, p := range a.Installers {
		if err := CheckInstallerPath(p); err != nil {
			return err
		}
		if seen[foldKey(p)] {
			return fmt.Errorf("the installer %q is there twice", p)
		}
		seen[foldKey(p)] = true
	}
	listed := slices.Contains(a.Installers, a.Installer)
	switch a.Source {
	case SourceInstaller:
		for _, p := range a.Installers {
			if !containsPath(a.Files, p) && !containsPath(a.Added, p) {
				return fmt.Errorf("the installer %q is none of the files", p)
			}
		}
		if !listed {
			return fmt.Errorf("the installer %q is not among the installers", a.Installer)
		}
	case SourceInstallerArchive:
		for _, p := range a.Installers {
			if containsPath(a.Added, p) {
				continue
			}
			if !strings.HasPrefix(p, setupDir+"/") || strings.Count(p, "/")+1 > MaxSetupDepth {
				return fmt.Errorf("the installer %q is not in the archive's setup/", p)
			}
		}
		if a.State == StateReady {
			if !listed {
				return fmt.Errorf("the installer %q is not among the installers", a.Installer)
			}
		} else if a.Installer != "" || len(a.Installers) > 0 {
			return fmt.Errorf("a %s archive has no installer yet", a.State)
		}
	default:
		if a.Installer != "" || len(a.Installers) > 0 {
			return fmt.Errorf("a %s source has no installer", a.Source)
		}
	}
	return nil
}
