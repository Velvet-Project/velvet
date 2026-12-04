package extensions

import (
	"context"
	"encoding/hex"
	"errors"
	"testing"
)

func TestApproveGrantsReviewedPermissionsAndEnables(t *testing.T) {
	t.Parallel()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manifest := testManifest()
	manifest.Events, manifest.Tasks, manifest.Routes, manifest.Resources = nil, nil, nil, nil
	manifest.Permissions = []Permission{PermissionCatalogRead}
	digest := hex.EncodeToString(make([]byte, 32))
	if _, err := registry.Install(context.Background(), testOrigin, manifest, []byte("\x00asm"), digest); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Approve(context.Background(), manifest.ID, digest,
		[]Permission{PermissionCatalogRead, PermissionUserData}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an undeclared grant was approved: %v", err)
	}
	item, err := registry.Approve(context.Background(), manifest.ID, digest, []Permission{PermissionCatalogRead})
	if err != nil || item.State != StateEnabled || len(item.GrantedPermissions) != 1 ||
		item.GrantedPermissions[0] != PermissionCatalogRead {
		t.Fatalf("approve: %#v %v", item, err)
	}
	if _, err := registry.Approve(context.Background(), "app.velvetproject.missing", digest, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("approve of a missing plugin: %v", err)
	}
}
