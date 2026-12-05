// Package userapps is Apps: the Windows installers and portable programs
// people upload, each with its own Proton prefix and Steam shortcut
// (docs/CONTRACTS.md "Apps").
package userapps

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

// MaxRecord bounds apps.json.
const MaxRecord = 1 << 20

const Schema = 1

const (
	KindWindows = "windows"

	SourceInstaller        = "installer"
	SourceExe              = "exe"
	SourceArchive          = "archive"
	SourceInstallerArchive = "installer-archive"
	SourceFolder           = "folder"

	StateReceiving = "receiving"
	StateUnpacking = "unpacking"
	StateReady     = "ready"
	StateFailed    = "failed"

	PhaseInstall = "install"
	PhasePlay    = "play"

	FromStartMenu    = "start-menu"
	FromDesktop      = "desktop"
	FromFiles        = "files"
	FromProgramFiles = "program-files"
	FromDriveC       = "drive-c"
	FromTyped        = "typed"
)

// The codes an app's error holds.
const (
	ErrBadArchive   = "bad-archive"
	ErrNoSpace      = "no-space"
	ErrUnpackFailed = "unpack-failed"
	ErrNothingFound = "nothing-found"
	ErrScanFailed   = "scan-failed"
	ErrNoInstaller  = "no-installer"
	ErrUDFDisc      = "udf-disc"
	ErrMultiPart    = "multi-part"
)

// What the last check of an installing app's files found
// (docs/CONTRACTS.md "Apps", Checking the files).
const (
	CheckedNone      = ""          // never checked, or a check is due
	CheckedOK        = "ok"        // every listed file there matched
	CheckedDamaged   = "damaged"   // some did not: Damaged names them
	CheckedUnchecked = "unchecked" // no list, or the check failed
)

// ErrTooLarge means the record would not fit in MaxRecord.
var ErrTooLarge = errors.New("apps.json would be larger than 1 MiB")

// Record is apps.json.
type Record struct {
	Schema    int        `json:"schema"`
	Retired   []string   `json:"retired"` // "apps/<key>", oldest first
	Leftovers []Leftover `json:"leftovers"`
	Apps      []*App     `json:"apps"` // in created order
}

// Leftover is a removed app whose root is still to go into the trash.
type Leftover struct {
	Disk string `json:"disk"`
	UUID string `json:"uuid"`
	ID   string `json:"id"`
}

// App is one app people added.
type App struct {
	ID         string   `json:"id"`
	Key        string   `json:"key"`
	Name       string   `json:"name"`
	Kind       string   `json:"kind"`
	Source     string   `json:"source"`
	Disk       string   `json:"disk"`
	UUID       string   `json:"uuid"`
	FilesDisk  string   `json:"files_disk"`
	FilesUUID  string   `json:"files_uuid"`
	Files      []File   `json:"files"`
	Installer  string   `json:"installer"`
	Installers []string `json:"installers"`
	Added      []File   `json:"added,omitempty"`  // the setups added later, each under added-<n>/
	Adding     *Adding  `json:"adding,omitempty"` // the one being received
	// Ready names the ready-made setup each added installer came from
	// (path to id), whose arguments its install run takes.
	Ready       map[string]string `json:"ready,omitempty"`
	Checked     string            `json:"checked"`
	Damaged     []string          `json:"damaged"`
	State       string            `json:"state"`
	Error       string            `json:"error"`
	Phase       string            `json:"phase"`
	Target      string            `json:"target"`
	Workdir     string            `json:"workdir"`
	Args        []string          `json:"args"`
	Candidates  []Candidate       `json:"candidates"`
	Used        int64             `json:"used"`
	FilesUsed   int64             `json:"files_used"`
	Created     string            `json:"created"`
	ScannedAt   string            `json:"scanned_at"`
	InstalledAt string            `json:"installed_at"`
}

// Adding is a setup being added to an installed app: its files, all in
// one new added-<n>/ folder, and the installer among them that runs once
// they are there (docs/CONTRACTS.md "Apps", Adding a setup).
type Adding struct {
	Files     []File `json:"files"`
	Installer string `json:"installer"`
	Created   string `json:"created"`
	// Ready is the ready-made setup VaporOS downloads ("" for one a
	// browser uploads): its one file is the list's.
	Ready string `json:"ready,omitempty"`
}

