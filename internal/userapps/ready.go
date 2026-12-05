package userapps

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"regexp"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
	"github.com/jasperaelvoet/vaporos/internal/gamerfs"
)

// Ready is a ready-made setup (docs/CONTRACTS.md "Apps", Ready-made
// setups): a vendor's installer VaporOS downloads for an installed app,
// from a fixed URL, and takes only with the size and SHA-256 written
// here. Args make it install without asking.
type Ready struct {
	ID     string
	Name   string
	About  string
	File   string
	URL    string
	Size   int64
	SHA256 string
	Args   []string
}

// burn is how a WiX bundle installs with its progress and no question.
var burn = []string{"/install", "/passive", "/norestart"}

// readyList is the list, in the order the control center shows it. Each
// was seen to install under CachyOS Proton before it came here. The
// Visual Studio Build Tools are not: under Proton their bootstrapper
// refuses the signature of its own installer package (0x80096004) and
// exits 0 with nothing installed.
var readyList = []Ready{
	{
		ID: "dotnet-desktop-8", Name: ".NET Desktop Runtime 8", About: "For an app that asks for .NET 8 or the .NET Desktop Runtime 8.",
		File:   "windowsdesktop-runtime-8.0.34-win-x64.exe",
		URL:    "https://builds.dotnet.microsoft.com/dotnet/WindowsDesktop/8.0.34/windowsdesktop-runtime-8.0.34-win-x64.exe",
		Size:   58431296,
		SHA256: "37aa8a02acc1973ddd7e3de993a02007ccef26b48fa35b09d087fa8ab4602795",
		Args:   burn,
	},
	{
		ID: "dotnet-desktop-10", Name: ".NET Desktop Runtime 10", About: "For an app that asks for .NET 10 or the .NET Desktop Runtime 10.",
		File:   "windowsdesktop-runtime-10.0.15-win-x64.exe",
		URL:    "https://builds.dotnet.microsoft.com/dotnet/WindowsDesktop/10.0.15/windowsdesktop-runtime-10.0.15-win-x64.exe",
		Size:   60066584,
		SHA256: "e61b030c1673edfa3c0844502eff83198c46af9e7df70dfc6e2efc5b11ea513a",
		Args:   burn,
	},
	{
		ID: "vcredist-x64", Name: "Visual C++ 2015–2022 (64-bit)", About: "Microsoft's own Visual C++ libraries, for a 64-bit app that misses MSVCP140 or VCRUNTIME140.",
		File:   "VC_redist.x64.exe",
		URL:    "https://download.visualstudio.microsoft.com/download/pr/e9604e21-4b79-4096-a4b3-1b63d4b55b4d/CC0FF0EB1DC3F5188AE6300FAEF32BF5BEEBA4BDD6E8E445A9184072096B713B/VC_redist.x64.exe",
		Size:   25635768,
		SHA256: "cc0ff0eb1dc3f5188ae6300faef32bf5beeba4bdd6e8e445a9184072096b713b",
		Args:   burn,
	},
	{
		ID: "vcredist-x86", Name: "Visual C++ 2015–2022 (32-bit)", About: "The same libraries for a 32-bit app.",
		File:   "VC_redist.x86.exe",
		URL:    "https://download.visualstudio.microsoft.com/download/pr/e9604e21-4b79-4096-a4b3-1b63d4b55b4d/0C09F2611660441084CE0DF425C51C11E147E6447963C3690F97E0B25C55ED64/VC_redist.x86.exe",
		Size:   13953392,
		SHA256: "0c09f2611660441084ce0df425c51c11e147e6447963c3690f97e0b25c55ed64",
		Args:   burn,
	},
	{
		ID: "webview2", Name: "Microsoft Edge WebView2 Runtime", About: "For a launcher or an app that shows its pages with WebView2.",
		File:   "MicrosoftEdgeWebView2RuntimeInstallerX64.exe",
		URL:    "https://msedge.sf.dl.delivery.mp.microsoft.com/filestreamingservice/files/c9f98371-ad68-4ab8-b2d1-35c992a924bd/MicrosoftEdgeWebView2RuntimeInstallerX64.exe",
		Size:   294666976,
		SHA256: "e5b687c6ac28691e4d367f2f697e702f387cac7d41c3eacb28a81af1661ad81b",
		Args:   []string{"/silent", "/install"},
	},
}

