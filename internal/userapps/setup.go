package userapps

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
	"github.com/jasperaelvoet/vaporos/internal/gamerfs"
)

// SetupRequest is POST /apps/{id}/setup's body: the setup's files, their
// paths relative to it, and the installer among them that runs; or ready,
// the id of a ready-made setup VaporOS downloads, and nothing else.
type SetupRequest struct {
	Files     []File `json:"files"`
	Installer string `json:"installer"`
	Ready     string `json:"ready"`
}

// SetupIn is req as the record holds it in the folder top (an
// AddedName): the rules of an installer source in the request's own
// paths first, then each path beneath top, and the installer chosen (the
// best ranked when req names none).
func SetupIn(req SetupRequest, top string) (files []File, inst string, err error) {
	inst = req.Installer
	list := RankInstallers(SourceInstaller, req.Files)
	switch {
	case inst != "" && !slices.Contains(list, inst):
		if err := CheckFiles(SourceInstaller, req.Files, inst); err != nil {
			return nil, "", err
		}
		return nil, "", fmt.Errorf("%q is not an installer VaporOS can run", inst)
	case len(list) == 0:
		if len(req.Files) == 0 {
			return nil, "", fmt.Errorf("1 to %d files", MaxFiles)
		}
		return nil, "", errors.New("no installer: none of the files is an .exe or .msi VaporOS can run")
	case inst == "":
		inst = list[0]
	}
	if err := CheckFiles(SourceInstaller, req.Files, inst); err != nil {
		return nil, "", err
	}
	for _, f := range req.Files {
		// One folder deeper once it is in top.
		if strings.Count(f.Path, "/")+2 > MaxUploadDepth {
			return nil, "", fmt.Errorf("%q is more than %d folders deep", f.Path, MaxUploadDepth-1)
		}
		files = append(files, File{Path: top + "/" + f.Path, Size: f.Size})
	}
	return files, top + "/" + inst, nil
}

// withInstallers is list with more after it, as far as the record's
// limits take them.
func withInstallers(list []string, more ...string) []string {
	return capInstallers(append(slices.Clone(list), more...))
}

// AddSetup begins a setup added to app id (docs/CONTRACTS.md "Apps",
// Adding a setup): it records the files it will receive, in a new
// added-<n>/ folder of the app's files, and makes their folders.
func (s *Service) AddSetup(id string, req SetupRequest) (*App, error) {
	ms, merr := s.mounts()
	s.mu.Lock()
	var a *App
	_, err := s.change(func(r *Record) error {
		x := r.Find(id)
		switch {
		case x == nil:
			return &apiError{404, map[string]any{"error": "no such app"}}
		case !x.Installs():
			return badRequest("%s has no installer: only an app that installs takes a setup", x.Name)
		case x.State != StateReady:
			return refuse(409, "not-ready")
		case x.Adding != nil:
			return refuse(409, "adding")
		}
		if req.Ready != "" {
			rd := ReadyByID(req.Ready)
			switch {
			case len(req.Files) > 0 || req.Installer != "":
				return badRequest("a ready-made setup comes with no files")
			case rd == nil:
				return badRequest("%q is no ready-made setup", req.Ready)
			}
			req.Files, req.Installer = []File{{Path: rd.File, Size: rd.Size}}, rd.File
		}
		// The rules first, in a folder that stands for the one chosen below.
		files, inst, err := SetupIn(req, AddedName(MaxAdded))
		if err != nil {
			return badRequest("%v", err)
		}
		if len(x.Added)+len(files) > MaxFiles {
			return badRequest("%s has too many added files", x.Name)
		}
		if len(withInstallers(x.Installers, inst)) != len(x.Installers)+1 {
			return badRequest("%s has too many installers", x.Name)
		}
		if st := s.states[id]; st != nil && st.op != "" {
			return refuse(409, "busy")
		}
		if merr != nil {
			return merr
		}
		if _, err := LocateFiles(ms, x); err != nil {
			if code := gamedrive.CodeOf(err); code == CodeNotConnected || code == CodeFilesMissing {
				return refuse(409, code)
			}
			return err
		}
		receiving, lack := s.uploadsLocked(r, x.FilesDisk)
		if receiving >= maxReceiving {
			return refuse(409, "too-many")
		}
		fp, err := x.FilesPlace()
		if err != nil {
			return err
		}
		free, err := s.free(fp.Base)
		if err != nil {
			return refuse(409, CodeNotConnected)
		}
		var total int64
		for _, f := range files {
			total += f.Size
		}
		room := max(int64(min(free, 1<<62))-Reserve(fp.System), 0)
		if need := total + lack; need > room {
			return &apiError{507, map[string]any{"code": ErrNoSpace, "need": need, "free": room, "disk": x.FilesDisk}}
		}
		top := ""
		for n := 1; n <= MaxAdded && top == ""; n++ {
			name := AddedName(n)
			if x.usesTop(name) {
				continue
			}
			// A folder a cancelled setup left behind is not written into.
			if err := gamerfs.StatDir(fp.Base, filesRel(fp, name)); errors.Is(err, fs.ErrNotExist) {
				top = name
			}
		}
		if top == "" {
			return badRequest("%s has taken every setup it can", x.Name)
		}
		files, inst, err = SetupIn(req, top)
		if err != nil {
			return badRequest("%v", err)
		}
		x.Adding = &Adding{Files: files, Installer: inst, Created: Timestamp(s.now()), Ready: req.Ready}
		if err := x.Validate(); err != nil {
			return badRequest("%v", err)
		}
		a = x.Clone()
		return nil
	})
	if errors.Is(err, ErrTooLarge) {
		err = refuse(409, "too-many")
	}
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	st := s.state(id)
	st.op = "setup"
	st.addReceived, st.fetchErr = nil, ""
	if a.Adding.Ready == "" {
		st.addReceived = make([]int64, len(a.Adding.Files))
	}
	s.mu.Unlock()

	if err := s.makeAdding(a); err != nil {
		log.Printf("apps: %s: making the added setup's folders: %v", id, err)
		s.dropAdding(id, a)
		s.end(id)
		return nil, fmt.Errorf("making the setup's folders: %w", err)
	}
	if a.Adding.Ready == "" {
		s.end(id)
		return a, nil
	}
	// A ready-made setup: the op goes on as its download.
	s.mu.Lock()
	st.op, st.job = "fetch", &Job{Kind: "fetch"}
	s.mu.Unlock()
	s.changed()
	s.background(func(ctx context.Context) { s.fetchSetup(ctx, id) })
	return a, nil
}

