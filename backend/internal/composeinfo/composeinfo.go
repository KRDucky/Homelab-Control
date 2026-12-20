// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package composeinfo is the M12-2 Compose lifecycle model shared by the
// hc-docker-compose helper, the broker and hc-api: the helper protocol, the
// adoption record format, .env parsing and masking, the editor diff and the
// review digest. It opens no socket, runs no program and touches no file.
package composeinfo

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// ProtocolVersion is the hc-docker-compose protocol version.
const ProtocolVersion = 1

// Request kinds.
const (
	KindSource    = "source"    // read the compose files and the masked .env
	KindReveal    = "reveal"    // one .env value (step-up checked by the broker)
	KindLifecycle = "lifecycle" // up, down, restart, stop, start, pull, recreate
	KindDestroy   = "destroy"   // down --volumes
	KindAdopt     = "adopt"     // record the file hashes of another manager's project
	KindEdit      = "edit"      // replace one compose file or change .env keys
)

// Modes. Source and reveal are reads and use ModeRead.
const (
	ModeRead   = "read"
	ModeReview = "review"
	ModeApply  = "apply"
)

// Lifecycle actions. "down" never removes volumes; volume removal is the
// separate destroy kind (ActionDownVolumes) under docker.destroy.
const (
	ActionUp          = "up"
	ActionDown        = "down"
	ActionRestart     = "restart"
	ActionStop        = "stop"
	ActionStart       = "start"
	ActionPull        = "pull"
	ActionRecreate    = "recreate"
	ActionDownVolumes = "down-volumes"
	ActionAdopt       = "adopt"
	ActionEdit        = "edit"
)

// Risk classes (the broker's ADR 0011 classes).
const (
	RiskReversible  = "reversible"
	RiskDisruptive  = "disruptive"
	RiskDestructive = "destructive"
)

// EnvFile is the only environment file the editor manages: the project
// directory's .env, which Compose reads by default.
const EnvFile = ".env"

// Bounds.
const (
	MaxComposeBytes = 64 << 10  // one compose file the editor accepts
	MaxReadBytes    = 256 << 10 // one compose file the source view returns
	MaxEnvBytes     = 64 << 10
	MaxEnvChanges   = 64
	MaxEnvValue     = 4096
	MaxFiles        = 8
	MaxOutput       = 8 << 10
	MaxDiffLines    = 2000
	MaxRequestBytes = 192 << 10
	MaxStoreBytes   = 1 << 20
	MaxAdoptions    = 500
)