var (
	readyIDRe = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	// readyArgRe is an argument cmd's command line takes as it is.
	readyArgRe = regexp.MustCompile(`^/[a-z]{1,32}$`)
)

// ReadyByID is the list's entry id, nil for none.
func ReadyByID(id string) *Ready {
	for i := range readyList {
		if readyList[i].ID == id {
			return &readyList[i]
		}
	}
	return nil
}

// check holds the list to what the rest relies on.
func (r *Ready) check() error {
	sum, err := hex.DecodeString(r.SHA256)
	switch {
	case !readyIDRe.MatchString(r.ID) || len(r.ID) > 40:
		return fmt.Errorf("bad id %q", r.ID)
	case r.Name == "" || r.About == "":
		return fmt.Errorf("%s: no name or no words", r.ID)
	case CheckInstallerPath(r.File) != nil || !IsInstaller(r.File) || IsMSI(r.File):
		return fmt.Errorf("%s: %q is no .exe the tile can run", r.ID, r.File)
	case len(r.URL) < 9 || r.URL[:8] != "https://":
		return fmt.Errorf("%s: its URL is not https", r.ID)
	case r.Size <= 0 || r.Size > readyMax:
		return fmt.Errorf("%s: bad size %d", r.ID, r.Size)
	case err != nil || len(sum) != sha256.Size:
		return fmt.Errorf("%s: bad SHA-256", r.ID)
	}
	for _, a := range r.Args {
		if !readyArgRe.MatchString(a) {
			return fmt.Errorf("%s: argument %q", r.ID, a)
		}
	}
	return nil
}

// readyArgs is what the install run adds after a's installer: the
// arguments of the ready-made setup it came from, nil for any other.
func readyArgs(a *App) []string {
	if r := ReadyByID(a.Ready[a.Installer]); r != nil && containsPath(a.Added, a.Installer) {
		return r.Args
	}
	return nil
}

// The codes `vos apps fetch` refuses with, besides the drive's.
const (
	CodeFetchFailed = "fetch-failed" // the download did not come through
	CodeMismatch    = "mismatch"     // what came is not the file the list names
)

const (
	readyMax = 1 << 30
	// fetchTime is the command's own limit, inside vosd's fetchLimit.
	fetchTime = fetchLimit - time.Minute
)

// fetchLimit is a download's time limit as vosd gives it.
const fetchLimit = 2 * time.Hour

// Seams for tests.
var (
	fetchClient = func() *http.Client {
		return &http.Client{
			Transport: &http.Transport{
				Proxy:                 nil,
				TLSHandshakeTimeout:   20 * time.Second,
				ResponseHeaderTimeout: 30 * time.Second,
				ForceAttemptHTTP2:     true,
			},
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return errors.New("too many redirects")
				}
				if req.URL.Scheme != "https" {
					return fmt.Errorf("a redirect to %s", req.URL.Scheme)
				}
				return nil
			},
		}
	}
	// fetchStall ends a download that brought nothing for this long.
	fetchStall = time.Minute
	fetchEvery = 500 * time.Millisecond
)