// fetchSetup downloads the ready-made setup being added to app id (its
// op "fetch" held) and adds it once it is there and is the file the list
// names. A download that fails is said on the setup (GET /apps,
// adding.error) until it is tried again or cancelled; vosd's stop, a
// cancel, a removal or a drive that is not there leave nothing said, so
// it goes on at the next start or when the drive is back.
func (s *Service) fetchSetup(ctx context.Context, id string) {
	ctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	s.mu.Lock()
	st := s.state(id)
	st.stop, st.done, st.fetchErr = stop, done, ""
	var a *App
	if r, err := s.load(); err == nil {
		if x := r.Find(id); x != nil {
			a = x.Clone()
		}
	}
	s.mu.Unlock()
	failed := func(code string) {
		s.mu.Lock()
		st.fetchErr = code
		s.mu.Unlock()
	}
	defer func() {
		stop()
		s.mu.Lock()
		if st.done == done {
			st.stop, st.done = nil, nil
		}
		s.mu.Unlock()
		s.end(id)
		close(done)
	}()
	if a == nil || a.Adding == nil || a.Adding.Ready == "" {
		return
	}
	if ReadyByID(a.Adding.Ready) == nil {
		// A list that no longer has it: nothing to download.
		log.Printf("apps: %s: this VaporOS has no ready-made setup %q; dropping it", id, a.Adding.Ready)
		s.dropAdding(id, a)
		return
	}
	ms, err := s.mounts()
	if err == nil {
		_, err = LocateFiles(ms, a)
	}
	if err != nil {
		log.Printf("apps: %s: the download of %s waits for its drive: %v", id, a.Adding.Ready, err)
		return
	}
	err = s.runJob(ctx, "fetch", fetchLimit, []string{"fetch", "--files-root", a.FilesRoot()}, nil, s.jobProgress(id))
	if err != nil {
		code := refusedCode(err)
		log.Printf("apps: %s: downloading %s: %v", id, a.Adding.Ready, err)
		switch {
		case ctx.Err() != nil || code == CodeNotConnected || code == CodeFilesMissing:
		case code == CodeMismatch || code == ErrNoSpace:
			failed(code)
		default:
			failed(CodeFetchFailed)
		}
		return
	}
	s.mu.Lock()
	st.op, st.job, st.addReceived = "finish", nil, nil
	s.mu.Unlock()
	if _, err := s.finishSetup(id, a, st); err != nil {
		log.Printf("apps: %s: adding %s: %v", id, a.Adding.Ready, err)
		if ctx.Err() == nil {
			failed(CodeFetchFailed)
		}
	}
}

