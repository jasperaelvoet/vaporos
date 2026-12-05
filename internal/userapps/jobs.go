package userapps

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
	"github.com/jasperaelvoet/vaporos/internal/sysd"
)

// A job's output limits: its result is one JSON line, and any vapor
// process can write into the pipes of a job running as vapor, so vosd
// never keeps or logs without bound.
const (
	maxJobOutput   = 1 << 20
	maxJobLogLines = 100
)

var errJobOutput = errors.New("output past its limit")

// cappedBuffer keeps a job's stdout up to maxJobOutput; past that the job
// failed.
type cappedBuffer struct {
	b    bytes.Buffer
	over bool
	stop func() // kills the job's process group once it is past the limit
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.over || c.b.Len()+len(p) > maxJobOutput {
		if !c.over && c.stop != nil {
			c.stop()
		}
		c.over = true
		return 0, errJobOutput
	}
	return c.b.Write(p)
}

// runVos runs `vos apps <args>` as vapor: its stdout back, each stderr
// line to progress (and the log, at most maxJobLogLines of them).
func runVos(ctx context.Context, args []string, progress func(line []byte)) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := sysd.GamerCommand(ctx, vosBinary, append([]string{"apps"}, args...)...)
	out := &cappedBuffer{stop: cancel}
	cmd.Stdout = out
	pr, pw := io.Pipe()
	cmd.Stderr = pw
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		logStderr(pr, args[0], progress)
		_, _ = io.Copy(io.Discard, pr)
	}()
	err := cmd.Run()
	pw.Close()
	wg.Wait()
	if out.over {
		return nil, fmt.Errorf("vos apps %s: %w (%d bytes)", args[0], errJobOutput, maxJobOutput)
	}
	return out.b.Bytes(), err
}

// logStderr hands a job's progress lines to progress and logs the others,
// up to maxJobLogLines.
func logStderr(r io.Reader, name string, progress func(line []byte)) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 4096), 64<<10)
	logged := 0
	for sc.Scan() {
		line := sc.Bytes()
		if progress != nil && bytes.HasPrefix(line, []byte("{")) {
			progress(line)
			continue
		}
		switch logged++; {
		case logged <= maxJobLogLines:
			log.Printf("apps: vos apps %s: %s", name, line)
		case logged == maxJobLogLines+1:
			log.Printf("apps: vos apps %s: further output dropped", name)
		}
	}
}

// jobRefusal is a vos apps command's refusal with a code vosd knows.
type jobRefusal struct{ code string }

func (e *jobRefusal) Error() string { return "refused: " + e.code }

// refusedCode is err's known code, "" for any other failure.
func refusedCode(err error) string {
	var r *jobRefusal
	if errors.As(err, &r) {
		return r.code
	}
	return ""
}

// The codes each command may refuse with (docs/CONTRACTS.md "Binary").
var jobCodes = map[string][]string{
	"unpack":     {ErrBadArchive, ErrNoSpace, ErrUnpackFailed, ErrUDFDisc, ErrMultiPart, CodeNotConnected, CodeFilesMissing},
	"installers": {ErrUnpackFailed, CodeNotConnected, CodeFilesMissing},
	"verify":     {CodeVerifyFailed, CodeNotConnected, CodeFilesMissing},
	"fetch":      {CodeFetchFailed, CodeMismatch, ErrNoSpace, CodeNotConnected, CodeFilesMissing},
	"scan":       {ErrScanFailed, CodeNotConnected, CodeFilesMissing},
	"check":      {CodeNotAProgram, CodeNotConnected, CodeFilesMissing},
	"purge":      {CodePurgeFailed, CodeNotConnected},
}

// runJob runs one vos apps command within limit, counting it as busy, and
// decodes its last stdout line into v (nil: none wanted). kind names the
// codes it may refuse with.
func (s *Service) runJob(ctx context.Context, kind string, limit time.Duration, args []string, v any, progress func([]byte)) error {
	s.mu.Lock()
	s.jobs++
	run := s.run
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.jobs--
		s.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	out, err := run(ctx, args, progress)
	line := lastLine(out)
	if err != nil {
		var r JobRefused
		if json.Unmarshal(line, &r) == nil && r.Refused != "" {
			if slices.Contains(jobCodes[kind], r.Refused) {
				return &jobRefusal{r.Refused}
			}
			return fmt.Errorf("vos apps %s refused with %q", args[0], r.Refused)
		}
		return fmt.Errorf("vos apps %s: %w", strings.Join(args, " "), err)
	}
	if v != nil {
		if err := json.Unmarshal(line, v); err != nil {
			return fmt.Errorf("vos apps %s: %q: %w", args[0], line, err)
		}
	}
	return nil
}

func lastLine(b []byte) []byte {
	b = bytes.TrimSpace(b)
	if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
		b = b[i+1:]
	}
	return bytes.TrimSpace(b)
}

// scanApp runs `vos apps scan` for a.
func (s *Service) scanApp(ctx context.Context, a *App) (*ScanResult, error) {
	var res ScanResult
	err := s.runJob(ctx, "scan", scanLimit, []string{"scan", "--root", a.Root()}, &res, nil)
	if err != nil {
		return nil, err
	}
	return &res, nil
}

// checkTarget runs `vos apps scan --check rel` for a: the program a
// person typed, spelled as on the drive.
func (s *Service) checkTarget(ctx context.Context, a *App, rel string) (*Candidate, error) {
	var res CheckResult
	err := s.runJob(ctx, "check", scanLimit, []string{"scan", "--root", a.Root(), "--check", rel}, &res, nil)
	if err != nil {
		return nil, err
	}
	if res.Candidate == nil {
		return nil, &jobRefusal{CodeNotAProgram}
	}
	return res.Candidate, nil
}

// purgeDir deletes the trash folder name in the place's apps/ folder as
// vapor.
func (s *Service) purgeDir(ctx context.Context, folder gamedrive.Place, name string) error {
	return s.runJob(ctx, "purge", purgeLimit, []string{"purge", "--dir", path.Join(folder.Dir(), name)}, nil, nil)
}