// fetchReady downloads r into rel's .vos-part beneath p (the files
// place), going on from what the part holds, and checks the whole of it
// against r's size and SHA-256. A part that is all there is only checked.
// It leaves the rename to vosd, never makes a folder, and deletes a file
// that is not r's.
func fetchReady(ctx context.Context, p gamedrive.Place, r *Ready, rel string, progress io.Writer) error {
	final := filesRel(p, rel)
	part := final + partSuffix
	say := func(n int64) { printLine(progress, UnpackProgress{Bytes: n, Total: r.Size}) }
	if n, err := fileSize(p.Base, final); err == nil {
		// vosd completed it before: nothing to fetch.
		if n != r.Size {
			return jobFail(CodeMismatch, "%s is %d bytes, not %d", rel, n, r.Size)
		}
		say(n)
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := gamerfs.OpenWriteAt(p.Base, part, 0o644, -1, -1, gamerfs.NoMkdir())
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	have := fi.Size()
	if have > r.Size {
		if err := f.Truncate(0); err != nil {
			return err
		}
		have = 0
	}
	say(have)
	if have < r.Size {
		if free, err := hookFree(p.Base); err == nil && int64(min(free, 1<<62)) < Reserve(p.System)+r.Size-have {
			return jobFail(ErrNoSpace, "%d bytes free on %s, less than %d kept free and the %d still to come", free, p.Name, Reserve(p.System), r.Size-have)
		}
		if err := download(ctx, r, f, have, say); err != nil {
			return err
		}
		if err := f.Sync(); err != nil {
			return err
		}
	}
	rf, err := gamerfs.Open(p.Base, part)
	if err != nil {
		return err
	}
	defer rf.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(rf, r.Size+1))
	if err != nil {
		return err
	}
	if n != r.Size || hex.EncodeToString(h.Sum(nil)) != r.SHA256 {
		// Not the file the list names: nothing of it stays.
		_ = f.Truncate(0)
		_ = gamerfs.Remove(p.Base, part)
		return jobFail(CodeMismatch, "%s does not have the SHA-256 VaporOS knows it by", r.File)
	}
	return nil
}

// download writes r's bytes from have on into f. A server that answers
// with another size than r's holds another file: mismatch, before a byte
// of it is kept.
func download(ctx context.Context, r *Ready, f interface {
	io.WriterAt
	Truncate(int64) error
}, have int64, say func(int64)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "VaporOS")
	if have > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(have, 10)+"-")
	}
	res, err := fetchClient().Do(req)
	if err != nil {
		return jobFail(CodeFetchFailed, "%v", err)
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusOK:
		if res.ContentLength >= 0 && res.ContentLength != r.Size {
			return jobFail(CodeMismatch, "%s is %d bytes there, not %d", r.File, res.ContentLength, r.Size)
		}
		// The whole file, whatever was asked for.
		if have > 0 {
			if err := f.Truncate(0); err != nil {
				return err
			}
			have = 0
		}
	case res.StatusCode == http.StatusPartialContent && have > 0:
		want := fmt.Sprintf("bytes %d-%d/%d", have, r.Size-1, r.Size)
		if got := res.Header.Get("Content-Range"); got != want {
			return jobFail(CodeMismatch, "%s answered the range %q, not %q", r.File, got, want)
		}
	case res.StatusCode == http.StatusRequestedRangeNotSatisfiable && have > 0:
		// The file there is shorter than what was kept.
		_ = f.Truncate(0)
		return jobFail(CodeMismatch, "%s is shorter there than %d bytes", r.File, have)
	default:
		return jobFail(CodeFetchFailed, "%s answered %s", r.File, res.Status)
	}
	// A download that stalls ends; one that goes on may take its time.
	var last atomic.Int64
	last.Store(time.Now().UnixNano())
	stall := fetchStall
	go func() {
		t := time.NewTicker(stall / 4)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if time.Since(time.Unix(0, last.Load())) > stall {
					cancel()
					return
				}
			}
		}
	}()
	buf := make([]byte, 1<<20)
	told := time.Now()
	for have < r.Size {
		n, err := res.Body.Read(buf[:min(int64(len(buf)), r.Size-have)])
		if n > 0 {
			if _, werr := f.WriteAt(buf[:n], have); werr != nil {
				return werr
			}
			have += int64(n)
			last.Store(time.Now().UnixNano())
			if time.Since(told) >= fetchEvery {
				told = time.Now()
				say(have)
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return jobFail(CodeFetchFailed, "%v", err)
		}
	}
	if have != r.Size {
		return jobFail(CodeFetchFailed, "%s ended at %d of %d bytes", r.File, have, r.Size)
	}
	say(have)
	return nil
}
