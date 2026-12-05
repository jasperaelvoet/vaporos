package userapps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

// vosd's side of checking an installing app's files (docs/CONTRACTS.md
// "Apps", Checking the files).

const (
	// MaxDamaged and MaxDamagedBytes bound the damaged files recorded.
	MaxDamaged      = 50
	MaxDamagedBytes = 16 << 10
	// CodeVerifyFailed is vos apps verify's own refusal.
	CodeVerifyFailed = "verify-failed"
)

// removeWait is how long a removal waits for the check it stopped.
var removeWait = 10 * time.Second

// verifyLimit is a check's time limit: 2 hours and a minute for each
// started GB of the files, at most 24 hours.
func verifyLimit(size int64) time.Duration {
	gb := (max(size, 0) + 1e9 - 1) / 1e9
	return min(2*time.Hour+time.Duration(gb)*time.Minute, 24*time.Hour)
}

// verifyBytes is what a check of a's files reads at most, as its time
// limit counts it: the uploads with the setups added later, or what an
// installer's archive unpacked.
func verifyBytes(a *App) int64 {
	var n int64
	for _, f := range a.Files {
		n += f.Size
	}
	for _, f := range a.Added {
		n += f.Size
	}
	if a.Source == SourceInstallerArchive {
		u := a.Used
		if a.Split() {
			u = a.FilesUsed
		}
		n = max(n, u)
	}
	return n
}

// HasChecksums reports whether an installer's uploads hold an MD5 list
// the check reads: an .md5 file (case aside) of at most 1 MiB, at most
// maxListDepth folders deep.
func HasChecksums(files []File) bool {
	for _, f := range files {
		if hasSuffixFold(f.Path, ".md5") && strings.Count(f.Path, "/") <= maxListDepth && f.Size <= maxListBytes {
			return true
		}
	}
	return false
}

