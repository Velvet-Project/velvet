package extensions

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// PrivateStorage declares the plugin's document layout. V1 provides one JSON
// document per account in each directory, with optional legacy sidecars and
// a directory visible to an opted-in account's scheduled work.
type PrivateStorage struct {
	Contract    string   `json:"contract"`
	Directories []string `json:"directories"`
	Sidecars    string   `json:"sidecars,omitempty"`
	Scheduled   string   `json:"scheduled,omitempty"`
}

func validPrivateStorage(m Manifest) bool {
	p := m.PrivateStorage
	if p == nil {
		return true
	}
	// Only the User Data host currently implements scoped calls and consent.
	if m.ID != UserDataPluginID || m.Distribution != "" || !permissionsSubset([]Permission{PermissionUserData}, m.Permissions) ||
		p.Contract != "account-documents.v1" || len(p.Directories) == 0 || !validNames(p.Directories, 16) {
		return false
	}
	for _, dir := range p.Directories {
		if slices.Contains(clearGenerationsDirectories, dir) || strings.HasSuffix(dir, ".tmp") {
			return false
		}
	}
	return (p.Sidecars == "" || slices.Contains(p.Directories, p.Sidecars)) &&
		(p.Scheduled == "" || (p.Scheduled != p.Sidecars && slices.Contains(p.Directories, p.Scheduled) && slices.Contains(m.Tasks, userdata.ReleaseScheduleTask)))
}

// Packages released before the declaration still run behind the same fence.
func accountLayout(m Manifest) PrivateStorage {
	if m.PrivateStorage != nil {
		return *m.PrivateStorage
	}
	return PrivateStorage{Contract: "account-documents.v1", Directories: []string{"users", "collections", "home-rails", "releases"}, Sidecars: "users", Scheduled: "releases"}
}

func (r *Registry) documentScope(workspace string, m Manifest, req Request) (*documentScope, error) {
	layout := accountLayout(m)
	d := newDocumentScope()
	for _, dir := range layout.Directories {
		d.directory(dir)
	}
	for _, dir := range clearGenerationsDirectories {
		d.directory(dir)
	}
	// Migrations may only establish the directory structure.
	if req.Kind == "migration" {
		return d, nil
	}
	if req.Actor == nil || !validDigest(req.Actor.ID) || len(r.privacy.records) != 32 {
		return nil, ErrInvalid
	}
	grant := func(name string) { d.grant(name, documentKey(r.privacy.records, name)) }
	counters := func(actor string) {
		for _, dir := range clearGenerationsDirectories {
			d.grant(dir+"/"+actor+".json", nil)
		}
	}
	entries := func(dir string) ([]fs.DirEntry, error) {
		list, err := os.ReadDir(filepath.Join(workspace, dir))
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return list, err
	}
	if req.Kind == "task" {
		if req.Actor.Role != "system" {
			return nil, ErrInvalid
		}
		switch req.Name {
		case userdata.ClearGenerationsTask:
			// Restore needs the actor names and counters, never content keys.
			for dir := range d.Directories {
				if dir == "." {
					continue
				}
				files, err := entries(dir)
				if err != nil {
					return nil, err
				}
				for _, file := range files {
					if actor, ok := strings.CutSuffix(file.Name(), ".json"); ok && validDigest(actor) {
						d.Directories[dir][file.Name()] = true
						counters(actor)
					}
				}
			}
		case userdata.ReleaseScheduleTask:
			dir := layout.Scheduled
			if dir == "" {
				return nil, ErrInvalid
			}
			files, err := entries(dir)
			if err != nil {
				return nil, err
			}
			grant(dir + "/.cursor")
			for _, file := range files {
				if actor, ok := strings.CutSuffix(file.Name(), ".json"); ok && validDigest(actor) && r.consented(actor) {
					grant(dir + "/" + file.Name())
				}
			}
		default:
			return nil, ErrInvalid
		}
		return d, nil
	}
	if req.Kind != "resource" || req.Actor.Role == "system" {
		return nil, ErrInvalid
	}
	actor := req.Actor.ID
	counters(actor)
	for _, dir := range layout.Directories {
		name := dir + "/" + actor + ".json"
		if dir == layout.Scheduled {
			// The guest's filtered directory listing cannot enforce its global limit.
			if _, err := os.Stat(filepath.Join(workspace, name)); errors.Is(err, fs.ErrNotExist) {
				list, err := entries(dir)
				if err != nil {
					return nil, err
				}
				if len(list) >= 4000 {
					continue
				}
			}
		}
		grant(name)
		if dir == layout.Sidecars {
			// The one side file a plugin may create. The others below are only exposed once they exist.
			grant(name + ".watched")
			files, err := entries(dir)
			if err != nil {
				return nil, err
			}
			for _, file := range files {
				if strings.HasPrefix(file.Name(), actor+".json.") && !strings.HasSuffix(file.Name(), ".tmp") {
					grant(dir + "/" + file.Name())
				}
			}
		}
	}
	return d, nil
}
