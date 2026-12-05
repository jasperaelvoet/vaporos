package userapps

import (
	"context"
	"errors"
	"log"
	"mime"
	"net/http"
	"path"
	"slices"
	"strconv"
	"time"

	"github.com/jasperaelvoet/vaporos/internal/api"
)

// Routes registers /apps* (docs/CONTRACTS.md "HTTP API"); the daemon
// registers them on an installed system only.
func (s *Service) Routes(srv *api.Server) { s.register(srv) }

// router is *api.Server's Handle, which tests serve from a plain mux.
type router interface {
	Handle(method, path string, access api.Access, h http.HandlerFunc)
}

func (s *Service) register(srv router) {
	srv.Handle("GET", "/apps", api.Authed, s.handleGet)
	srv.Handle("POST", "/apps", api.Authed, s.handleAdd)
	srv.Handle("POST", "/apps/restart-steam", api.Authed, s.handleRestartSteam)
	srv.Handle("PUT", "/apps/{id}/files/{n}", api.Authed, s.handleChunk)
	srv.Handle("POST", "/apps/{id}/finish", api.Authed, s.handleFinish)
	srv.Handle("POST", "/apps/{id}/setup", api.Authed, s.handleSetup)
	srv.Handle("PUT", "/apps/{id}/setup/files/{n}", api.Authed, s.handleSetupChunk)
	srv.Handle("POST", "/apps/{id}/setup/finish", api.Authed, s.handleSetupFinish)
	srv.Handle("POST", "/apps/{id}/setup/fetch", api.Authed, s.handleSetupFetch)
	srv.Handle("DELETE", "/apps/{id}/setup", api.Authed, s.handleSetupCancel)
	srv.Handle("PUT", "/apps/{id}", api.Authed, s.handleChange)
	srv.Handle("POST", "/apps/{id}/scan", api.Authed, s.handleScan)
	srv.Handle("POST", "/apps/{id}/verify", api.Authed, s.handleVerify)
	srv.Handle("POST", "/apps/{id}/start", api.Authed, s.handleStart)
	srv.Handle("POST", "/apps/{id}/readd", api.Authed, s.handleReadd)
	srv.Handle("DELETE", "/apps/{id}", api.Authed, s.handleRemove)
}

// fail answers err: a refusal with its body, 503 while apps.json cannot
// be read, else 500.
func (s *Service) fail(w http.ResponseWriter, r *http.Request, err error) {
	var ae *apiError
	switch {
	case errors.As(err, &ae):
		api.WriteJSON(w, ae.status, ae.body)
	case errors.Is(err, errUnreadable):
		api.Error(w, http.StatusServiceUnavailable, "VaporOS can't read its list of apps")
	default:
		log.Printf("apps: %s %s: %v", r.Method, r.URL.Path, err)
		api.Error(w, http.StatusInternalServerError, "%v", err)
	}
}

// answerApp answers the app id as GET /apps lists it.
func (s *Service) answerApp(w http.ResponseWriter, r *http.Request, status int, id string) {
	s.changed()
	d, err := s.Document()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	for _, x := range d.Apps {
		if x.ID == id {
			api.WriteJSON(w, status, x)
			return
		}
	}
	api.Error(w, http.StatusNotFound, "no such app")
}

// localOnly refuses an upload from beyond the local network, whatever
// web.allow_public says.
func localOnly(w http.ResponseWriter, r *http.Request) bool {
	if api.LocalSource(r) {
		return true
	}
	api.Error(w, http.StatusForbidden, "apps are added only from the local network")
	return false
}

func (s *Service) handleGet(w http.ResponseWriter, r *http.Request) {
	d, err := s.Document()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	local := api.LocalSource(r)
	d.Local = &local
	api.WriteJSON(w, http.StatusOK, d)
}

func (s *Service) handleAdd(w http.ResponseWriter, r *http.Request) {
	if !localOnly(w, r) {
		return
	}
	var req AddRequest
	if err := api.ReadJSON(r, &req); err != nil {
		api.Error(w, http.StatusBadRequest, "%v", err)
		return
	}
	a, err := s.Add(req)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.answerApp(w, r, http.StatusCreated, a.ID)
}