var (
	lifecycleActions = map[string]bool{ActionUp: true, ActionDown: true, ActionRestart: true, ActionStop: true, ActionStart: true, ActionPull: true, ActionRecreate: true}
	hexRE            = regexp.MustCompile(`^[a-f0-9]{64}$`)
	endpointRE       = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	// Compose project names: lower-case letters, digits, dashes and
	// underscores, starting with a letter or digit (Compose's own rule).
	projectRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	serviceRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,62}$`)
	envKeyRE  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	// A relative compose file path inside the project directory.
	relFileRE = regexp.MustCompile(`^[A-Za-z0-9_.-][A-Za-z0-9_./-]{0,255}$`)
	plainRE   = regexp.MustCompile(`^[A-Za-z0-9_./:@%+,=-]*$`)
)

// LifecycleAction reports whether a is one of the closed lifecycle actions.
func LifecycleAction(a string) bool { return lifecycleActions[a] }

// ValidEndpoint reports whether s is an endpoint id.
func ValidEndpoint(s string) bool { return endpointRE.MatchString(s) }

// ValidProject reports whether s is a Compose project name.
func ValidProject(s string) bool { return projectRE.MatchString(s) }

// ValidService reports whether s is a Compose service name.
func ValidService(s string) bool { return serviceRE.MatchString(s) }

// ValidEnvKey reports whether s is an environment variable name.
func ValidEnvKey(s string) bool { return envKeyRE.MatchString(s) }

// ValidHash reports whether s is a lower-case SHA-256 hex digest.
func ValidHash(s string) bool { return hexRE.MatchString(s) }

// ValidRelFile reports whether s is a clean relative path that stays inside
// the project directory.
func ValidRelFile(s string) bool {
	if !relFileRE.MatchString(s) || path.Clean(s) != s || s == "." || strings.HasPrefix(s, "../") || s == ".." {
		return false
	}
	for _, part := range strings.Split(s, "/") {
		if part == ".." || part == "." || part == "" {
			return false
		}
	}
	return true
}

// Risk returns the risk class of an action (ADR 0011: stop-like actions are
// disruptive and need step-up; removing data is destructive).
func Risk(kind, action string) string {
	switch kind {
	case KindDestroy:
		return RiskDestructive
	case KindLifecycle:
		switch action {
		case ActionDown, ActionStop, ActionRestart, ActionRecreate:
			return RiskDisruptive
		}
	}
	return RiskReversible
}

// Edit is one editor change: either a whole compose file (Content) or a set
// of .env key changes (Set/Unset). Base is the SHA-256 of the file as the
// editor read it, or "" when .env did not exist.
type Edit struct {
	File    string            `json:"file"`
	Base    string            `json:"base"`
	Content *string           `json:"content,omitempty"`
	Set     map[string]string `json:"set,omitempty"`
	Unset   []string          `json:"unset,omitempty"`
}

// Request is the only thing the broker sends the helper.
type Request struct {
	Version  int    `json:"version"`
	Kind     string `json:"kind"`
	Mode     string `json:"mode"`
	Endpoint string `json:"endpoint"`
	Project  string `json:"project"`
	Action   string `json:"action,omitempty"`
	Service  string `json:"service,omitempty"`
	Edit     *Edit  `json:"edit,omitempty"`
	Key      string `json:"key,omitempty"`
	Digest   string `json:"digest,omitempty"`
	Confirm  string `json:"confirm,omitempty"`
	// Actor is the HomeControl user, recorded in the adoption record only.
	Actor string `json:"actor,omitempty"`
}

// ValidateEdit checks an editor change without the files.
func ValidateEdit(e *Edit) error {
	if e == nil {
		return errors.New("an edit needs file, base and content or set/unset")
	}
	if e.Base != "" && !ValidHash(e.Base) {
		return errors.New("base must be the SHA-256 the editor read (or empty for a new .env)")
	}
	if e.File == EnvFile {
		if e.Content != nil {
			return errors.New(".env is changed key by key (set, unset), not as text")
		}
		n := len(e.Set) + len(e.Unset)
		if n == 0 || n > MaxEnvChanges {
			return fmt.Errorf("an .env change sets or removes 1 to %d keys", MaxEnvChanges)
		}
		for k, v := range e.Set {
			if !ValidEnvKey(k) {
				return fmt.Errorf("%q is not a valid variable name", clip(k, 64))
			}
			if err := validEnvValue(v); err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
		}
		seen := map[string]bool{}
		for _, k := range e.Unset {
			if !ValidEnvKey(k) || seen[k] {
				return fmt.Errorf("%q is not a valid variable name or is repeated", clip(k, 64))
			}
			if _, both := e.Set[k]; both {
				return fmt.Errorf("%s is both set and removed", k)
			}
			seen[k] = true
		}
		return nil
	}
	if !ValidRelFile(e.File) {
		return errors.New("file must be one of the project's compose files")
	}
	if e.Base == "" {
		return errors.New("base is required for a compose file")
	}
	if len(e.Set) > 0 || len(e.Unset) > 0 {
		return errors.New("set and unset apply to .env only")
	}
	if e.Content == nil || len(*e.Content) == 0 || len(*e.Content) > MaxComposeBytes {
		return fmt.Errorf("content must be 1 to %d bytes", MaxComposeBytes)
	}
	if !utf8.ValidString(*e.Content) || strings.ContainsRune(*e.Content, 0) {
		return errors.New("content must be UTF-8 text without NUL")
	}
	return nil
}

func validEnvValue(v string) error {
	if len(v) > MaxEnvValue || !utf8.ValidString(v) {
		return fmt.Errorf("value must be UTF-8 and at most %d bytes", MaxEnvValue)
	}
	if strings.ContainsAny(v, "\x00\r\n") {
		return errors.New("value must be one line")
	}
	if !plainRE.MatchString(v) && strings.Contains(v, "'") {
		return errors.New("a value with spaces or special characters cannot also contain a single quote")
	}
	return nil
}

// Validate checks a request's shape. The helper calls it before anything
// else; the broker builds only valid requests.
func (r Request) Validate() error {
	if r.Version != ProtocolVersion {
		return errors.New("unsupported protocol version")
	}
	if !ValidEndpoint(r.Endpoint) || !ValidProject(r.Project) {
		return errors.New("endpoint and project are required")
	}
	if r.Digest != "" && !ValidHash(r.Digest) {
		return errors.New("digest is malformed")
	}
	switch r.Kind {
	case KindSource:
		if r.Mode != ModeRead || r.Action != "" || r.Edit != nil || r.Key != "" || r.Service != "" {
			return errors.New("source takes endpoint and project only")
		}
	case KindReveal:
		if r.Mode != ModeRead || !ValidEnvKey(r.Key) || r.Edit != nil || r.Action != "" {
			return errors.New("reveal takes one variable name")
		}
	case KindLifecycle, KindDestroy, KindAdopt, KindEdit:
		if r.Mode != ModeReview && r.Mode != ModeApply {
			return errors.New("mode must be review or apply")
		}
		if r.Mode == ModeApply && r.Digest == "" {
			return errors.New("apply needs the reviewed digest")
		}
		if r.Key != "" {
			return errors.New("only reveal takes a key")
		}
		switch r.Kind {
		case KindLifecycle:
			if !LifecycleAction(r.Action) {
				return errors.New("action must be up, down, restart, stop, start, pull or recreate")
			}
			if (r.Action == ActionRecreate) != (r.Service != "") || (r.Service != "" && !ValidService(r.Service)) {
				return errors.New("recreate needs exactly one service; other actions take none")
			}
		case KindDestroy:
			if r.Action != ActionDownVolumes || r.Service != "" {
				return errors.New("destroy is down with volumes for the whole project")
			}
		case KindAdopt:
			if r.Action != ActionAdopt || r.Service != "" {
				return errors.New("adopt takes no service")
			}
		case KindEdit:
			if r.Action != ActionEdit || r.Service != "" {
				return errors.New("edit takes no service")
			}
			if err := ValidateEdit(r.Edit); err != nil {
				return err
			}
		}
		if r.Kind != KindEdit && r.Edit != nil {
			return errors.New("only edit takes an edit")
		}
		if r.Kind != KindDestroy && r.Confirm != "" {
			return errors.New("only destroy takes a typed confirmation")
		}
	default:
		return errors.New("unknown kind")
	}
	return nil
}

// UnmarshalRequest strictly decodes one request.
func UnmarshalRequest(b []byte) (Request, error) {
	var r Request
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Request{}, err
	}
	if dec.Decode(new(json.RawMessage)) != io.EOF {
		return Request{}, errors.New("trailing data")
	}
	return r, r.Validate()
}

// FileInfo describes one project file. Path is relative to the working
// directory. SHA256 is empty when the file does not exist (.env only).
type FileInfo struct {
	Path   string `json:"path"`
	Kind   string `json:"kind"` // compose or env
	Exists bool   `json:"exists"`
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size"`
}

