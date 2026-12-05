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
       vos apps verify --files-root R
       vos apps fetch --files-root R
       vos apps scan --root R [--check REL]
       vos apps cls-fix --root R --watch PID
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
	cliIdle    = prioritizeIdle // verify's priority, for the whole process
	// The commands' own time limits, inside vosd's (unpackLimit,
	// verifyLimit, 60 s, 60 s, 30 min), so they clean up and answer before
	// vosd stops them.
	unpackTime = func(size int64) time.Duration { return unpackLimit(size) - time.Minute }
	verifyTime = func(size int64) time.Duration { return verifyLimit(size) - time.Minute }
	// verifyAgain is how long verify waits to judge the files place once
	// more after files it could not read: a USB drive's mount can outlive
	// the drive for a moment.
	verifyAgain = 2 * time.Second
	scanTime    = 50 * time.Second
	purgeTime   = 30*time.Minute - time.Minute
)

// Reserve is what a drive keeps free under Apps: store.ExtReserve on the
// system drive, 1 GiB on a game drive.
func Reserve(system bool) int64 {
	if system {
		return store.ExtReserve
	}
	return 1 << 30
}

// CLI is `vos apps unpack|installers|verify|fetch|scan|purge`, which vosd runs
// as vapor, `vos apps cls-fix`, which the launch hook starts as vapor, and
// `vos apps bsdtar`, unpack's sandboxed re-exec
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
	var watch int
	switch args[0] {
	case "unpack":
		fs.StringVar(&filesRoot, "files-root", "", "the folder that holds the app's files/")
		fs.StringVar(&archive, "archive", "", "the archive, relative to files/ (--archive=REL)")
	case "installers", "verify", "fetch":
		fs.StringVar(&filesRoot, "files-root", "", "the folder that holds the app's files/")
	case "cls-fix":
		fs.StringVar(&root, "root", "", "the app's root")
		fs.IntVar(&watch, "watch", 0, "the install run's pid")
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

	// unpack, installers and verify judge the files' place, scan and
	// cls-fix the root's.
	byFiles := args[0] != "scan" && args[0] != "cls-fix"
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
	case "fetch":
		fail = CodeFetchFailed
		if a.Adding == nil || len(a.Adding.Files) != 1 || ReadyByID(a.Adding.Ready) == nil {
			return usage("%s has no ready-made setup this VaporOS knows being added", a.ID)
		}
	case "verify", "cls-fix":
		fail = CodeVerifyFailed
		if !a.Installs() {
			return usage("%s has no installer", a.ID)
		}
		if args[0] == "cls-fix" && watch <= 1 {
			return usage("--watch must be the install run's pid")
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
	case args[0] == "verify":
		cliIdle()
		ctx, cancel := context.WithTimeout(ctx, verifyTime(verifyBytes(a)))
		defer cancel()
		res, err := verifyFiles(ctx, p, stderr)
		if err != nil {
			return refused(gone(a, locate, err), CodeVerifyFailed)
		}
		if res.unread > 0 {
			// Files it could not read are damaged only while the place holds.
			if err := lostDuringCheck(ctx, a, locate, res.unread); err != nil {
				return refused(err, CodeVerifyFailed)
			}
		}
		printLine(stdout, res)
	case args[0] == "fetch":
		ctx, cancel := context.WithTimeout(ctx, fetchTime)
		defer cancel()
		if err := fetchReady(ctx, p, ReadyByID(a.Adding.Ready), a.Adding.Files[0].Path, stderr); err != nil {
			return refused(gone(a, locate, err), CodeFetchFailed)
		}
		printLine(stdout, struct{}{})
	case args[0] == "cls-fix":
		if err := clsFix(ctx, p, watch); err != nil {
			fmt.Fprintf(stderr, "vos apps cls-fix: %v\n", err)
			return 1
		}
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

// lostDuringCheck is the files place's refusal when it no longer holds
// after a check that could not read n files, judged at once and again
// after verifyAgain; nil while it holds.
func lostDuringCheck(ctx context.Context, a *App, locate func([]gamedrive.Mount, *App) (gamedrive.Mount, error), n int) error {
	cause := fmt.Errorf("%d files could not be read", n)
	for try := 0; try < 2; try++ {
		if try > 0 {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(verifyAgain):
			}
		}
		if err := gone(a, locate, cause); err != cause {
			return err
		}
	}
	return nil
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