func (s *Service) handleChunk(w http.ResponseWriter, r *http.Request) { s.serveChunk(w, r, false) }

func (s *Service) handleSetupChunk(w http.ResponseWriter, r *http.Request) { s.serveChunk(w, r, true) }

func (s *Service) handleSetup(w http.ResponseWriter, r *http.Request) {
	if !localOnly(w, r) {
		return
	}
	var req SetupRequest
	if err := api.ReadJSON(r, &req); err != nil {
		api.Error(w, http.StatusBadRequest, "%v", err)
		return
	}
	a, err := s.AddSetup(r.PathValue("id"), req)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.answerApp(w, r, http.StatusCreated, a.ID)
}

func (s *Service) handleSetupFinish(w http.ResponseWriter, r *http.Request) {
	a, err := s.FinishSetup(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.answerApp(w, r, http.StatusOK, a.ID)
}

func (s *Service) handleSetupFetch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.RetrySetup(id); err != nil {
		s.fail(w, r, err)
		return
	}
	s.answerApp(w, r, http.StatusOK, id)
}

func (s *Service) handleSetupCancel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.CancelSetup(id); err != nil {
		s.fail(w, r, err)
		return
	}
	s.answerApp(w, r, http.StatusOK, id)
}

// serveChunk is PUT /apps/{id}/files/{n} and, for the setup being added,
// PUT /apps/{id}/setup/files/{n}.
func (s *Service) serveChunk(w http.ResponseWriter, r *http.Request, setup bool) {
	if !localOnly(w, r) {
		return
	}
	if ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || ct != "application/octet-stream" {
		api.Error(w, http.StatusUnsupportedMediaType, "send the bytes as application/octet-stream")
		return
	}
	if r.ContentLength > maxChunk {
		api.Error(w, http.StatusRequestEntityTooLarge, "a chunk is at most 16 MiB")
		return
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 0 {
		api.Error(w, http.StatusNotFound, "no such file")
		return
	}
	offset, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil || offset < 0 {
		api.Error(w, http.StatusBadRequest, "offset must be the bytes already received")
		return
	}
	// A stalled body must not hold the app's upload lock, which Remove and
	// Finish wait for; net/http resets the deadline for the next request.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(chunkReadTimeout))
	got, err := s.chunk(r.PathValue("id"), setup, n, offset, http.MaxBytesReader(w, r.Body, maxChunk))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	api.WriteJSON(w, http.StatusOK, map[string]int64{"received": got})
}

func (s *Service) handleFinish(w http.ResponseWriter, r *http.Request) {
	a, err := s.Finish(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.answerApp(w, r, http.StatusOK, a.ID)
}

// ChangeRequest is PUT /apps/{id}'s body: what it leaves out stays.
type ChangeRequest struct {
	Name      *string   `json:"name"`
	Target    *string   `json:"target"`
	Workdir   *string   `json:"workdir"`
	Args      *[]string `json:"args"`
	Phase     *string   `json:"phase"`
	Installer *string   `json:"installer"`
}

func (s *Service) handleChange(w http.ResponseWriter, r *http.Request) {
	var req ChangeRequest
	if err := api.ReadJSON(r, &req); err != nil {
		api.Error(w, http.StatusBadRequest, "%v", err)
		return
	}
	id := r.PathValue("id")
	if err := s.Change(r.Context(), id, req); err != nil {
		s.fail(w, r, err)
		return
	}
	s.answerApp(w, r, http.StatusOK, id)
}

// Change renames an app or sets what its tile starts.
func (s *Service) Change(ctx context.Context, id string, req ChangeRequest) error {
	s.mu.Lock()
	r, err := s.load()
	if err != nil {
		s.mu.Unlock()
		return err
	}
	a := r.Find(id)
	if a == nil {
		s.mu.Unlock()
		return &apiError{404, map[string]any{"error": "no such app"}}
	}
	if !s.begin(id, "change") {
		s.mu.Unlock()
		return refuse(409, "busy")
	}
	x := a.Clone()
	s.mu.Unlock()
	due := false // an install run again whose files were never checked
	defer func() {
		s.end(id)
		if due {
			s.mu.Lock()
			ok := s.beginVerify(id)
			s.mu.Unlock()
			if ok {
				s.changed()
				s.background(func(ctx context.Context) { s.verifyApp(ctx, id) })
			}
		}
	}()

	renamed := false
	if req.Name != nil {
		name, err := CleanName(*req.Name)
		if err != nil {
			return badRequest("name: %v", err)
		}
		renamed = name != x.Name
		x.Name = name
	}
	if (req.Target != nil || req.Workdir != nil || req.Args != nil || req.Installer != nil || req.Phase != nil) && x.State != StateReady {
		if req.Installer != nil && !x.Installs() {
			return badRequest("installer: %s has no installer", x.Name)
		}
		if req.Phase != nil && *req.Phase == PhaseInstall && !x.Installs() {
			return badRequest("phase: only an installer runs again")
		}
		// A failed app keeps its error: no phase clears it.
		return refuse(409, "not-ready")
	}
	if req.Installer != nil {
		switch {
		case !x.Installs():
			return badRequest("installer: %s has no installer", x.Name)
		case !slices.Contains(x.Installers, *req.Installer):
			return badRequest("installer: %q is none of its installers", *req.Installer)
		}
		x.Installer = *req.Installer
	}
	if req.Target != nil {
		t := *req.Target
		i := slices.IndexFunc(x.Candidates, func(c Candidate) bool { return c.Target == t })
		switch {
		case t == "":
			x.Target, x.Workdir = "", ""
		case i >= 0:
			c := x.Candidates[i]
			x.Target, x.Workdir = c.Target, c.Workdir
			x.Error = "" // a chosen program is the next step that works
			if req.Args == nil {
				x.Args = nonNil(c.Args)
			}
		default:
			if err := CheckTarget(t, x.Installs()); err != nil {
				return badRequest("target: %v", err)
			}
			c, err := s.checkTarget(ctx, x, t)
			if code := refusedCode(err); code != "" {
				return badRequest("target: %s is no program it can start", t)
			} else if err != nil {
				return err
			}
			x.Target, x.Workdir = c.Target, c.Workdir
			x.Error = ""
			if x.Workdir == "" {
				x.Workdir = path.Dir(c.Target)
			}
			if req.Args == nil {
				x.Args = []string{}
			}
		}
	}
	if req.Workdir != nil {
		if err := CheckWorkdir(*req.Workdir, x.Installs()); err != nil {
			return badRequest("workdir: %v", err)
		}
		x.Workdir = *req.Workdir
	}
	if req.Args != nil {
		args := nonNil(*req.Args)
		if err := CheckArgs(args); err != nil {
			return badRequest("arguments: %v", err)
		}
		x.Args = args
	}
	if req.Phase != nil {
		switch *req.Phase {
		case PhaseInstall:
			if !x.Installs() {
				return badRequest("phase: only an installer runs again")
			}
			x.Phase, x.Error = PhaseInstall, ""
		case PhasePlay:
			x.Phase = PhasePlay
		default:
			return badRequest("phase: %q is none", *req.Phase)
		}
	}
	if err := x.Validate(); err != nil {
		return badRequest("%v", err)
	}
	s.mu.Lock()
	_, err = s.change(func(r *Record) error {
		i := slices.IndexFunc(r.Apps, func(a *App) bool { return a.ID == id })
		if i < 0 {
			return &apiError{404, map[string]any{"error": "no such app"}}
		}
		// Only what this change touches: a job of the app holds the op.
		y := r.Apps[i]
		y.Name, y.Target, y.Workdir, y.Args, y.Phase, y.Error = x.Name, x.Target, x.Workdir, x.Args, x.Phase, x.Error
		y.Installer = x.Installer
		due = verifyDue(y)
		return nil
	})
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if renamed {
		s.steam("an app was renamed")
	}
	return nil
}

func (s *Service) handleScan(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	prep, running := readPrepared(), s.runningApps()
	s.mu.Lock()
	rec, err := s.load()
	if err != nil {
		s.mu.Unlock()
		s.fail(w, r, err)
		return
	}
	a := rec.Find(id)
	switch {
	case a == nil:
		err = &apiError{404, map[string]any{"error": "no such app"}}
	case a.State != StateReady:
		err = refuse(409, "not-ready")
	case runs(a.Key, prep, running):
		err = refuse(409, "running")
	case !s.begin(id, "scan"):
		err = refuse(409, "busy")
	default:
		s.states[id].job = &Job{Kind: "scan"}
	}
	s.mu.Unlock()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.changed()
	if _, err := s.scanAndPick(s.base, id, scanAgain); err != nil {
		s.fail(w, r, err)
		return
	}
	s.answerApp(w, r, http.StatusOK, id)
}

func (s *Service) handleStart(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	rec, err := s.load()
	var a *App
	if err == nil {
		a = rec.Find(id)
	}
	streaming := s.streaming
	s.mu.Unlock()
	switch {
	case err != nil:
		s.fail(w, r, err)
		return
	case a == nil:
		api.Error(w, http.StatusNotFound, "no such app")
		return
	case !streaming():
		s.fail(w, r, refuse(409, "not-streaming"))
		return
	}
	st := steamStatus(a.Key, readSteamJSON(), readPrepared())
	if st.Status != SteamAdded {
		s.fail(w, r, refuse(409, "not-in-steam-yet"))
		return
	}
	if s.gameRunning() {
		s.fail(w, r, refuse(409, "game-running"))
		return
	}
	url := "steam://rungameid/" + st.GameID
	s.background(func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, launchLimit)
		defer cancel()
		if err := s.launch(ctx, url); err != nil {
			log.Printf("apps: %s: starting its tile: %v", id, err)
		}
	})
	api.WriteJSON(w, http.StatusOK, map[string]bool{"started": true})
}

