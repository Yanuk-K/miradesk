package ui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/store"
)

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	auth := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer k" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			h(w, r)
		}
	}
	mux := http.NewServeMux()
	(&Server{Store: st, AuthNeeded: true}).Register(mux, auth)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func do(t *testing.T, method, url, body string, authed bool) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	if authed {
		req.Header.Set("Authorization", "Bearer k")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func TestShellAndStaticAreServedWithoutAuth(t *testing.T) {
	ts := newTestServer(t)
	if code, body := do(t, "GET", ts.URL+"/", "", false); code != 200 || !strings.Contains(body, "<html") {
		t.Fatalf("index: %d", code)
	}
	if code, _ := do(t, "GET", ts.URL+"/ui/static/app.js", "", false); code != 200 {
		t.Fatalf("app.js: %d", code)
	}
	if code, body := do(t, "GET", ts.URL+"/ui/api/config", "", false); code != 200 || !strings.Contains(body, `"auth_required":true`) {
		t.Fatalf("config: %d %s", code, body)
	}
}

func TestDashboardsRoundTripNeedsAuth(t *testing.T) {
	ts := newTestServer(t)
	if code, _ := do(t, "GET", ts.URL+"/ui/api/dashboards", "", false); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated read allowed: %d", code)
	}
	if code, body := do(t, "GET", ts.URL+"/ui/api/dashboards", "", true); code != 200 || !strings.Contains(body, `"dashboards":null`) {
		t.Fatalf("empty read: %d %s", code, body)
	}
	if code, _ := do(t, "PUT", ts.URL+"/ui/api/dashboards", `{"not":"an array"}`, true); code != 400 {
		t.Fatalf("non-array accepted: %d", code)
	}
	if code, _ := do(t, "PUT", ts.URL+"/ui/api/dashboards", `[{"id":"d1","name":"Desk"}]`, true); code != 200 {
		t.Fatalf("save: %d", code)
	}
	if _, body := do(t, "GET", ts.URL+"/ui/api/dashboards", "", true); !strings.Contains(body, `"name":"Desk"`) {
		t.Fatalf("saved dashboards not returned: %s", body)
	}
}