// File is one uploaded file, relative to the root's files/.
type File struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// Candidate is a program a scan found, or one a person typed.
type Candidate struct {
	Target  string   `json:"target"`
	Workdir string   `json:"workdir"`
	Args    []string `json:"args"`
	Label   string   `json:"label"`
	From    string   `json:"from"`
}

// Ref is the shortcut's ref in steam.json and prepare's record.
func (a *App) Ref() string { return ShortcutRef(a.Key) }

// ShortcutRef is "apps/<key>".
func ShortcutRef(key string) string { return "apps/" + key }

// Installs reports whether source is a setup: the tile's first start
// runs an installer.
func Installs(source string) bool {
	return source == SourceInstaller || source == SourceInstallerArchive
}

// Unpacks reports whether source is one archive, unpacked after its
// upload.
func Unpacks(source string) bool { return source == SourceArchive || source == SourceInstallerArchive }

// Installs reports whether the app's source is its setup.
func (a *App) Installs() bool { return Installs(a.Source) }

// Portable reports whether the app's source is a program itself, not
// its setup.
func (a *App) Portable() bool { return !Installs(a.Source) }

// Unpacks reports whether the app's upload is an archive.
func (a *App) Unpacks() bool { return Unpacks(a.Source) }

// Split reports whether the app's files are on another drive than its
// root: only a setup's may be.
func (a *App) Split() bool { return a.FilesDisk != a.Disk }

// Find is the app with id, or nil.
func (r *Record) Find(id string) *App {
	for _, a := range r.Apps {
		if a.ID == id {
			return a
		}
	}
	return nil
}

// ByKey is the app whose shortcut key is key, or nil.
func (r *Record) ByKey(key string) *App {
	for _, a := range r.Apps {
		if a.Key == key {
			return a
		}
	}
	return nil
}

// IsRetired reports whether the key was given up.
func (r *Record) IsRetired(key string) bool { return slices.Contains(r.Retired, ShortcutRef(key)) }

// Retire records that key is given up for good, dropping the oldest
// beyond MaxRetired.
func (r *Record) Retire(key string) {
	if ref := ShortcutRef(key); !slices.Contains(r.Retired, ref) {
		r.Retired = append(r.Retired, ref)
	}
	if n := len(r.Retired) - MaxRetired; n > 0 {
		r.Retired = slices.Delete(r.Retired, 0, n)
	}
}

// AddLeftover records a removed app's root, once per drive and id,
// dropping the oldest beyond MaxLeftovers.
func (r *Record) AddLeftover(l Leftover) {
	if slices.ContainsFunc(r.Leftovers, func(x Leftover) bool { return x.Disk == l.Disk && x.ID == l.ID }) {
		return
	}
	r.Leftovers = append(r.Leftovers, l)
	if n := len(r.Leftovers) - MaxLeftovers; n > 0 {
		r.Leftovers = slices.Delete(r.Leftovers, 0, n)
	}
}

// Remove drops the app with id from Apps, retires its key and records
// its root as a leftover: the one write that removes an app. It reports
// whether there was such an app.
func (r *Record) Remove(id string) bool {
	i := slices.IndexFunc(r.Apps, func(a *App) bool { return a.ID == id })
	if i < 0 {
		return false
	}
	a := r.Apps[i]
	r.Apps = slices.Delete(r.Apps, i, i+1)
	r.Retire(a.Key)
	r.AddLeftover(Leftover{Disk: a.Disk, UUID: a.UUID, ID: a.ID})
	if a.Split() {
		r.AddLeftover(Leftover{Disk: a.FilesDisk, UUID: a.FilesUUID, ID: a.ID})
	}
	return true
}

// Clone is a deep copy, so a change can be tried and dropped.
func (r *Record) Clone() *Record {
	c := &Record{Schema: r.Schema, Retired: slices.Clone(r.Retired), Leftovers: slices.Clone(r.Leftovers)}
	for _, a := range r.Apps {
		c.Apps = append(c.Apps, a.Clone())
	}
	return c
}