// Adoption is a project's adoption state as seen now.
type Adoption struct {
	AdoptedAt       time.Time `json:"adoptedAt"`
	AdoptedBy       string    `json:"adoptedBy"`
	OwnerAtAdoption string    `json:"ownerAtAdoption"`
	// Current is true when the file set and every hash still match the record.
	Current bool     `json:"current"`
	Changed []string `json:"changed"`
}

// Project is a resolved Compose project and whether HomeControl may change it.
type Project struct {
	Endpoint   string     `json:"endpoint"`
	Name       string     `json:"name"`
	Owner      string     `json:"owner"`
	Evidence   []string   `json:"evidence"`
	WorkingDir string     `json:"workingDir"`
	Files      []FileInfo `json:"files"`
	Services   []string   `json:"services"`
	Containers int        `json:"containers"`
	Running    int        `json:"running"`
	Adoption   *Adoption  `json:"adoption,omitempty"`
	// Writable is true for homecontrol projects and for adopted projects whose
	// files have not changed since adoption. WriteBlock says why not.
	Writable   bool   `json:"writable"`
	WriteBlock string `json:"writeBlock,omitempty"`
}

// EnvEntry is one line of .env without its value.
type EnvEntry struct {
	Line      int    `json:"line"`
	Kind      string `json:"kind"` // var, comment, blank, other
	Key       string `json:"key,omitempty"`
	Empty     bool   `json:"empty,omitempty"`
	Multiline bool   `json:"multiline,omitempty"`
}

