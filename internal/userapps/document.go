package userapps

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"time"

	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/extensions"
	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
	"github.com/jasperaelvoet/vaporos/internal/gamerfs"
	"github.com/jasperaelvoet/vaporos/internal/storage/steam"
)

// Document is GET /apps and apps.state (docs/CONTRACTS.md "HTTP API").
type Document struct {
	Apps      []DocApp   `json:"apps"`
	Proton    bool       `json:"proton"`
	Streaming bool       `json:"streaming"`
	Limits    DocLimits  `json:"limits"`
	Places    []DocPlace `json:"places"`
	// Ready is the ready-made setups an installed app can take.
	Ready []DocReady `json:"ready"`
	// Local is GET /apps' alone (apps.state leaves it out): the request
	// came from the local network, where apps may be added.
	Local *bool `json:"local,omitempty"`
}

// DocApp is one app as the page sees it.
type DocApp struct {
	ID         string      `json:"id"`
	Key        string      `json:"key"`
	Name       string      `json:"name"`
	Kind       string      `json:"kind"`
	Source     string      `json:"source"`
	Disk       string      `json:"disk"`
	Drive      DocDrive    `json:"drive"`
	FilesDisk  string      `json:"files_disk"`
	FilesDrive DocDrive    `json:"files_drive"`
	State      string      `json:"state"`
	Phase      string      `json:"phase"`
	Error      string      `json:"error"`
	Files      []DocFile   `json:"files"`
	Bytes      int64       `json:"bytes"`
	Received   int64       `json:"received"`
	Installer  string      `json:"installer"`
	Installers []string    `json:"installers"`
	Checked    string      `json:"checked"`
	Damaged    []string    `json:"damaged"`
	Target     string      `json:"target"`
	Workdir    string      `json:"workdir"`
	Args       []string    `json:"args"`
	Candidates []Candidate `json:"candidates"`
	Used       int64       `json:"used"`
	Steam      DocSteam    `json:"steam"`
	Running    bool        `json:"running"`
	Job        *Job        `json:"job"`
	Adding     *DocAdding  `json:"adding"`
	// Ready is which of its installers are ready-made setups.
	Ready []DocReadyOf `json:"ready"`
}

// DocReadyOf says an installer of an app is the ready-made setup ID.
type DocReadyOf struct {
	Installer string `json:"installer"`
	ID        string `json:"id"`
}

// DocAdding is the setup being added to an app: the folder it goes in,
// its files as the record has them and what each has received.
type DocAdding struct {
	Folder    string    `json:"folder"`
	Files     []DocFile `json:"files"`
	Bytes     int64     `json:"bytes"`
	Received  int64     `json:"received"`
	Installer string    `json:"installer"`
	// Ready is the ready-made setup VaporOS downloads ("" for an upload),
	// Error why its download failed ("" while it has not).
	Ready string `json:"ready"`
	Error string `json:"error"`
}

// DocReady is one ready-made setup of the list.
type DocReady struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	About string `json:"about"`
	File  string `json:"file"`
	Size  int64  `json:"size"`
}

// ReadyList is the list of ready-made setups as the document has it.
func ReadyList() []DocReady {
	out := make([]DocReady, 0, len(readyList))
	for _, r := range readyList {
		out = append(out, DocReady{ID: r.ID, Name: r.Name, About: r.About, File: r.File, Size: r.Size})
	}
	return out
}

type DocDrive struct {
	Label     string `json:"label"`
	Connected bool   `json:"connected"`
}

type DocFile struct {
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	Received int64  `json:"received"`
}

// DocSteam is the tile: pending, added (with its game id, in decimal),
// deleted or off.
type DocSteam struct {
	Status string `json:"status"`
	GameID string `json:"gameid,omitempty"`
}

type DocLimits struct {
	Chunk     int64 `json:"chunk"`
	Files     int   `json:"files"`
	Receiving int   `json:"receiving"`
}

// DocPlace is a drive an app may go on; Free is beyond the reserve.
type DocPlace struct {
	Disk   string `json:"disk"`
	Label  string `json:"label"`
	Free   int64  `json:"free"`
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
}

// The Steam tile's states.
const (
	SteamPending = "pending"
	SteamAdded   = "added"
	SteamDeleted = "deleted"
	SteamOff     = "off"
)

const (
	maxChunk     = 16 << 20
	maxReceiving = 2
	// chunkReadTimeout bounds reading one chunk's body: 16 MiB at about
	// 1.1 Mbit/s.
	chunkReadTimeout = 2 * time.Minute
	// freeStep is the unit places' free is rounded down to, so apps.state
	// does not follow every write on the drive.
	freeStep = 256 << 20
)

