package extensions

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestBackupFromBeforeTheMoveRestoresUnderTheCurrentID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// A server from before the move backs up a plugin under its legacy ID.
	source, _, _ := renameFixture(t, OfficialOrigin("official", "signer"))
	before := actorIDs(t, source, legacyRenameID)
	var identity, packageArchive, owned bytes.Buffer
	if err := source.ExportIdentity(ctx, &identity); err != nil {
		t.Fatal(err)
	}
	if err := source.ExportBackupPackage(ctx, legacyRenameID, &packageArchive); err != nil {
		t.Fatal(err)
	}
	if err := source.Export(ctx, legacyRenameID, &owned); err != nil {
		t.Fatal(err)
	}

	target, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := target.RestoreIdentity(ctx, &identity); err != nil {
		t.Fatal(err)
	}
	ownedBytes := owned.Bytes()
	if err := target.RestoreBackupBundle(ctx, bytes.NewReader(packageArchive.Bytes()), bytes.NewReader(ownedBytes),
		sha256Hex(ownedBytes)); err != nil {
		t.Fatal(err)
	}
	items, err := target.List(ctx)
	if err != nil || len(items) != 1 || items[0].Manifest.ID != movedRenameID || items[0].State != StateAwaitingReview {
		t.Fatalf("restored installation: %#v %v", items, err)
	}
	state, err := os.ReadFile(filepath.Join(target.extensionRoot(movedRenameID), "data", "state.json"))
	if err != nil || string(state) != `{"kept":true}` {
		t.Fatalf("restored owned data: %q %v", state, err)
	}
	if identityID, err := target.IdentityID(movedRenameID); err != nil || identityID != legacyRenameID {
		t.Fatalf("restored identity: %q %v", identityID, err)
	}
	if after := actorIDs(t, target, movedRenameID); after != before {
		t.Fatalf("restored pseudonyms changed: %v %v", before, after)
	}
	// Restoring the same backup again changes nothing.
	if err := target.RestoreBackupBundle(ctx, bytes.NewReader(packageArchive.Bytes()), bytes.NewReader(ownedBytes),
		sha256Hex(ownedBytes)); err != nil {
		t.Fatalf("repeat restore: %v", err)
	}
}
