package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/devicecredential"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// grantExtensions lists one enabled protocol plugin and, like the
// registry, stops for a canceled request.
type grantExtensions struct {
	ExtensionStore
	enabled bool
}

func (store *grantExtensions) List(ctx context.Context) ([]extensions.Installation, error) {
	if err := ctx.Err(); err != nil || !store.enabled {
		return nil, err
	}
	return []extensions.Installation{{State: extensions.StateEnabled, Digest: "digest",
		Origin:             extensions.OfficialOrigin("official", "signer"),
		GrantedPermissions: []extensions.Permission{extensions.PermissionProtocolServe},
		Manifest:           extensions.Manifest{ID: "org.example.protocol", Protocol: &extensions.ProtocolDeclaration{}}}}, nil
}

func (*grantExtensions) InvokeProtocol(context.Context, string, json.RawMessage) (extensions.Response, error) {
	return extensions.Response{}, nil
}

func (*grantExtensions) ProtocolUserID(string, string, string) (string, error) { return "", nil }

// grantCredentials calls leave during the lookup and then answers.
type grantCredentials struct {
	devicecredential.Store
	leave  func()
	listed []storage.DeviceCredential
	decide bool
}

func (store *grantCredentials) ListDeviceCredentials(ctx context.Context, _, _ string, _ time.Time) ([]storage.DeviceCredential, error) {
	store.leave()
	if err := ctx.Err(); err != nil && !store.decide {
		return nil, err
	}
	return store.listed, nil
}

func TestAbortedRequestKeepsAProtocolResourceGrant(t *testing.T) {
	token := strings.Repeat("t", 43)
	digest := sha256.Sum256([]byte(token))
	for name, test := range map[string]struct {
		leaveFirst, disabled, decide, stay, listed, kept bool
	}{
		"left before the plugin lookup":     {leaveFirst: true, kept: true},
		"left during the credential lookup": {kept: true},
		"stayed, credential listed":         {stay: true, listed: true, kept: true},
		"left, credential revoked":          {decide: true},
		"stayed, credential revoked":        {stay: true},
		"stayed, plugin disabled":           {stay: true, disabled: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, leave := context.WithCancel(context.Background())
			defer leave()
			credentials := &grantCredentials{leave: leave, decide: test.decide}
			if test.stay {
				credentials.leave = func() {}
			}
			if test.listed {
				credentials.listed = []storage.DeviceCredential{{ID: "credential"}}
			}
			service, err := devicecredential.New(credentials, make([]byte, 32), "production", 0)
			if err != nil {
				t.Fatal(err)
			}
			handler := NewTestHandler(t, Dependencies{Extensions: &grantExtensions{enabled: !test.disabled},
				DeviceCredentials: service})
			handler.protocolHost.grants.grants[digest] = &protocolGrant{extensionID: "org.example.protocol", digest: "digest",
				principal: Principal{Kind: PrincipalUserDevice, CredentialID: "credential"}, expiresAt: time.Now().Add(time.Hour)}
			if test.leaveFirst {
				leave()
			}
			request := httptest.NewRequest("GET", "/api/v1/protocol-resources/"+token, nil).WithContext(ctx)
			request.SetPathValue("grant", token)
			handler.serveProtocolGrant(httptest.NewRecorder(), request)
			if _, kept := handler.protocolHost.grants.grants[digest]; kept != test.kept {
				t.Fatalf("grant kept: %t, want %t", kept, test.kept)
			}
		})
	}
}