// snapshot is what a document is made from, copied under s.mu.
type snapshot struct {
	apps     []*App
	received map[string][]int64
	adding   map[string][]int64 // the same for the setups being added
	jobs     map[string]*Job
	fetchErr map[string]string // why a ready-made setup's download failed
}

func (s *Service) snapshot() (snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load()
	if err != nil {
		return snapshot{}, err
	}
	sn := snapshot{received: map[string][]int64{}, adding: map[string][]int64{}, jobs: map[string]*Job{}, fetchErr: map[string]string{}}
	for _, a := range r.Apps {
		sn.apps = append(sn.apps, a.Clone())
		st := s.states[a.ID]
		if st == nil {
			continue
		}
		if st.received != nil {
			sn.received[a.ID] = slices.Clone(st.received)
		}
		if st.addReceived != nil {
			sn.adding[a.ID] = slices.Clone(st.addReceived)
		}
		if st.job != nil {
			j := *st.job
			sn.jobs[a.ID] = &j
		}
		if st.fetchErr != "" {
			sn.fetchErr[a.ID] = st.fetchErr
		}
	}
	return sn, nil
}

// Document is the whole of Apps as GET /apps answers it.
func (s *Service) Document() (*Document, error) {
	sn, err := s.snapshot()
	if err != nil {
		return nil, err
	}
	ms, err := s.mounts()
	if err != nil {
		log.Printf("apps: mount table: %v", err)
	}
	sj := readSteamJSON()
	prep := readPrepared()
	running := s.runningApps()
	d := &Document{Apps: []DocApp{}, Proton: sj.Proton, Streaming: s.streaming(),
		Limits: DocLimits{Chunk: maxChunk, Files: MaxFiles, Receiving: maxReceiving},
		Places: s.places(ms), Ready: ReadyList()}
	for _, a := range sn.apps {
		// A drive that is not there says nothing of what it holds: nothing
		// is kept, and the next read asks the drive again.
		read := func(rec []int64, setup bool) []int64 {
			files := a.uploading(setup)
			if rec != nil && len(rec) == len(files) {
				return rec
			}
			got, err := s.readReceived(a, files, ms)
			if err != nil {
				return nil
			}
			s.mu.Lock()
			if p := s.state(a.ID).rec(setup); *p == nil {
				*p = slices.Clone(got)
			}
			s.mu.Unlock()
			return got
		}
		rec := sn.received[a.ID]
		if a.State == StateReceiving {
			rec = read(rec, false)
		}
		x := s.docApp(a, ms, rec, sn.jobs[a.ID], sj, prep, running)
		switch ad := a.Adding; {
		case ad == nil:
		case ad.Ready == "":
			x.Adding = docAdding(ad, read(sn.adding[a.ID], true))
		default:
			// A download: what its job last said, else what the drive
			// holds, never kept (the job writes on).
			var rec []int64
			if j := sn.jobs[a.ID]; j != nil && j.Kind == "fetch" && j.Bytes != nil {
				rec = []int64{*j.Bytes}
			} else if got, err := s.readReceived(a, ad.Files, ms); err == nil {
				rec = got
			}
			x.Adding = docAdding(ad, rec)
			x.Adding.Error = sn.fetchErr[a.ID]
		}
		d.Apps = append(d.Apps, x)
	}
	return d, nil
}

func (s *Service) docApp(a *App, ms []gamedrive.Mount, rec []int64, job *Job, sj steamJSON, prep *prepared, running []uint64) DocApp {
	x := DocApp{ID: a.ID, Key: a.Key, Name: a.Name, Kind: a.Kind, Source: a.Source, Disk: a.Disk,
		FilesDisk: a.FilesDisk, State: a.State, Phase: a.Phase, Error: a.Error, Files: []DocFile{},
		Installer: a.Installer, Installers: nonNil(a.Installers), Checked: a.Checked, Damaged: nonNil(a.Damaged), Target: a.Target, Workdir: a.Workdir,
		Args: nonNil(a.Args), Candidates: []Candidate{}, Used: a.Used + a.FilesUsed, Job: job, Ready: []DocReadyOf{}}
	if p, err := a.Place(); err == nil && !p.System {
		x.Drive.Label = p.Name
	}
	_, err := Locate(ms, a)
	x.Drive.Connected = err == nil
	x.FilesDrive = x.Drive
	if a.Split() {
		x.FilesDrive = DocDrive{}
		if p, err := a.FilesPlace(); err == nil && !p.System {
			x.FilesDrive.Label = p.Name
		}
		_, err := LocateFiles(ms, a)
		x.FilesDrive.Connected = err == nil
	}
	for i, f := range a.Files {
		got := f.Size
		if a.State == StateReceiving {
			got = 0
			if i < len(rec) {
				got = min(rec[i], f.Size)
			}
		}
		x.Files = append(x.Files, DocFile{Path: f.Path, Size: f.Size, Received: got})
		x.Bytes += f.Size
		x.Received += got
	}
	for _, c := range a.Candidates {
		c.Args = nonNil(c.Args)
		x.Candidates = append(x.Candidates, c)
	}
	for _, p := range slices.Sorted(maps.Keys(a.Ready)) {
		x.Ready = append(x.Ready, DocReadyOf{Installer: p, ID: a.Ready[p]})
	}
	x.Steam = steamStatus(a.Key, sj, prep)
	x.Running = runs(a.Key, prep, running)
	return x
}