// Clone is a deep copy of the app.
func (a *App) Clone() *App {
	c := *a
	c.Files = slices.Clone(a.Files)
	c.Installers = slices.Clone(a.Installers)
	c.Added = slices.Clone(a.Added)
	if a.Adding != nil {
		ad := *a.Adding
		ad.Files = slices.Clone(ad.Files)
		c.Adding = &ad
	}
	c.Ready = maps.Clone(a.Ready)
	c.Damaged = slices.Clone(a.Damaged)
	c.Args = slices.Clone(a.Args)
	c.Candidates = slices.Clone(a.Candidates)
	for i := range c.Candidates {
		c.Candidates[i].Args = slices.Clone(c.Candidates[i].Args)
	}
	return &c
}

// Decode parses and checks apps.json: schema 1, no unknown field, every
// field by the contract's rules. Anything else is an error, and the
// caller then changes nothing.
func Decode(b []byte) (*Record, error) {
	if len(b) > MaxRecord {
		return nil, ErrTooLarge
	}
	r := &Record{}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(r); err != nil {
		return nil, fmt.Errorf("apps.json: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("apps.json: trailing data after the JSON object")
	}
	r.migrate()
	if err := r.Validate(); err != nil {
		return nil, fmt.Errorf("apps.json: %w", err)
	}
	r.normalize()
	return r, nil
}

// sourceZip is the first apps release's name for an archive source.
const sourceZip = "zip"

// migrate reads an app of the first apps release (schema 1 too) with the
// defaults of what it did not have: its files on its own drive, source
// zip as archive, an installer's installers ranked from its files with
// its installer first (docs/CONTRACTS.md "Apps", Record). The next save
// writes the new shape.
func (r *Record) migrate() {
	for _, a := range r.Apps {
		if a == nil {
			continue
		}
		if a.FilesDisk == "" && a.FilesUUID == "" {
			a.FilesDisk, a.FilesUUID = a.Disk, a.UUID
		}
		if a.Source == sourceZip {
			a.Source = SourceArchive
		}
		if a.Source == SourceInstaller && a.Installers == nil {
			list := RankInstallers(a.Source, a.Files)
			if i := slices.Index(list, a.Installer); i != 0 {
				if i > 0 {
					list = slices.Delete(list, i, i+1)
				}
				list = capInstallers(append([]string{a.Installer}, list...))
			}
			a.Installers = list
		}
	}
}

// Encode checks r and gives the bytes of apps.json.
func Encode(r *Record) ([]byte, error) {
	r.normalize()
	if err := r.Validate(); err != nil {
		return nil, err
	}
	b, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	b = append(b, '\n')
	if len(b) > MaxRecord {
		return nil, ErrTooLarge
	}
	return b, nil
}

// normalize makes every list a list, never null.
func (r *Record) normalize() {
	r.Schema = Schema
	if r.Retired == nil {
		r.Retired = []string{}
	}
	if r.Leftovers == nil {
		r.Leftovers = []Leftover{}
	}
	if r.Apps == nil {
		r.Apps = []*App{}
	}
	for _, a := range r.Apps {
		if a == nil {
			continue
		}
		if a.Files == nil {
			a.Files = []File{}
		}
		if a.Installers == nil {
			a.Installers = []string{}
		}
		if len(a.Added) == 0 {
			a.Added = nil // left out of the file
		}
		if len(a.Ready) == 0 {
			a.Ready = nil
		}
		if a.Adding != nil && a.Adding.Files == nil {
			a.Adding.Files = []File{}
		}
		if a.Damaged == nil {
			a.Damaged = []string{}
		}
		if a.Args == nil {
			a.Args = []string{}
		}
		if a.Candidates == nil {
			a.Candidates = []Candidate{}
		}
		for i := range a.Candidates {
			if a.Candidates[i].Args == nil {
				a.Candidates[i].Args = []string{}
			}
		}
	}
}

// Load reads apps.json at path (config.AppsFile()) without following a
// symlink, at most MaxRecord bytes. A missing file is an empty record.
func Load(path string) (*Record, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		r := &Record{}
		r.normalize()
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxRecord+1))
	if err != nil {
		return nil, err
	}
	return Decode(b)
}

