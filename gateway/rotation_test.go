package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/synctest"

	"golang.org/x/oauth2"
	"waddleby.local/waddleby/settings"
)

func TestConcurrentRotatingGrant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := Service{Root: t.TempDir()}
		c.useProviders(&providerSet{google: []GoogleApp{{ClientID: "fixture", Endpoint: oauth2.Endpoint{TokenURL: "https://fixture.invalid/token", AuthStyle: oauth2.AuthStyleInParams}}}})
		e := settings.Entry{ID: "rotation", GrantID: "grant", Token: `{"client_id":"fixture","refresh_token":"original"}`}
		dir := c.accountDir("gmail")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := settings.Save(dir, "config", settings.File{Entries: []settings.Entry{e}}); err != nil {
			t.Fatal(err)
		}
		release := make(chan struct{})
		old := noRedirect
		defer func() { noRedirect = old }()
		calls := 0
		noRedirect = &http.Client{Transport: googleTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls > 1 {
				return nil, errors.New("refresh credential already consumed")
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"access_token":"access","refresh_token":"rotated","expires_in":3600}`))}, nil
		})}
		dst := googleTarget("gmail", e)
		owner, stop := context.WithCancel(t.Context())
		ownerDone := make(chan error, 1)
		go func() { _, err := c.accountToken(owner, dst); ownerDone <- err }()
		synctest.Wait()
		waiterDone := make(chan string, 1)
		go func() {
			access, err := c.accountToken(t.Context(), dst)
			if err != nil {
				t.Error(err)
			}
			waiterDone <- access
		}()
		synctest.Wait()
		stop()
		synctest.Wait()
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := c.accountToken(canceled, dst); !errors.Is(err, context.Canceled) {
			t.Error("waiting caller ignored cancellation")
		}
		close(release)
		if err := <-ownerDone; !errors.Is(err, context.Canceled) {
			t.Error("initiator lost cancellation", err)
		}
		if <-waiterDone != "access" || calls != 1 {
			t.Fatalf("expected one shared refresh with a live waiter, got %d refresh calls", calls)
		}
	})
}
