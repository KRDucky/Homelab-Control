// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package dockerprobe

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"homelab-control/backend/internal/composeinfo"
	"homelab-control/backend/internal/dockerinfo"
)

// M12-2: the hc-docker-compose helper resolves projects with the same GET-only
// client (no write request is ever sent from this package), and the
// inventory marks adopted projects from the helper's adoption record.

// ProjectContainer is one container of a Compose project (labels only).
type ProjectContainer struct {
	Service     string
	State       string
	WorkingDir  string
	ConfigFiles string
	// EnvFiles is com.docker.compose.project.environment_file (newer Compose
	// versions); a project started with another --env-file than .env is not
	// changed by HomeControl.
	EnvFiles string
	// AnonVolumes are anonymous volumes mounted by the container; down
	// --volumes removes them too.
	AnonVolumes []string
}

// ProjectFacts is what the Engine API says about one project.
type ProjectFacts struct {
	Containers []ProjectContainer
	// Volumes are named volumes Compose created for the project (labelled
	// com.docker.compose.project). External volumes carry no such label and
	// are never removed by down --volumes.
	Volumes []string
}

// ProjectFacts reads the project's containers and volumes on one endpoint.
func (p *Probe) ProjectFacts(ctx context.Context, e dockerinfo.EndpointConfig, project string) (ProjectFacts, error) {
	var out ProjectFacts
	c, err := p.newClient(e)
	if err != nil {
		return out, errors.New(reason(err))
	}
	defer c.close()
	rows, err := c.containerList(ctx)
	if err != nil {
		return out, errors.New(reason(err))
	}
	for _, r := range rows {
		if r.Labels[labelProject] != project || !hex64.MatchString(r.ID) {
			continue
		}
		pc := ProjectContainer{Service: clip(r.Labels[labelService], 128), State: r.State, WorkingDir: r.Labels[labelWorkingDir], ConfigFiles: r.Labels[labelConfig], EnvFiles: r.Labels[labelEnvFile]}
		for _, m := range r.Mounts {
			if m.Type == "volume" && hex64.MatchString(m.Name) {
				pc.AnonVolumes = append(pc.AnonVolumes, m.Name)
			}
		}
		out.Containers = append(out.Containers, pc)
	}
	var vols struct{ Volumes []apiVolume }
	if err := c.get(ctx, "/volumes", &vols); err != nil {
		return out, errors.New(reason(err))
	}
	for _, v := range vols.Volumes {
		if v.Labels[labelProject] != project || v.Name == "" || len(v.Name) > dockerinfo.MaxString {
			continue
		}
		if _, anon := v.Labels[labelAnonymous]; anon {
			continue
		}
		out.Volumes = append(out.Volumes, v.Name)
	}
	sort.Strings(out.Volumes)
	return out, nil
}

const labelEnvFile = "com.docker.compose.project.environment_file"

// HostPath maps an absolute host path into the probe's root (tests use a
// fixture tree).
func (p *Probe) HostPath(abs string) string { return p.path(abs) }

// ClassifyDir decides a working directory's owner with the probe's no-follow
// marker checks.
func (p *Probe) ClassifyDir(dir string, cfg dockerinfo.Config) (string, []string) {
	return dockerinfo.Classify(dir, cfg, p.facts())
}

// maxHashedFile bounds one hashed project file.
const maxHashedFile = 1 << 20

// HashProjectFiles hashes the compose files (relative paths) and the .env of
// a project directory opened as an os.Root, so no path can leave it. Every
// file must be a regular file (never a symlink) of at most 1 MiB; a missing
// .env is recorded as absent.
func HashProjectFiles(root *os.Root, compose []string) ([]composeinfo.FileInfo, error) {
	out := make([]composeinfo.FileInfo, 0, len(compose)+1)
	for _, rel := range compose {
		fi, err := hashOne(root, rel, "compose")
		if err != nil {
			return nil, err
		}
		if !fi.Exists {
			return nil, errors.New("compose file " + rel + " does not exist")
		}
		out = append(out, fi)
	}
	env, err := hashOne(root, composeinfo.EnvFile, "env")
	if err != nil {
		return nil, err
	}
	return append(out, env), nil
}

