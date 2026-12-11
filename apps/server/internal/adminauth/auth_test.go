package adminauth_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/adminauth"
)

func TestAdministratorSessionsRequireCredentialsAndEndOnLogoutExpiryOrRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, err := adminauth.New("owner", "a-long-test-password")
		if err != nil {
			t.Fatal(err)
		}
		for _, attempt := range [][2]string{{"other", "a-long-test-password"}, {"owner", "wrong"}, {"", ""}} {
			if _, err := service.Login(attempt[0], attempt[1]); err == nil {
				t.Fatal("accepted incorrect credentials")
			}
		}
		first, err := service.Login("owner", "a-long-test-password")
		if err != nil {
			t.Fatal(err)
		}
		second, err := service.Login("owner", "a-long-test-password")
		if err != nil || first.AccessToken == second.AccessToken {
			t.Fatal("sessions must have independent credentials")
		}
		if _, ok := service.Session(first.AccessToken); !ok {
			t.Fatal("new session rejected")
		}
		if _, ok := service.Session(first.AccessToken + "x"); ok {
			t.Fatal("changed session accepted")
		}
		service.Revoke(first.AccessToken)
		if _, ok := service.Session(first.AccessToken); ok {
			t.Fatal("signed-out session accepted")
		}
		if _, ok := service.Session(second.AccessToken); !ok {
			t.Fatal("sign-out revoked another device")
		}
		restarted, err := adminauth.New("owner", "changed-test-password")
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := restarted.Session(second.AccessToken); ok {
			t.Fatal("previous process session accepted after recovery")
		}
		if _, err := restarted.Login("owner", "a-long-test-password"); err == nil {
			t.Fatal("old password accepted after recovery")
		}
		time.Sleep(adminauth.SessionLifetime + time.Second)
		if _, ok := service.Session(second.AccessToken); ok {
			t.Fatal("expired session accepted")
		}
	})
}

func TestAdministratorConfigurationRejectsPartialOrUnusableCredentials(t *testing.T) {
	for _, credentials := range [][2]string{{"", ""}, {"owner", ""}, {"", "a-long-test-password"}, {"owner", "short"}, {" owner", "a-long-test-password"}} {
		if _, err := adminauth.New(credentials[0], credentials[1]); err == nil {
			t.Fatal("accepted unusable administrator credentials")
		}
	}
}