// Save writes apps.json at path atomically, root's, 0644, so the launch
// hook reads it as vapor.
func Save(path string, r *Record) error {
	b, err := Encode(r)
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(path, b, 0o644)
}

// Validate checks every field and that ids and keys are unique and none
// is retired.
func (r *Record) Validate() error {
	if r.Schema != Schema {
		return fmt.Errorf("schema %d, want %d", r.Schema, Schema)
	}
	if len(r.Retired) > MaxRetired {
		return fmt.Errorf("more than %d retired keys", MaxRetired)
	}
	retired := map[string]bool{}
	for _, ref := range r.Retired {
		key, ok := cutRef(ref)
		if !ok {
			return fmt.Errorf("retired: bad key %q", ref)
		}
		retired[key] = true
	}
	if len(r.Leftovers) > MaxLeftovers {
		return fmt.Errorf("more than %d leftovers", MaxLeftovers)
	}
	for _, l := range r.Leftovers {
		if !ValidID(l.ID) {
			return fmt.Errorf("leftovers: bad id %q", l.ID)
		}
		if err := checkDisk(l.Disk, l.UUID); err != nil {
			return fmt.Errorf("leftovers: %s: %w", l.ID, err)
		}
	}
	ids, keys := map[string]bool{}, map[string]bool{}
	for _, a := range r.Apps {
		if a == nil {
			return errors.New("apps: null app")
		}
		if err := a.Validate(); err != nil {
			return fmt.Errorf("app %q: %w", a.ID, err)
		}
		switch {
		case ids[a.ID]:
			return fmt.Errorf("app %q is there twice", a.ID)
		case keys[a.Key]:
			return fmt.Errorf("key %q is there twice", a.Key)
		case retired[a.Key]:
			return fmt.Errorf("app %q has the retired key %q", a.ID, a.Key)
		}
		ids[a.ID], keys[a.Key] = true, true
	}
	for _, l := range r.Leftovers {
		if ids[l.ID] {
			return fmt.Errorf("app %q is a leftover too", l.ID)
		}
	}
	return nil
}

func cutRef(ref string) (string, bool) {
	key, ok := strings.CutPrefix(ref, "apps/")
	return key, ok && ValidKey(key)
}

// checkDisk checks a place as the record names it: the system drive
// without a uuid, or a game drive with its filesystem's.
func checkDisk(disk, uuid string) error {
	p, err := folders().For(disk)
	if err != nil {
		return err
	}
	if p.Disk != disk {
		return fmt.Errorf("disk %q is spelled %q", disk, p.Disk)
	}
	if !gamedrive.SafePath(p.Dir()) {
		return fmt.Errorf("disk %q gives a root with unsafe characters", disk)
	}
	switch {
	case p.System && uuid != "":
		return errors.New("the system drive has no uuid")
	case !p.System && !gamedrive.ValidUUID(uuid):
		return fmt.Errorf("bad uuid %q", uuid)
	}
	return nil
}