// EnvView is .env with every value masked.
type EnvView struct {
	Path    string     `json:"path"`
	Exists  bool       `json:"exists"`
	SHA256  string     `json:"sha256,omitempty"`
	Entries []EnvEntry `json:"entries"`
}

// FileContent is one compose file's text.
type FileContent struct {
	Path      string `json:"path"`
	SHA256    string `json:"sha256"`
	Content   string `json:"content"`
	Truncated bool   `json:"truncated"`
}

// Source is what the editor opens.
type Source struct {
	Files []FileContent `json:"files"`
	Env   EnvView       `json:"env"`
}

// Validation is the result of docker compose config --quiet on the
// candidate. Message is Compose's error with .env values masked.
type Validation struct {
	OK       bool     `json:"ok"`
	Message  string   `json:"message,omitempty"`
	Warnings []string `json:"warnings"`
}

// EnvChange names one changed key; values are never shown.
type EnvChange struct {
	Key    string `json:"key"`
	Change string `json:"change"` // added, changed, removed
}

// Review is the plan the helper computed. It holds no secret: commands are
// argv without the socket, the diff is of compose files only, and .env
// changes list keys only.
type Review struct {
	Kind             string      `json:"kind"`
	Action           string      `json:"action"`
	Service          string      `json:"service,omitempty"`
	Risk             string      `json:"risk"`
	Commands         [][]string  `json:"commands"`
	Consequences     []string    `json:"consequences"`
	Volumes          []string    `json:"volumes,omitempty"`
	AnonymousVolumes []string    `json:"-"` // helper-only destroy digest input
	ConfirmText      string      `json:"confirmText,omitempty"`
	File             string      `json:"file,omitempty"`
	Diff             string      `json:"diff,omitempty"`
	DiffTruncated    bool        `json:"diffTruncated,omitempty"`
	EnvChanges       []EnvChange `json:"envChanges,omitempty"`
	Validation       *Validation `json:"validation,omitempty"`
	AdoptFiles       []FileInfo  `json:"adoptFiles,omitempty"`
	NewSHA256        string      `json:"newSha256,omitempty"`
	ReAdoption       bool        `json:"reAdoption,omitempty"`
}

// Step is one command the helper ran. Output is the tail of Compose's
// combined output with .env values masked.
type Step struct {
	Argv     []string `json:"argv"`
	ExitCode int      `json:"exitCode"`
	Output   string   `json:"output"`
}

// Observed is the project's containers after an apply.
type Observed struct {
	Containers int            `json:"containers"`
	Running    int            `json:"running"`
	States     map[string]int `json:"states"`
	Volumes    []string       `json:"volumes"`
}

// Run is what an apply did.
type Run struct {
	Steps    []Step     `json:"steps"`
	Observed *Observed  `json:"observed,omitempty"`
	Files    []FileInfo `json:"files,omitempty"`
	Backup   string     `json:"backup,omitempty"`
	Adopted  bool       `json:"adopted,omitempty"`
}

// Result is the helper's only answer.
type Result struct {
	Version  int      `json:"version"`
	Refused  string   `json:"refused,omitempty"`
	NotFound bool     `json:"notFound,omitempty"`
	Conflict bool     `json:"conflict,omitempty"`
	Project  *Project `json:"project,omitempty"`
	Source   *Source  `json:"source,omitempty"`
	Value    *string  `json:"value,omitempty"`
	Review   *Review  `json:"review,omitempty"`
	Run      *Run     `json:"run,omitempty"`
	Digest   string   `json:"digest,omitempty"`
}

