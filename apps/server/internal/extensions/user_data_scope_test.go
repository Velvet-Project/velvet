package extensions

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/userdata"
	wazerosys "github.com/tetratelabs/wazero/experimental/sys"
)

func TestPrivateDocumentsConfineEveryFileOperation(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "notes"), 0700); err != nil {
		t.Fatal(err)
	}
	f, err := openQuotaFS(root, 4096)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.documents = newDocumentScope()
	f.documents.directory("notes")
	mine, other := "notes/a.json", "notes/b.json"
	key := bytes.Repeat([]byte{1}, 32)
	f.documents.grant(mine, key)
	for _, name := range []string{other, other + ".tmp"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("other"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	create := wazerosys.O_WRONLY | wazerosys.O_TRUNC | wazerosys.O_CREAT
	for _, name := range []string{other, other + ".tmp", "notes/c.json", "notes/b.json.extra", "notes/a.json.tmp.tmp", "notes/../notes/a.json"} {
		for _, flag := range []wazerosys.Oflag{wazerosys.O_RDONLY, create} {
			if _, e := f.OpenFile(name, flag, 0600); e == 0 {
				t.Fatal("unexpected open", name)
			}
		}
		if _, e := f.Stat(name); e == 0 {
			t.Fatal("unexpected stat", name)
		}
		if _, e := f.Lstat(name); e == 0 {
			t.Fatal("unexpected lstat", name)
		}
		if f.Unlink(name) == 0 || f.Rename(name+".tmp", name) == 0 || f.Mkdir(name, 0700) == 0 {
			t.Fatal("unexpected mutation", name)
		}
	}
	if f.Link(other, mine) == 0 || f.Symlink("b.json", mine) == 0 || f.Rmdir("notes") == 0 {
		t.Fatal("unexpected link or directory mutation")
	}
	writer, errno := f.OpenFile(mine+".tmp", create, 0600)
	if errno != 0 {
		t.Fatal(errno)
	}
	for _, word := range []string{"one", "two"} {
		if n, e := writer.Write([]byte(word)); e != 0 || n != 3 {
			t.Fatal(n, e)
		}
	}
	if st, err := os.Stat(filepath.Join(root, mine+".tmp")); err != nil || st.Size() != 0 {
		t.Fatal("published partial write", err)
	}
	if writer.Sync() != 0 {
		t.Fatal("sync failed")
	}
	raw, err := os.ReadFile(filepath.Join(root, mine+".tmp"))
	if err != nil || bytes.Contains(raw, []byte("onetwo")) {
		t.Fatal("plaintext temporary file", err)
	}
	if writer.Close() != 0 || f.Rename(mine+".tmp", other) == 0 || f.Rename(mine+".tmp", mine) != 0 {
		t.Fatal("invalid rename policy")
	}
	saved, err := os.ReadFile(filepath.Join(root, mine))
	if err != nil || !bytes.Equal(saved, raw) {
		t.Fatal("close resealed synced bytes", err)
	}
	if st, e := f.Lstat(mine); e != 0 || st.Size != 6 {
		t.Fatal("lstat length", st.Size, e)
	}
	if st, e := f.Stat(mine); e != 0 || st.Size != 6 {
		t.Fatal("stat length", st.Size, e)
	}
	if _, e := f.OpenFile(mine, wazerosys.O_TRUNC|wazerosys.O_RDWR, 0600); e == 0 {
		t.Fatal("unsupported flags accepted")
	}
	reader, e := f.OpenFile(mine, wazerosys.O_RDONLY, 0)
	if e != 0 {
		t.Fatal(e)
	}
	defer reader.Close()
	buf := make([]byte, 6)
	if n, e := reader.Read(buf); e != 0 || n != 6 || string(buf) != "onetwo" {
		t.Fatal("invalid document", n, e)
	}
	dir, e := f.OpenFile("notes", wazerosys.O_DIRECTORY, 0)
	if e != 0 {
		t.Fatal(e)
	}
	defer dir.Close()
	entries, e := dir.Readdir(-1)
	if e != 0 || len(entries) != 1 || entries[0].Name != "a.json" {
		t.Fatal("directory leaked", entries, e)
	}
	if raw, err := os.ReadFile(filepath.Join(root, other)); err != nil || string(raw) != "other" {
		t.Fatal("changed another account", err)
	}
}

func TestPrivateTaskAndAccountScopes(t *testing.T) {
	r, _ := NewRegistry(t.TempDir())
	defer r.Close()
	ctx := t.Context()
	if err := r.ConfigureUserDataPrivacy(ctx, bytes.Repeat([]byte{12}, 32), nil); err != nil {
		t.Fatal(err)
	}
	manifest := userDataProviderManifest(UserDataPluginID)
	layout := accountLayout(manifest)
	manifest.PrivateStorage = &layout
	manifest.Tasks = []string{userdata.ReleaseScheduleTask}
	root := t.TempDir()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, dir := range layout.Directories {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
		for _, actor := range []string{a, b} {
			if err := os.WriteFile(filepath.Join(root, dir, actor+".json"), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(r.consentPath(a)), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.consentPath(a), subkey(r.privacy.consent, "enabled/"+a), 0600); err != nil {
		t.Fatal(err)
	}
	personal := Request{Kind: "resource", Actor: &Actor{ID: a, Role: "admin"}, userDataCall: &userdata.Call{Operation: userdata.OpGetResume}}
	scope, err := r.documentScope(root, manifest, personal)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range layout.Directories {
		if !scope.visible(dir+"/"+a+".json") || scope.visible(dir+"/"+b+".json") {
			t.Fatal("cross-account access", dir)
		}
	}
	for _, key := range scope.Keys {
		if bytes.Equal(key, r.privacy.records) {
			t.Fatal("worker has the root key")
		}
	}
	task := Request{Kind: "task", Name: userdata.ReleaseScheduleTask, Actor: &Actor{ID: a, Role: "system"}, userDataCall: &userdata.Call{}}
	scheduled, err := r.documentScope(root, manifest, task)
	if err != nil || len(scheduled.Keys) != 2 || !scheduled.visible("releases/"+a+".json") || !scheduled.visible("releases/.cursor") || scheduled.visible("releases/"+b+".json") || scheduled.visible("collections/"+a+".json") {
		t.Fatal("scheduler scope", err)
	}
	task.Name = userdata.ClearGenerationsTask
	restore, err := r.documentScope(root, manifest, task)
	if err != nil || !restore.Directories["users"][b+".json"] || restore.visible("users/"+b+".json") || !restore.visible("clear-generations/"+b+".json") {
		t.Fatal("restore scope", err)
	}
	for _, key := range restore.Keys {
		if key != nil {
			t.Fatal("restore received private key")
		}
	}
	migration, err := r.documentScope(root, manifest, Request{Kind: "migration"})
	if err != nil || len(migration.Keys) != 0 {
		t.Fatal("migration received any document", err)
	}
	item := Installation{Manifest: manifest, StorageReviewed: true}
	task.userDataCall = nil
	if r.admitPrivateCall(ctx, item, task) == nil {
		t.Fatal("untyped task admitted")
	}
	personal.Actor.ID = b
	handoff := context.WithValue(ctx, restoreGateExempt{}, true)
	if !errors.Is(r.admitPrivateCall(handoff, item, personal), userdata.ErrUnavailable) {
		t.Fatal("handoff admitted arbitrary read")
	}
	personal.userDataCall.Operation = userdata.OpImport
	if err := r.admitPrivateCall(handoff, item, personal); err != nil {
		t.Fatal(err)
	}
}

func TestPersonalCallsMayCreateOneSideFile(t *testing.T) {
	r, _ := NewRegistry(t.TempDir())
	defer r.Close()
	if err := r.ConfigureUserDataPrivacy(t.Context(), bytes.Repeat([]byte{12}, 32), nil); err != nil {
		t.Fatal(err)
	}
	manifest := userDataProviderManifest(UserDataPluginID)
	root := t.TempDir()
	for _, dir := range accountLayout(manifest).Directories {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	mine, other := "users/"+a+".json.watched", "users/"+b+".json.watched"
	if err := os.WriteFile(filepath.Join(root, other), []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	scope, err := r.documentScope(root, manifest, Request{Kind: "resource", Actor: &Actor{ID: a, Role: "user"}})
	if err != nil {
		t.Fatal(err)
	}
	mount := func(limit int64) *rootedFS {
		t.Helper()
		f, err := openQuotaFS(root, limit)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		f.documents = scope
		return f
	}
	save := func(f *rootedFS, name, text string) wazerosys.Errno {
		file, errno := f.OpenFile(name+".tmp", wazerosys.O_WRONLY|wazerosys.O_TRUNC|wazerosys.O_CREAT, 0600)
		if errno != 0 {
			return errno
		}
		_, errno = file.Write([]byte(text))
		if closed := file.Close(); errno == 0 {
			errno = closed
		}
		if errno != 0 {
			return errno
		}
		return f.Rename(name+".tmp", name)
	}
	f := mount(4096)
	for _, text := range []string{"first text", "second text"} {
		if errno := save(f, mine, text); errno != 0 {
			t.Fatal("the plugin cannot write its side file: ", errno)
		}
		file, errno := f.OpenFile(mine, wazerosys.O_RDONLY, 0)
		if errno != 0 {
			t.Fatal(errno)
		}
		read := make([]byte, 64)
		n, errno := file.Read(read)
		_ = file.Close()
		if errno != 0 || string(read[:n]) != text {
			t.Fatal("read back", string(read[:n]), errno)
		}
		if raw, err := os.ReadFile(filepath.Join(root, mine)); err != nil || !bytes.HasPrefix(raw, []byte(recordPrefix)) || bytes.Contains(raw, []byte(text)) {
			t.Fatal("the side file is not sealed", err)
		}
	}
	for _, name := range []string{other, "users/" + a + ".json.other", "collections/" + a + ".json.watched"} {
		if _, errno := f.OpenFile(name, wazerosys.O_RDONLY, 0); errno == 0 || save(f, name, "x") == 0 {
			t.Fatal("reached", name)
		}
	}
	for _, name := range []string{userdata.ReleaseScheduleTask, userdata.ClearGenerationsTask} {
		task, err := r.documentScope(root, manifest, Request{Kind: "task", Name: name, Actor: &Actor{ID: a, Role: "system"}, userDataCall: &userdata.Call{}})
		if err != nil {
			t.Fatal(err)
		}
		if task.visible(mine) || task.visible(other) {
			t.Fatal(name, "sees a side file")
		}
	}
	if errno := save(mount(1), mine, "too much"); errno == 0 {
		t.Fatal("the side file is outside the storage limit")
	}
}

func TestPrivateStorageContractReview(t *testing.T) {
	m := userDataProviderManifest(UserDataPluginID)
	m.Tasks = []string{userdata.ReleaseScheduleTask}
	layout := accountLayout(m)
	next := m
	next.PrivateStorage = &layout
	if !validPrivateStorage(next) {
		t.Fatal("supported layout rejected")
	}
	if len(UpdateAuthorityWideningFrom(next, Installation{Manifest: m, GrantedPermissions: m.Permissions}, UpdateFromFirstParty)) == 0 {
		t.Fatal("silent storage grant")
	}
	for _, name := range []string{"..", "sub/path", "clear-generations", "clear-generations-established", "users", "bad.tmp"} {
		layout.Directories[1] = name
		if validPrivateStorage(next) {
			t.Fatal("unsafe layout accepted", name)
		}
	}
	layout.Directories[1] = "collections"
	next.ID = "test.another"
	if validPrivateStorage(next) {
		t.Fatal("unsupported host accepted")
	}
}

func TestPrivateDocumentQuotaIncludesBufferedWrites(t *testing.T) {
	for _, limit := range []int64{2*recordOverhead + 5, 0} {
		f, err := openQuotaFS(t.TempDir(), limit)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		f.documents = newDocumentScope()
		open := func(name string) wazerosys.File {
			t.Helper()
			f.documents.grant(name, bytes.Repeat([]byte{1}, 32))
			writer, e := f.OpenFile(name, wazerosys.O_WRONLY|wazerosys.O_TRUNC|wazerosys.O_CREAT, 0600)
			if e != 0 {
				t.Fatal(e)
			}
			return writer
		}
		a, b := open("first"), open("second")
		if n, e := a.Write([]byte("abc")); n != 3 || e != 0 {
			t.Fatal(n, e)
		}
		if n, e := b.Write([]byte("d")); n != 1 || e != 0 {
			t.Fatal(n, e)
		}
		if e := b.Sync(); e != 0 {
			t.Fatal(e)
		}
		if n, e := b.Write([]byte("e")); n != 1 || e != 0 {
			t.Fatal(n, e)
		}
		if e := b.Close(); e != 0 {
			t.Fatal(e)
		}
		_, e := a.Write([]byte("f"))
		if (limit != 0) != (e != 0) || f.documents.failed != (limit != 0) {
			t.Fatal("unexpected buffered quota", limit, e)
		}
		if closed := a.Close(); (limit != 0) != (closed != 0) {
			t.Fatal("failed write could be published", limit, closed)
		}
	}
}
