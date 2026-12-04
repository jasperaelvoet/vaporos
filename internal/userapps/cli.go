package userapps

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/extensions/store"
	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

const cliUsage = `usage: vos apps unpack --files-root R --archive=REL
       vos apps installers --files-root R
       vos apps scan --root R [--check REL]
       vos apps purge --dir D`

// The codes the vos apps commands refuse with, besides the app error
// codes (ErrBadArchive, ErrNoSpace, ErrUnpackFailed, ErrScanFailed) and
// the drive's (CodeNotConnected, CodeFilesMissing).
const (
	CodeNotAProgram = "not-a-program" // scan --check: REL is no program the tile may start
	CodePurgeFailed = "purge-failed"
)

// JobRefused is a vos apps command's line on stdout when it refuses.
type JobRefused struct {
	Refused string `json:"refused"`
}

// jobError is a refusal with the code the command prints.
type jobError struct {
	code string
	err  error
}

func (e *jobError) Error() string { return e.code + ": " + e.err.Error() }
func (e *jobError) Unwrap() error { return e.err }

func jobFail(code string, format string, args ...any) error {
	return &jobError{code: code, err: fmt.Errorf(format, args...)}
}

// jobCode is err's code, fallback when it carries none.
func jobCode(err error, fallback string) string {
	var je *jobError
	if errors.As(err, &je) {
		return je.code
	}
	if c := gamedrive.CodeOf(err); c == gamedrive.CodeNotConnected || c == gamedrive.CodeFilesMissing {
		return c
	}
	return fallback
}

// Seams for tests.
var (
	cliGeteuid = os.Geteuid
	cliMounts  = gamedrive.ReadMounts
	// The commands' own time limits, inside vosd's (unpackLimit, 60 s,
	// 60 s, 30 min), so they clean up and answer before vosd stops them.
	unpackTime = func(size int64) time.Duration { return unpackLimit(size) - time.Minute }
	scanTime   = 50 * time.Second
	purgeTime  = 30*time.Minute - time.Minute
)

// Reserve is what a drive keeps free under Apps: store.ExtReserve on the
// system drive, 1 GiB on a game drive.
func Reserve(system bool) int64 {
	if system {
		return store.ExtReserve
	}
	return 1 << 30
}

// CLI is `vos apps unpack|installers|scan|purge`, which vosd runs as
// vapor, and `vos apps bsdtar`, unpack's sandboxed re-exec
// (docs/CONTRACTS.md "Binary" and "Apps"): root never reads an archive,
// a .lnk or a prefix's tree.
func CLI(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	return runCLI(ctx, args, os.Stdout, os.Stderr)
}