func docAdding(ad *Adding, rec []int64) *DocAdding {
	x := &DocAdding{Files: []DocFile{}, Installer: ad.Installer, Ready: ad.Ready}
	for i, f := range ad.Files {
		x.Folder = AddedFolder(f.Path)
		var got int64
		if i < len(rec) {
			got = min(rec[i], f.Size)
		}
		x.Files = append(x.Files, DocFile{Path: f.Path, Size: f.Size, Received: got})
		x.Bytes += f.Size
		x.Received += got
	}
	return x
}

func nonNil(a []string) []string {
	if a == nil {
		return []string{}
	}
	return slices.Clone(a)
}

// places are the system drive, then each game drive config.json adopts.
func (s *Service) places(ms []gamedrive.Mount) []DocPlace {
	disks := []string{gamedrive.SystemDisk}
	snap := s.cfg.Snapshot()
	for _, l := range snap.Storage.Libraries {
		d := gamedrive.Normalize(l.Mountpoint)
		if d != "" && !slices.Contains(disks, d) {
			disks = append(disks, d)
		}
	}
	out := []DocPlace{}
	for _, disk := range disks {
		p := DocPlace{Disk: disk}
		f, err := Folder(disk)
		if err != nil {
			p.Reason = ReasonUnknownDrive
			out = append(out, p)
			continue
		}
		if !f.System {
			p.Label = f.Name
		}
		if _, why := s.judge(ms, disk); why != "" {
			p.Reason = why
		} else if n, err := s.free(f.Base); err != nil {
			log.Printf("apps: free space on %s: %v", disk, err)
			p.Reason = ReasonNotConnected
		} else {
			p.OK = true
			p.Free = max(int64(min(n, 1<<62))-Reserve(f.System), 0) / freeStep * freeStep
		}
		out = append(out, p)
	}
	return out
}

// placeOK is a disk that places lists.
func (s *Service) placeOK(disk string) bool {
	if disk == gamedrive.SystemDisk {
		return true
	}
	for _, l := range s.cfg.Snapshot().Storage.Libraries {
		if gamedrive.Normalize(l.Mountpoint) == disk {
			return true
		}
	}
	return false
}

// steamJSON is what vosd's steam.json says of the apps.
type steamJSON struct {
	Proton bool            // Steam's default compatibility tool is installed
	Listed map[string]bool // the apps' keys it lists
}