func hashOne(root *os.Root, rel, kind string) (composeinfo.FileInfo, error) {
	fi := composeinfo.FileInfo{Path: rel, Kind: kind}
	st, err := root.Lstat(rel)
	if errors.Is(err, os.ErrNotExist) {
		return fi, nil
	}
	if err != nil {
		return fi, errors.New(rel + " cannot be inspected")
	}
	if !st.Mode().IsRegular() {
		return fi, errors.New(rel + " is not a regular file (symbolic links are not followed)")
	}
	if st.Size() > maxHashedFile {
		return fi, errors.New(rel + " is larger than 1 MiB")
	}
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return fi, errors.New(rel + " cannot be opened")
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxHashedFile+1))
	if err != nil || len(b) > maxHashedFile {
		return fi, errors.New(rel + " cannot be read")
	}
	fi.Exists, fi.SHA256, fi.Size = true, composeinfo.Hash(b), int64(len(b))
	return fi, nil
}

// RelConfigFiles turns a com.docker.compose.project.config_files label into
// paths relative to the working directory. A file outside it is an error:
// HomeControl changes only projects whose files live in their directory.
func RelConfigFiles(workingDir, label string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, cf := range strings.Split(label, ",") {
		cf = strings.TrimSpace(cf)
		if cf == "" {
			continue
		}
		if !filepath.IsAbs(cf) || filepath.Clean(cf) != cf || !dockerinfo.Within(cf, workingDir) || cf == workingDir {
			return nil, errors.New("a compose file is outside the project directory")
		}
		rel := strings.TrimPrefix(cf, workingDir+"/")
		if !composeinfo.ValidRelFile(rel) {
			return nil, errors.New("a compose file name is not supported")
		}
		if !seen[rel] {
			seen[rel] = true
			out = append(out, rel)
		}
	}
	if len(out) == 0 || len(out) > composeinfo.MaxFiles {
		return nil, errors.New("the project lists no compose file (or too many)")
	}
	return out, nil
}

// LoadAdoptions reads the adoption record written by hc-docker-compose. A
// missing file is an empty store; a file that is not root-owned, is group or
// world writable, is a symlink or does not parse is an error.
func (p *Probe) LoadAdoptions() (composeinfo.AdoptionStore, error) {
	empty := composeinfo.AdoptionStore{Version: 1}
	f, err := os.OpenFile(p.path(composeinfo.AdoptionPath), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return empty, errors.New("the adoption record cannot be opened")
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o022 != 0 {
		return empty, errors.New("the adoption record is not a private regular file")
	}
	if s, ok := st.Sys().(*syscall.Stat_t); !ok || int(s.Uid) != p.SocketUID {
		return empty, errors.New("the adoption record is not owned by root")
	}
	b, err := io.ReadAll(io.LimitReader(f, composeinfo.MaxStoreBytes+1))
	if err != nil || len(b) > composeinfo.MaxStoreBytes {
		return empty, errors.New("the adoption record is unreadable or too large")
	}
	return composeinfo.ParseStore(b)
}

// markAdoptions sets Adopted and AdoptionChanged on adopted projects and
// clears AdoptionRequired for those whose files still match the record.
func (p *Probe) markAdoptions(endpoint string, projects []dockerinfo.Project) {
	store, err := p.LoadAdoptions()
	if err != nil || len(store.Projects) == 0 {
		return
	}
	for i := range projects {
		pr := &projects[i]
		rec, ok := store.Find(endpoint, pr.Name)
		if !ok || rec.WorkingDir != pr.WorkingDir || pr.Owner == dockerinfo.OwnerHomeControl {
			continue
		}
		pr.Adopted = true
		pr.AdoptionChanged = true
		rel := []string{}
		for _, cf := range pr.ConfigFiles {
			r, err := RelConfigFiles(pr.WorkingDir, cf)
			if err != nil {
				rel = nil
				break
			}
			rel = append(rel, r...)
		}
		if rel == nil {
			continue
		}
		root, err := os.OpenRoot(p.path(pr.WorkingDir))
		if err != nil {
			continue
		}
		files, err := HashProjectFiles(root, rel)
		root.Close()
		if err == nil && len(rec.Compare(files)) == 0 {
			pr.AdoptionChanged = false
			pr.AdoptionRequired = false
		}
	}
}