func (s *Service) handleReadd(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.Readd(id); err != nil {
		s.fail(w, r, err)
		return
	}
	s.answerApp(w, r, http.StatusOK, id)
}

// Readd gives an app whose tile the person deleted in Steam a new key
// ("Add to Steam again"), so a new tile.
func (s *Service) Readd(id string) error {
	taken := s.steamIDs()
	sj, prep := readSteamJSON(), readPrepared()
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
	case steamStatus(a.Key, sj, prep).Status != SteamDeleted:
		err = refuse(409, "not-deleted")
	case !s.begin(id, "readd"):
		err = refuse(409, "busy")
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
		r.Retire(x.Key)
		key, err := ChooseKey(r, id, taken)
		if err != nil {
			return err
		}
		x.Key = key
		return nil
	})
	s.mu.Unlock()
	s.end(id)
	if err != nil {
		return err
	}
	s.steam("an app was added to Steam again")
	return nil
}

func (s *Service) handleRemove(w http.ResponseWriter, r *http.Request) {
	if err := s.Remove(r.PathValue("id")); err != nil {
		s.fail(w, r, err)
		return
	}
	api.OK(w)
}

func (s *Service) handleRestartSteam(w http.ResponseWriter, r *http.Request) {
	if s.gameRunning() {
		s.fail(w, r, refuse(409, "game-running"))
		return
	}
	s.mu.Lock()
	restart := s.restartNow
	s.mu.Unlock()
	ok, err := restart(r.Context(), "a person pressed Restart Steam in Apps")
	if err != nil {
		if s.gameRunning() {
			s.fail(w, r, refuse(409, "game-running"))
			return
		}
		s.fail(w, r, err)
		return
	}
	api.WriteJSON(w, http.StatusOK, map[string]bool{"restarting": ok})
}