// RetrySetup downloads the ready-made setup being added to app id again,
// from what the box has of it (POST /apps/{id}/setup/fetch).
func (s *Service) RetrySetup(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load()
	if err != nil {
		return err
	}
	a := r.Find(id)
	switch {
	case a == nil:
		return &apiError{404, map[string]any{"error": "no such app"}}
	case a.Adding == nil || a.Adding.Ready == "":
		return refuse(409, "no-setup")
	case !s.begin(id, "fetch"):
		return refuse(409, "busy")
	}
	st := s.states[id]
	st.job, st.fetchErr = &Job{Kind: "fetch"}, ""
	s.background(func(ctx context.Context) { s.fetchSetup(ctx, id) })
	return nil
}

// makeAdding makes the folders of the setup being added to a, and each
// of its empty files complete.
func (s *Service) makeAdding(a *App) error {
	fp, err := a.FilesPlace()
	if err != nil {
		return err
	}
	for _, f := range a.Adding.Files {
		rel := filesRel(fp, f.Path)
		if err := gamerfs.MkdirAll(fp.Base, path.Dir(rel), 0o755, s.uid, s.gid); err != nil {
			return err
		}
		if f.Size == 0 {
			if err := gamerfs.WriteFile(fp.Base, rel, nil, 0o644, s.uid, s.gid, gamerfs.DirPerm(0o755)); err != nil {
				return err
			}
		}
	}
	return nil
}

// dropAdding forgets the setup being added to app id (a is the app with
// it) and deletes what its files left on a drive that is there: each
// file, its part, then their folders, deepest first. The app keeps the
// rest.
func (s *Service) dropAdding(id string, a *App) {
	s.mu.Lock()
	_, err := s.change(func(r *Record) error {
		if x := r.Find(id); x != nil {
			x.Adding = nil
		}
		return nil
	})
	if st := s.states[id]; st != nil {
		st.addReceived = nil
	}
	s.mu.Unlock()
	if err != nil {
		log.Printf("apps: %s: %v", id, err)
		return
	}
	ms, err := s.mounts()
	if err != nil {
		return
	}
	if _, err := LocateFiles(ms, a); err != nil {
		return // its drive is away: the folder stays, and no setup takes its name
	}
	fp, err := a.FilesPlace()
	if err != nil {
		return
	}
	gone := func(what string, err error) {
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("apps: %s: deleting %s: %v", id, what, err)
		}
	}
	dirs := map[string]bool{}
	for _, f := range a.Adding.Files {
		rel := filesRel(fp, f.Path)
		gone(f.Path, gamerfs.Remove(fp.Base, rel))
		gone(f.Path+partSuffix, gamerfs.Remove(fp.Base, rel+partSuffix))
		for d := path.Dir(f.Path); d != "."; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	list := make([]string, 0, len(dirs))
	for d := range dirs {
		list = append(list, d)
	}
	slices.SortFunc(list, func(x, y string) int {
		return cmp.Or(cmp.Compare(strings.Count(y, "/"), strings.Count(x, "/")), strings.Compare(x, y))
	})
	for _, d := range list {
		gone(d, gamerfs.RemoveDir(fp.Base, filesRel(fp, d)))
	}
}

// FinishSetup ends the upload of the setup being added to app id: its
// files join the app's, its installer becomes the one the tile runs, and
// the app is in phase install. An app with no setup being added is
// answered as it is.
func (s *Service) FinishSetup(id string) (*App, error) {
	s.mu.Lock()
	r, err := s.load()
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	a := r.Find(id)
	if a == nil {
		s.mu.Unlock()
		return nil, &apiError{404, map[string]any{"error": "no such app"}}
	}
	// A ready-made setup is added by its download alone.
	if a.Adding == nil || a.Adding.Ready != "" {
		s.mu.Unlock()
		return a.Clone(), nil
	}
	if !s.begin(id, "finish") {
		s.mu.Unlock()
		return nil, refuse(409, "busy")
	}
	st := s.states[id]
	s.mu.Unlock()
	out, err := s.finishSetup(id, a.Clone(), st)
	s.end(id)
	return out, err
}