func runCLI(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, cliUsage)
		return 2
	}
	if args[0] == "bsdtar" {
		// The sandboxed re-exec: it never writes to stderr.
		if len(args) > 2 || len(args) == 2 && args[1] != "--zip" {
			return 2
		}
		return bsdtarMain(len(args) == 2)
	}
	if cliGeteuid() == 0 {
		fmt.Fprintf(stderr, "vos apps %s runs as vapor, not as root.\n", args[0])
		return 2
	}
	fs := flag.NewFlagSet("vos apps "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	var root, filesRoot, archive, check, dir string
	switch args[0] {
	case "unpack":
		fs.StringVar(&filesRoot, "files-root", "", "the folder that holds the app's files/")
		fs.StringVar(&archive, "archive", "", "the archive, relative to files/ (--archive=REL)")
	case "installers":
		fs.StringVar(&filesRoot, "files-root", "", "the folder that holds the app's files/")
	case "scan":
		fs.StringVar(&root, "root", "", "the app's root")
		fs.StringVar(&check, "check", "", "judge only this program, relative to the root")
	case "purge":
		fs.StringVar(&dir, "dir", "", "the trash folder to delete")
	default:
		fmt.Fprintln(stderr, cliUsage)
		return 2
	}
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() > 0 {
		fmt.Fprintln(stderr, cliUsage)
		return 2
	}
	usage := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "vos apps %s: %s\n", args[0], fmt.Sprintf(format, a...))
		return 2
	}
	refused := func(err error, fallback string) int {
		fmt.Fprintf(stderr, "vos apps %s: %v\n", args[0], err)
		printLine(stdout, JobRefused{Refused: jobCode(err, fallback)})
		return 1
	}

	if args[0] == "purge" {
		if dir == "" || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
			return usage("--dir must be an absolute, clean path")
		}
		p, name, ok := trashPlace(dir)
		if !ok {
			return usage("%s is no trash folder in an apps/ folder", dir)
		}
		ctx, cancel := context.WithTimeout(ctx, purgeTime)
		defer cancel()
		if err := purge(ctx, p, name); err != nil {
			return refused(err, CodePurgeFailed)
		}
		printLine(stdout, struct{}{})
		return 0
	}

	// unpack and installers judge the files' place, scan the root's.
	byFiles := args[0] != "scan"
	at := root
	if byFiles {
		at = filesRoot
		if args[0] == "unpack" && !slices.ContainsFunc(args[1:], func(a string) bool {
			return strings.HasPrefix(a, "--archive=") || strings.HasPrefix(a, "-archive=")
		}) {
			return usage("give the archive as --archive=REL")
		}
	}
	if at == "" || !filepath.IsAbs(at) || filepath.Clean(at) != at {
		return usage("the root must be an absolute, clean path")
	}
	a, err := cliApp(at, byFiles)
	if err != nil {
		return usage("%v", err)
	}
	fail := ErrScanFailed
	switch args[0] {
	case "unpack":
		fail = ErrUnpackFailed
		if !a.Unpacks() || len(a.Files) != 1 || a.Files[0].Path != archive {
			return usage("--archive %q is not the app's archive", archive)
		}
	case "installers":
		fail = ErrUnpackFailed
		if a.Source != SourceInstallerArchive {
			return usage("%s has no installer's archive", a.ID)
		}
	}
	if check != "" {
		fail = CodeNotAProgram
	}
	ms, err := cliMounts()
	if err != nil {
		return refused(err, fail)
	}
	locate, place := Locate, a.Place
	if byFiles {
		locate, place = LocateFiles, a.FilesPlace
	}
	if _, err := locate(ms, a); err != nil {
		return refused(err, fail)
	}
	p, err := place()
	if err != nil {
		return refused(err, fail)
	}

	switch {
	case args[0] == "unpack":
		prioritize()
		ctx, cancel := context.WithTimeout(ctx, unpackTime(a.Files[0].Size))
		defer cancel()
		res, err := unpack(ctx, p, archive, a.Source == SourceInstallerArchive, stderr)
		if err != nil {
			return refused(gone(a, locate, err), ErrUnpackFailed)
		}
		if a.Source == SourceInstallerArchive {
			res.Installers = nonNil(res.Installers)
		}
		printLine(stdout, res)
	case args[0] == "installers":
		ctx, cancel := context.WithTimeout(ctx, scanTime)
		defer cancel()
		res, err := listInstallers(ctx, p)
		if err != nil {
			return refused(gone(a, locate, err), ErrUnpackFailed)
		}
		printLine(stdout, res)
	case check != "":
		c, err := checkProgram(p, check, a.Installs())
		if err != nil {
			return refused(err, CodeNotAProgram)
		}
		printLine(stdout, CheckResult{Candidate: c})
	default:
		ctx, cancel := context.WithTimeout(ctx, scanTime)
		defer cancel()
		res, err := scan(ctx, a, p)
		if err != nil {
			return refused(err, ErrScanFailed)
		}
		printLine(stdout, res)
	}
	return 0
}

// gone is the drive's refusal in place of err when a's place stopped
// being usable during the command (CONTRACTS Apps "Unpack": before or
// during it), whatever err's code: a drive pulled mid-read can look like
// a damaged archive.
func gone(a *App, locate func([]gamedrive.Mount, *App) (gamedrive.Mount, error), err error) error {
	ms, merr := cliMounts()
	if merr != nil {
		return err
	}
	if _, lerr := locate(ms, a); lerr != nil {
		if c := gamedrive.CodeOf(lerr); c == CodeNotConnected || c == CodeFilesMissing {
			return fmt.Errorf("%w (after: %v)", lerr, err)
		}
	}
	return err
}

// cliApp is the app apps.json records at root: its root, or with
// byFiles the folder that holds its files/.
func cliApp(root string, byFiles bool) (*App, error) {
	r, err := Load(config.AppsFile())
	if err != nil {
		return nil, fmt.Errorf("reading apps.json: %w", err)
	}
	for _, a := range r.Apps {
		if (byFiles && a.FilesRoot() == root) || (!byFiles && a.Root() == root) {
			return a, nil
		}
	}
	return nil, fmt.Errorf("apps.json records no app at %s", root)
}

func printLine(w io.Writer, v any) {
	b, _ := json.Marshal(v)
	fmt.Fprintln(w, string(b))
}