// CleanDamaged keeps, in their order, the damaged paths a check reported
// that the record takes: each a path below files/ by the rules of Files,
// once, at most MaxDamaged and MaxDamagedBytes.
func CleanDamaged(list []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, p := range list {
		if checkRel(p, MaxTargetDepth) != nil || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	if len(out) > MaxDamaged {
		out = out[:MaxDamaged]
	}
	for len(out) > 0 {
		if b, _ := json.Marshal(out); len(b) <= MaxDamagedBytes {
			break
		}
		out = out[:len(out)-1]
	}
	return out
}

// checkChecked checks an app's checked and damaged.
func (a *App) checkChecked() error {
	switch a.Checked {
	case CheckedNone, CheckedOK, CheckedDamaged, CheckedUnchecked:
	default:
		return fmt.Errorf("unknown checked %q", a.Checked)
	}
	switch {
	case a.Checked != CheckedNone && !a.Installs():
		return fmt.Errorf("a %s source's files are never checked", a.Source)
	case len(a.Damaged) > 0 && a.Checked != CheckedDamaged:
		return errors.New("damaged files without checked damaged")
	case len(a.Damaged) > MaxDamaged:
		return fmt.Errorf("more than %d damaged files", MaxDamaged)
	}
	if b, _ := json.Marshal(a.Damaged); len(b) > MaxDamagedBytes {
		return fmt.Errorf("the damaged files take more than %d bytes", MaxDamagedBytes)
	}
	seen := map[string]bool{}
	for _, p := range a.Damaged {
		if err := checkRel(p, MaxTargetDepth); err != nil {
			return fmt.Errorf("damaged: %w", err)
		}
		if seen[p] {
			return fmt.Errorf("the damaged file %q is there twice", p)
		}
		seen[p] = true
	}
	return nil
}

// verifyDue reports whether a's check is due at vosd's start or a
// drive's return: a ready installing app in phase install never checked.
func verifyDue(a *App) bool {
	return a.State == StateReady && a.Installs() && a.Phase == PhaseInstall && a.Checked == CheckedNone
}

// beginVerify marks id's check running. Under s.mu.
func (s *Service) beginVerify(id string) bool {
	if !s.begin(id, "verify") {
		return false
	}
	s.states[id].job = &Job{Kind: "verify"}
	return true
}

// verifyApp checks app id's files (its op "verify" held) and records
// what the check found. vosd's stop, a removal or the files place's
// judgement leave nothing recorded, so the check runs again.
func (s *Service) verifyApp(ctx context.Context, id string) {
	ctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	s.mu.Lock()
	if st := s.states[id]; st != nil {
		st.stop, st.done = stop, done
	}
	r, err := s.load()
	var a *App
	if err == nil {
		if x := r.Find(id); x != nil {
			a = x.Clone()
		}
	}
	s.mu.Unlock()
	defer func() {
		stop()
		s.mu.Lock()
		if st := s.states[id]; st != nil && st.done == done {
			st.stop, st.done = nil, nil
		}
		s.mu.Unlock()
		s.end(id)
		close(done)
	}()
	if a == nil || !a.Installs() || a.State != StateReady {
		return
	}
	if a.Source == SourceInstaller && !HasChecksums(a.Files) {
		s.recordCheck(id, CheckedUnchecked, nil)
		return
	}
	ms, err := s.mounts()
	if err == nil {
		_, err = LocateFiles(ms, a)
	}
	if err != nil {
		log.Printf("apps: %s: the check of its files waits for its drive: %v", id, err)
		return
	}
	var res VerifyResult
	err = s.runJob(ctx, "verify", verifyLimit(verifyBytes(a)),
		[]string{"verify", "--files-root", a.FilesRoot()}, &res, s.jobProgress(id))
	if err != nil {
		code := refusedCode(err)
		log.Printf("apps: %s: checking its files: %v", id, err)
		if ctx.Err() != nil || code == CodeNotConnected || code == CodeFilesMissing {
			return
		}
		s.recordCheck(id, CheckedUnchecked, nil)
		return
	}
	switch res.Checked {
	case CheckedOK, CheckedUnchecked:
		s.recordCheck(id, res.Checked, nil)
	case CheckedDamaged:
		log.Printf("apps: %s: %d of its files do not match their checksums", id, len(res.Damaged))
		s.recordCheck(id, CheckedDamaged, CleanDamaged(res.Damaged))
	default:
		log.Printf("apps: %s: the check of its files answered %q", id, res.Checked)
		s.recordCheck(id, CheckedUnchecked, nil)
	}
}

// recordCheck records a check's outcome for app id.
func (s *Service) recordCheck(id, checked string, damaged []string) {
	s.mu.Lock()
	_, err := s.change(func(r *Record) error {
		if x := r.Find(id); x != nil && x.Installs() {
			x.Checked, x.Damaged = checked, nonNil(damaged)
		}
		return nil
	})
	s.mu.Unlock()
	if err != nil {
		log.Printf("apps: %s: recording the check of its files: %v", id, err)
	}
}

// jobProgress hands a job's {"bytes","total"} lines to the app's job,
// publishing apps.state at most every progressGap.
func (s *Service) jobProgress(id string) func(line []byte) {
	return func(line []byte) {
		var p UnpackProgress
		if json.Unmarshal(line, &p) != nil {
			return
		}
		s.mu.Lock()
		if st := s.states[id]; st != nil && st.job != nil {
			b, t := p.Bytes, p.Total
			st.job.Bytes, st.job.Total = &b, &t
		}
		tell := s.now().Sub(s.tellAt) >= progressGap
		if tell {
			s.tellAt = s.now()
		}
		s.mu.Unlock()
		if tell {
			s.changed()
		}
	}
}

func (s *Service) handleVerify(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.Verify(id); err != nil {
		s.fail(w, r, err)
		return
	}
	s.answerApp(w, r, http.StatusOK, id)
}

// Verify starts the check of an installing app's files again (POST
// /apps/{id}/verify, "Check files again").
func (s *Service) Verify(id string) error {
	prep, running := readPrepared(), s.runningApps()
	ms, merr := s.mounts()
	s.mu.Lock()
	r, err := s.load()
	if err != nil {
		s.mu.Unlock()
		return err
	}
	a := r.Find(id)
	switch {
	case a == nil:
		err = &apiError{404, map[string]any{"error": "no such app"}}
	case !a.Installs():
		err = badRequest("%s has no installer to check", a.Name)
	case a.State != StateReady:
		err = refuse(409, "not-ready")
	case runs(a.Key, prep, running):
		err = refuse(409, "running")
	case merr != nil:
		err = merr
	}
	if err == nil {
		if _, lerr := LocateFiles(ms, a); lerr != nil {
			err = lerr
			if code := gamedrive.CodeOf(lerr); code == CodeNotConnected || code == CodeFilesMissing {
				err = refuse(409, code)
			}
		}
	}
	// An installer without a list is unchecked at once, with no job.
	quick := err == nil && a.Source == SourceInstaller && !HasChecksums(a.Files)
	if err == nil {
		if quick {
			if st := s.states[id]; st != nil && st.op != "" {
				err = refuse(409, "busy")
			}
		} else if !s.beginVerify(id) {
			err = refuse(409, "busy")
		}
	}
	if err != nil {
		s.mu.Unlock()
		return err
	}
	_, err = s.change(func(r *Record) error {
		x := r.Find(id)
		if x == nil {
			return &apiError{404, map[string]any{"error": "no such app"}}
		}
		x.Checked, x.Damaged = CheckedNone, []string{}
		if quick {
			x.Checked = CheckedUnchecked
		}
		return nil
	})
	if quick {
		s.mu.Unlock()
		if err == nil {
			s.changed()
		}
		return err
	}
	if err != nil {
		st := s.states[id]
		st.op, st.job = "", nil
		s.mu.Unlock()
		s.changed()
		return err
	}
	s.mu.Unlock()
	s.changed()
	s.background(func(ctx context.Context) { s.verifyApp(ctx, id) })
	return nil
}