// finishSetup is FinishSetup's work on a, with the app's op held: the
// caller ends it.
func (s *Service) finishSetup(id string, a *App, st *appState) (*App, error) {
	if err := s.complete(id, a, true, st); err != nil {
		s.mu.Lock()
		st.addReceived = nil // read from the drive again next time
		s.mu.Unlock()
		return nil, err
	}
	s.mu.Lock()
	var out *App
	_, err := s.change(func(r *Record) error {
		x := r.Find(id)
		if x == nil {
			return &apiError{404, map[string]any{"error": "no such app"}}
		}
		ad := x.Adding
		if ad == nil {
			out = x.Clone()
			return nil
		}
		var bytes int64
		for _, f := range ad.Files {
			bytes += f.Size
		}
		more := []string{ad.Installer}
		for _, p := range RankInstallers(SourceInstaller, ad.Files) {
			if p != ad.Installer {
				more = append(more, p)
			}
		}
		x.Added = append(x.Added, ad.Files...)
		x.Installers = withInstallers(x.Installers, more...)
		x.Installer, x.Adding = ad.Installer, nil
		x.Phase, x.Error = PhaseInstall, ""
		if ad.Ready != "" {
			if x.Ready == nil {
				x.Ready = map[string]string{}
			}
			x.Ready[ad.Installer] = ad.Ready
		}
		if x.Split() {
			x.FilesUsed += bytes
		} else {
			x.Used += bytes
		}
		if err := x.Validate(); err != nil {
			return err
		}
		out = x.Clone()
		return nil
	})
	if err == nil {
		st.addReceived = nil
	}
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CancelSetup drops the setup being added to app id and deletes what it
// received (DELETE /apps/{id}/setup).
func (s *Service) CancelSetup(id string) error {
	var st *appState
	var a *App
	for stopped := false; ; stopped = true {
		s.mu.Lock()
		r, err := s.load()
		if err != nil {
			s.mu.Unlock()
			return err
		}
		a = r.Find(id)
		switch {
		case a == nil:
			s.mu.Unlock()
			return &apiError{404, map[string]any{"error": "no such app"}}
		case a.Adding == nil:
			s.mu.Unlock()
			return refuse(409, "no-setup")
		}
		if s.begin(id, "setup") {
			st = s.states[id]
			st.fetchErr = ""
			a = a.Clone()
			s.mu.Unlock()
			break
		}
		// A ready-made setup's download is stopped first.
		cur := s.states[id]
		if stopped || cur.op != "fetch" || cur.stop == nil {
			s.mu.Unlock()
			return refuse(409, "busy")
		}
		stop, done := cur.stop, cur.done
		s.mu.Unlock()
		stop()
		select {
		case <-done:
		case <-time.After(removeWait):
		}
	}
	st.up.Lock() // a chunk under way ends first
	st.up.Unlock()
	s.dropAdding(id, a)
	s.end(id)
	return nil
}

// repairAdding makes, at start, the folders again of each setup an add
// cut short: vosd recorded it and stopped before they were made.
func (s *Service) repairAdding(ms []gamedrive.Mount) {
	s.mu.Lock()
	r, err := s.load()
	var list []*App
	if err == nil {
		for _, a := range r.Apps {
			if a.Adding != nil && s.begin(a.ID, "setup") {
				list = append(list, a.Clone())
			}
		}
	}
	s.mu.Unlock()
	for _, a := range list {
		if _, err := LocateFiles(ms, a); err == nil {
			if err := s.makeAdding(a); err != nil {
				log.Printf("apps: %s: making the added setup's folders again: %v", a.ID, err)
			}
		}
		s.end(a.ID)
	}
}

// collectAdding drops each setup being added that received nothing for 7
// days, as collect removes an app: the app stays.
func (s *Service) collectAdding(ms []gamedrive.Mount) {
	s.mu.Lock()
	r, err := s.load()
	var list []*App
	if err == nil {
		for _, a := range r.Apps {
			if a.Adding != nil && (s.states[a.ID] == nil || s.states[a.ID].op == "") {
				list = append(list, a.Clone())
			}
		}
	}
	s.mu.Unlock()
	for _, a := range list {
		if !s.abandoned(ms, a, a.Adding.Created, a.Adding.Files) {
			continue
		}
		log.Printf("apps: %s: its added setup received nothing for %v; dropping it", a.ID, abandonAfter)
		if err := s.CancelSetup(a.ID); err != nil {
			log.Printf("apps: %s: %v", a.ID, err)
		}
	}
}