// Digest binds a review to everything it depends on: the request (without
// secrets), the project directory, owner and adoption state, every file's
// hash, the volumes a destroy removes and an edit's new content hash.
func Digest(r Request, p Project, rv Review) string {
	type fileD struct{ P, H string }
	d := struct {
		Kind, Action, Service, Endpoint, Project, Dir, Owner string
		Writable                                             bool
		Files                                                []fileD
		Volumes, AnonymousVolumes                            []string
		NewHash, EditFile                                    string
		EnvChanges                                           []EnvChange
	}{Kind: r.Kind, Action: r.Action, Service: r.Service, Endpoint: r.Endpoint, Project: r.Project, Dir: p.WorkingDir, Owner: p.Owner,
		Writable: p.Writable, Volumes: rv.Volumes, AnonymousVolumes: rv.AnonymousVolumes, NewHash: rv.NewSHA256, EditFile: rv.File, EnvChanges: rv.EnvChanges}
	for _, f := range p.Files {
		d.Files = append(d.Files, fileD{f.Path, f.SHA256})
	}
	b, _ := json.Marshal(d)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Hash is the SHA-256 hex of b.
func Hash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ---- adoption records --------------------------------------------------------

// AdoptedFile is one recorded file. SHA256 "" records that .env was absent.
type AdoptedFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// AdoptionRecord is one adopted project.
type AdoptionRecord struct {
	Endpoint        string        `json:"endpoint"`
	Project         string        `json:"project"`
	WorkingDir      string        `json:"workingDir"`
	OwnerAtAdoption string        `json:"ownerAtAdoption"`
	Files           []AdoptedFile `json:"files"`
	AdoptedAt       time.Time     `json:"adoptedAt"`
	AdoptedBy       string        `json:"adoptedBy"`
}

// AdoptionStore is /var/lib/homelab-control-docker/adoptions.json.
type AdoptionStore struct {
	Version  int              `json:"version"`
	Projects []AdoptionRecord `json:"projects"`
}

// AdoptionPath is the helper's adoption record; only hc-docker-compose writes
// it, hc-docker-probe reads it.
const AdoptionPath = "/var/lib/homelab-control-docker/adoptions.json"

// ParseStore strictly decodes and validates the adoption store.
func ParseStore(b []byte) (AdoptionStore, error) {
	var s AdoptionStore
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return AdoptionStore{}, fmt.Errorf("adoptions.json: %w", err)
	}
	if s.Version != 1 || len(s.Projects) > MaxAdoptions {
		return AdoptionStore{}, errors.New("adoptions.json: unsupported version or too many records")
	}
	seen := map[string]bool{}
	for _, r := range s.Projects {
		k := r.Endpoint + "/" + r.Project
		if !ValidEndpoint(r.Endpoint) || !ValidProject(r.Project) || seen[k] || !strings.HasPrefix(r.WorkingDir, "/") ||
			path.Clean(r.WorkingDir) != r.WorkingDir || len(r.Files) == 0 || len(r.Files) > MaxFiles+1 {
			return AdoptionStore{}, fmt.Errorf("adoptions.json: invalid record %q", clip(k, 80))
		}
		seen[k] = true
		for _, f := range r.Files {
			if (f.Path != EnvFile && !ValidRelFile(f.Path)) || (f.SHA256 != "" && !ValidHash(f.SHA256)) {
				return AdoptionStore{}, fmt.Errorf("adoptions.json: invalid file in %q", k)
			}
		}
	}
	return s, nil
}

// Find returns the record for endpoint/project.
func (s AdoptionStore) Find(endpoint, project string) (AdoptionRecord, bool) {
	for _, r := range s.Projects {
		if r.Endpoint == endpoint && r.Project == project {
			return r, true
		}
	}
	return AdoptionRecord{}, false
}

// Put replaces or adds a record, keeping the list sorted.
func (s *AdoptionStore) Put(rec AdoptionRecord) {
	out := s.Projects[:0:0]
	for _, r := range s.Projects {
		if r.Endpoint != rec.Endpoint || r.Project != rec.Project {
			out = append(out, r)
		}
	}
	out = append(out, rec)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Endpoint != out[j].Endpoint {
			return out[i].Endpoint < out[j].Endpoint
		}
		return out[i].Project < out[j].Project
	})
	s.Projects = out
}

// Compare lists the files whose presence or hash differs from the record.
func (r AdoptionRecord) Compare(now []FileInfo) []string {
	want := map[string]string{}
	for _, f := range r.Files {
		want[f.Path] = f.SHA256
	}
	changed := []string{}
	seen := map[string]bool{}
	for _, f := range now {
		seen[f.Path] = true
		h, ok := want[f.Path]
		if !ok || h != f.SHA256 {
			changed = append(changed, f.Path)
		}
	}
	for p := range want {
		if !seen[p] {
			changed = append(changed, p)
		}
	}
	sort.Strings(changed)
	return changed
}

// RecordFiles converts the observed file list into record entries.
func RecordFiles(now []FileInfo) []AdoptedFile {
	out := make([]AdoptedFile, 0, len(now))
	for _, f := range now {
		out = append(out, AdoptedFile{Path: f.Path, SHA256: f.SHA256})
	}
	return out
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