// Validate checks one app's fields.
func (a *App) Validate() error {
	switch {
	case !ValidID(a.ID):
		return errors.New("bad id")
	case keyID(a.Key) != a.ID:
		return fmt.Errorf("bad key %q", a.Key)
	case a.Kind != KindWindows:
		return fmt.Errorf("unknown kind %q", a.Kind)
	}
	if err := checkName(a.Name); err != nil {
		return err
	}
	if err := checkDisk(a.Disk, a.UUID); err != nil {
		return err
	}
	if err := checkDisk(a.FilesDisk, a.FilesUUID); err != nil {
		return fmt.Errorf("files: %w", err)
	}
	switch {
	case (a.FilesDisk == a.Disk) != (a.FilesUUID == a.UUID):
		return errors.New("files_disk and files_uuid disagree with disk and uuid")
	case a.Split() && !a.Installs():
		return fmt.Errorf("a %s source's files are on its own drive", a.Source)
	}
	inst := a.Installer
	switch {
	case a.Source == SourceInstallerArchive:
		inst = "" // found in the archive, not among its files
	case a.Source == SourceInstaller && containsPath(a.Added, inst):
		// A setup added later runs: the app's own files still hold one.
		i := slices.IndexFunc(a.Installers, func(p string) bool { return containsPath(a.Files, p) })
		if i < 0 {
			return errors.New("none of the installers is among the app's own files")
		}
		inst = a.Installers[i]
	}
	if err := CheckFiles(a.Source, a.Files, inst); err != nil {
		return err
	}
	switch a.State {
	case StateReceiving, StateReady:
	case StateUnpacking, StateFailed:
		if !a.Unpacks() {
			return fmt.Errorf("state %s for a %s source", a.State, a.Source)
		}
	default:
		return fmt.Errorf("unknown state %q", a.State)
	}
	switch a.Error {
	case "", ErrNoSpace, ErrNothingFound, ErrScanFailed:
	case ErrBadArchive, ErrUDFDisc, ErrMultiPart, ErrUnpackFailed:
		if !a.Unpacks() {
			return fmt.Errorf("error %s for a %s source", a.Error, a.Source)
		}
	case ErrNoInstaller:
		if a.Source != SourceInstallerArchive || a.State != StateFailed {
			return fmt.Errorf("error %s for a %s %s app", a.Error, a.State, a.Source)
		}
	default:
		return fmt.Errorf("unknown error %q", a.Error)
	}
	switch a.Phase {
	case PhaseInstall:
		if !a.Installs() {
			return errors.New("a portable app has no install phase")
		}
	case PhasePlay:
	default:
		return fmt.Errorf("unknown phase %q", a.Phase)
	}
	if err := a.checkAdded(); err != nil {
		return err
	}
	if err := a.checkInstallers(); err != nil {
		return err
	}
	if err := a.checkChecked(); err != nil {
		return err
	}
	if a.Target != "" {
		if err := CheckTarget(a.Target, a.Installs()); err != nil {
			return err
		}
	}
	if err := CheckWorkdir(a.Workdir, a.Installs()); err != nil {
		return err
	}
	if err := CheckArgs(a.Args); err != nil {
		return err
	}
	if len(a.Candidates) > MaxCandidates {
		return fmt.Errorf("more than %d candidates", MaxCandidates)
	}
	for _, c := range a.Candidates {
		if err := c.validate(a.Installs()); err != nil {
			return err
		}
	}
	switch {
	case a.Used < 0 || a.FilesUsed < 0:
		return errors.New("negative used")
	case a.FilesUsed != 0 && !a.Split():
		return errors.New("files_used without files on another drive")
	}
	if !validTime(a.Created) {
		return fmt.Errorf("bad created %q", a.Created)
	}
	for _, t := range []string{a.ScannedAt, a.InstalledAt} {
		if t != "" && !validTime(t) {
			return fmt.Errorf("bad time %q", t)
		}
	}
	return nil
}

// Validate checks a candidate of any app.
func (c Candidate) Validate() error { return c.validate(false) }

// validate checks a candidate of an app that installs or not.
func (c Candidate) validate(installs bool) error {
	if err := CheckTarget(c.Target, installs); err != nil {
		return err
	}
	if err := CheckWorkdir(c.Workdir, installs); err != nil {
		return err
	}
	if err := CheckArgs(c.Args); err != nil {
		return err
	}
	if err := checkLabel(c.Label); err != nil {
		return err
	}
	switch c.From {
	case FromStartMenu, FromDesktop, FromFiles, FromProgramFiles, FromDriveC, FromTyped:
		return nil
	}
	return fmt.Errorf("unknown from %q", c.From)
}

func checkLabel(s string) error {
	switch {
	case s == "" || len(s) > MaxLabelBytes:
		return fmt.Errorf("a label is 1 to %d bytes", MaxLabelBytes)
	case !utf8.ValidString(s) || strings.ContainsFunc(s, unicode.IsControl):
		return fmt.Errorf("the label %q is not UTF-8 text", s)
	}
	return nil
}

// Timestamp is t as the record keeps times: RFC 3339, UTC.
func Timestamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func validTime(s string) bool {
	_, err := time.Parse(time.RFC3339, s)
	return err == nil
}
