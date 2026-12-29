package chatgpt

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestCatalogCacheReplacement(t *testing.T) {
	m := connectedManager(t)
	body := `{"models":[{"visibility":"list","slug":"visible"}]}`
	http.DefaultTransport = mockHTTP(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet {
			t.Fatal("unexpected inference")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	checkErr(t, m.Sync(t.Context()))
	s := m.Status()
	tr := bindTest(t, m, 1)
	for _, bad := range []string{`{"models":[]}!`, `{"models":[]} {}`, `{"models":[]}` + strings.Repeat(" ", 4<<20)} {
		body = bad
		if m.Sync(t.Context()) == nil || !m.Status().SyncedAt.Equal(s.SyncedAt) || !m.RouteAvailable(s.ProviderID, "visible") {
			t.Fatal("invalid catalog replaced last successful snapshot")
		}
	}
	body = `{"models":[]}`
	checkErr(t, m.Sync(t.Context()))
	if m.RouteAvailable(s.ProviderID, "visible") || m.WithCatalog(s.AuthorizedAt, "visible", func(uint) error { return nil }) == nil {
		t.Fatal("removed model still available")
	}
	if _, err := tr.RoundTrip(responseRequest(t.Context(), `{"model":"visible"}`)); err == nil {
		t.Fatal("previous binding dispatched removed model")
	}
}