func readSteamJSON() steamJSON {
	out := steamJSON{Listed: map[string]bool{}}
	b, err := os.ReadFile(config.ExtSteamPath())
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("apps: %v", err)
		}
		return out
	}
	var d struct {
		DefaultCompatTool string `json:"default_compat_tool"`
		Shortcuts         []struct {
			Owner string `json:"owner"`
			Key   string `json:"key"`
		} `json:"shortcuts"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		log.Printf("apps: %s: %v", config.ExtSteamPath(), err)
		return out
	}
	out.Proton = d.DefaultCompatTool != ""
	for _, sc := range d.Shortcuts {
		if sc.Owner == Owner {
			out.Listed[sc.Key] = true
		}
	}
	return out
}

// prepared is the part of `vos steam prepare`'s record Apps reads: per
// account, per "apps/<key>", what Steam has.
type prepared struct {
	Shortcuts map[string]map[string]struct {
		AppID   int64  `json:"appid"`
		GameID  string `json:"gameid"`
		Deleted bool   `json:"deleted"`
	} `json:"shortcuts"`
}

func readPrepared() *prepared {
	b, err := gamerfs.ReadFile(config.GamerHome, config.ExtGamerStateFile, maxPrepareState)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("apps: Steam's prepare record: %v", err)
		}
		return nil
	}
	p := &prepared{}
	if err := json.Unmarshal(b, p); err != nil {
		log.Printf("apps: Steam's prepare record: %v", err)
		return nil
	}
	return p
}

// gameID is the game id prepare recorded for apps/<key> and did not mark
// deleted: where accounts differ, the one VaporOS gave it, else the
// lowest account's (as Sunshine's apps.json takes it). deleted says an
// account marks it deleted.
func (p *prepared) gameID(key string) (id uint64, ok, deleted bool) {
	if p == nil {
		return 0, false, false
	}
	ref := ShortcutRef(key)
	want := steam.GameID(AppID(key))
	for _, acc := range slices.Sorted(maps.Keys(p.Shortcuts)) {
		r, has := p.Shortcuts[acc][ref]
		if !has {
			continue
		}
		if r.Deleted {
			deleted = true
			continue
		}
		g, err := strconv.ParseUint(r.GameID, 10, 64)
		if err != nil || g == 0 {
			continue
		}
		if g == want {
			return g, true, deleted
		}
		if !ok {
			id, ok = g, true
		}
	}
	return id, ok, deleted
}

// ids are the app and game ids a reaper of apps/<key> may carry.
func (p *prepared) ids(key string) []uint64 {
	appid := AppID(key)
	out := []uint64{uint64(appid), steam.GameID(appid)}
	if p == nil {
		return out
	}
	ref := ShortcutRef(key)
	for _, refs := range p.Shortcuts {
		if r, ok := refs[ref]; ok {
			if r.AppID != 0 {
				a := uint32(r.AppID)
				out = append(out, uint64(a), steam.GameID(a))
			}
			if g, err := strconv.ParseUint(r.GameID, 10, 64); err == nil && g != 0 {
				out = append(out, g)
			}
		}
	}
	return out
}

func steamStatus(key string, sj steamJSON, prep *prepared) DocSteam {
	id, ok, deleted := prep.gameID(key)
	switch {
	case ok:
		return DocSteam{Status: SteamAdded, GameID: strconv.FormatUint(id, 10)}
	case deleted:
		return DocSteam{Status: SteamDeleted}
	case sj.Listed[key]:
		return DocSteam{Status: SteamPending}
	}
	return DocSteam{Status: SteamOff}
}

// runs reports whether the tile of key runs: a reaper carries its id.
func runs(key string, prep *prepared, running []uint64) bool {
	if len(running) == 0 {
		return false
	}
	for _, id := range prep.ids(key) {
		if slices.Contains(running, id) {
			return true
		}
	}
	return false
}

// SteamShortcuts lists the apps' tiles for steam.json
// (extensions.UserShortcuts): each app from its record on, its target the
// zero-byte start file the launch hook replaces. An apps.json that cannot
// be read lists none and is not complete, so prepare keeps the tiles.
func (s *Service) SteamShortcuts() ([]extensions.SteamShortcut, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load()
	if err != nil {
		return nil, false
	}
	out := []extensions.SteamShortcut{}
	for _, a := range r.Apps {
		root := a.Root()
		if root == "" {
			continue
		}
		out = append(out, extensions.SteamShortcut{Key: a.Key, Name: a.Name,
			Exe: path.Join(root, StartRel), StartDir: root})
	}
	return out, true
}

// publishDoc publishes apps.state when it changed.
func (s *Service) publishDoc() {
	d, err := s.Document()
	if err != nil {
		return
	}
	b, err := json.Marshal(d)
	if err != nil {
		return
	}
	s.mu.Lock()
	same := string(b) == string(s.lastDoc)
	s.lastDoc = b
	s.mu.Unlock()
	if !same {
		s.publish("apps.state", d)
	}
}

// filesRel is the upload path p beneath the place's base.
func filesRel(pl gamedrive.Place, p string) string {
	return path.Join(pl.Rel, filesDir, p)
}

// readReceived is how much of each of files, a's own or an added
// setup's, is on the drive: its
// size once complete, else its .vos-part's. The files place's judgement
// comes first: a game drive that is not mounted leaves an empty mount
// point, where every file would read as 0 bytes.
func (s *Service) readReceived(a *App, files []File, ms []gamedrive.Mount) ([]int64, error) {
	if _, err := LocateFiles(ms, a); err != nil {
		return nil, err
	}
	out := make([]int64, len(files))
	pl, err := a.FilesPlace()
	if err != nil {
		return nil, err
	}
	for i, f := range files {
		if f.Size == 0 {
			continue
		}
		if n, err := fileSize(pl.Base, filesRel(pl, f.Path)); err == nil {
			out[i] = n
			continue
		}
		if n, err := fileSize(pl.Base, filesRel(pl, f.Path)+partSuffix); err == nil {
			out[i] = min(n, f.Size)
		}
	}
	return out, nil
}

const partSuffix = ".vos-part"

// fileSize is a regular file's size, reached without a symlink.
func fileSize(base, rel string) (int64, error) {
	f, err := gamerfs.Open(base, rel)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}
