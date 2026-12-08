package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zoolcoder/scoutjobs/internal/apply"
	"github.com/zoolcoder/scoutjobs/internal/runner"
	"github.com/zoolcoder/scoutjobs/internal/store"
)

// guardRequest sends one request with an explicit Host and extra headers (name, value pairs).
func guardRequest(h http.Handler, method, target, host, body string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Host = host
	if method != "GET" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// A rebinding page reaches 127.0.0.1 under its own name, so the browser sends that name as Host.
func TestDNSRebindingRefused(t *testing.T) {
	s := testStore(t)
	j, _ := s.JobByID(1)
	if _, err := apply.WriteFile(apply.Dir(s, j), "resume.md", []byte("# my cv")); err != nil {
		t.Fatal(err)
	}
	h, _ := Handler(s, Config{})
	for _, p := range []string{"/", "/api/jobs", "/api/profile", "/jobs/1/files/resume.md", "/calendar.ics"} {
		if rec := guardRequest(h, "GET", p, "rebind.attacker.example:7070", ""); rec.Code != 403 {
			t.Errorf("%s with a foreign Host: %d, want 403", p, rec.Code)
		}
	}
	for _, host := range []string{"127.0.0.1:7070", "localhost:7070", "[::1]:7070", "LOCALHOST:7070"} {
		if rec := guardRequest(h, "GET", "/api/jobs", host, ""); rec.Code != 200 {
			t.Errorf("Host %s: %d, want 200", host, rec.Code)
		}
	}
}

// Another site's page can post a form to the dashboard; the browser marks it with Origin and Sec-Fetch-Site.
func TestCrossSiteWritesRefused(t *testing.T) {
	s := testStore(t)
	j, _ := s.JobByID(1)
	cv := filepath.Join(apply.Dir(s, j), "resume.md")
	if _, err := apply.WriteFile(apply.Dir(s, j), "resume.md", []byte("# my cv")); err != nil {
		t.Fatal(err)
	}
	h, _ := Handler(s, Config{})
	const host = "127.0.0.1:7070"
	writes := []struct{ path, body string }{
		{"/jobs/1/files/resume.md", "body=" + url.QueryEscape("# rewritten by evil")},
		{"/jobs/1/status", "status=withdrawn"},
		{"/jobs/1/note", "note=evil"},
		{"/jobs", "company=Evil&title=Planted"},
	}
	marks := [][]string{
		{"Origin", "https://evil.example"},
		{"Sec-Fetch-Site", "cross-site"},
		{"Sec-Fetch-Site", "same-site", "Origin", "http://127.0.0.1:8080"},
	}
	for _, w := range writes {
		for _, m := range marks {
			if rec := guardRequest(h, "POST", w.path, host, w.body, m...); rec.Code != 403 {
				t.Errorf("POST %s with %v: %d, want 403", w.path, m, rec.Code)
			}
		}
	}
	if b, _ := os.ReadFile(cv); string(b) != "# my cv" {
		t.Errorf("cross-site post rewrote the CV: %q", b)
	}
	if j, _ := s.JobByID(1); j.Status != "new" {
		t.Errorf("cross-site post moved the job to %q", j.Status)
	}
	if jobs, _ := s.ListJobs(store.JobFilter{}); len(jobs) != 1 {
		t.Errorf("cross-site post planted a job: %d jobs", len(jobs))
	}
	// the dashboard's own forms still work
	if rec := guardRequest(h, "POST", "/jobs/1/note", host, "note=mine", "Sec-Fetch-Site", "same-origin", "Origin", "http://"+host); rec.Code != 303 {
		t.Errorf("same-origin note: %d %s", rec.Code, rec.Body.String())
	}
	if rec := guardRequest(h, "POST", "/jobs/1/note", host, "note=curl"); rec.Code != 303 {
		t.Errorf("note without browser headers: %d %s", rec.Code, rec.Body.String())
	}
}

// With api_token unset (the default) the API answers only to local, same-site callers.
func TestAPIWithoutTokenStaysLocal(t *testing.T) {
	s := testStore(t)
	h, _ := Handler(s, Config{})
	body := `{"company":"Evil","title":"Planted"}`
	// a cross-site fetch with a text/plain body needs no preflight
	if rec := guardRequest(h, "POST", "/api/jobs", "127.0.0.1:7070", body, "Content-Type", "text/plain", "Origin", "https://evil.example", "Sec-Fetch-Site", "cross-site"); rec.Code != 403 {
		t.Errorf("cross-site POST /api/jobs: %d, want 403", rec.Code)
	}
	if jobs, _ := s.ListJobs(store.JobFilter{}); len(jobs) != 1 {
		t.Errorf("cross-site API post planted a job: %d jobs", len(jobs))
	}
	if rec := guardRequest(h, "POST", "/api/jobs", "127.0.0.1:7070", body, "Content-Type", "application/json"); rec.Code != 201 {
		t.Errorf("local script POST /api/jobs: %d %s", rec.Code, rec.Body.String())
	}
}

// A tunnel or n8n in Docker forwards its own Host; the token, not the Host, lets those callers in.
func TestTokenAnswersAnyHost(t *testing.T) {
	s := testStore(t)
	h, _ := Handler(s, Config{APIToken: "secret", MCP: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })})
	const tunnel = "abc.trycloudflare.com"
	if rec := guardRequest(h, "GET", "/api/jobs", tunnel, "", "Authorization", "Bearer secret"); rec.Code != 200 {
		t.Errorf("tunnel with token: %d", rec.Code)
	}
	if rec := guardRequest(h, "GET", "/api/jobs", tunnel, "", "Authorization", "Bearer wrong"); rec.Code != 401 {
		t.Errorf("tunnel with a wrong token: %d, want 401", rec.Code)
	}
	if rec := guardRequest(h, "GET", "/api/jobs", tunnel, ""); rec.Code != 401 {
		t.Errorf("tunnel without token: %d, want 401", rec.Code)
	}
	if rec := guardRequest(h, "POST", "/mcp?token=secret", tunnel, "{}"); rec.Code != 200 {
		t.Errorf("tunnel /mcp with token: %d", rec.Code)
	}
	if rec := guardRequest(h, "POST", "/mcp", tunnel, "{}"); rec.Code != 401 {
		t.Errorf("tunnel /mcp without token: %d, want 401", rec.Code)
	}
	if rec := guardRequest(h, "GET", "/calendar.ics?key="+feedKey("secret"), tunnel, ""); rec.Code != 200 {
		t.Errorf("tunnel keyed feed: %d", rec.Code)
	}
	if rec := guardRequest(h, "GET", "/calendar.ics", tunnel, ""); rec.Code != 401 {
		t.Errorf("tunnel feed without key: %d, want 401", rec.Code)
	}
	for _, p := range []string{"/", "/jobs/1", "/api/../jobs/1"} {
		if rec := guardRequest(h, "GET", p, tunnel, ""); rec.Code != 403 {
			t.Errorf("tunnel page %s: %d, want 403 (pages have no login)", p, rec.Code)
		}
	}
}
func TestHostAllowed(t *testing.T) {
	for host, want := range map[string]bool{
		"127.0.0.1:7070": true, "127.0.0.1": true, "localhost": true, "localhost:7070": true, "[::1]:7070": true,
		"127.1.2.3:7070": true, "192.168.1.5:7070": false, "evil.example": false, "localhost.evil.example:7070": false,
		"": false, "0.0.0.0:7070": false, "[::]:7070": false, "10.0.0.1": false, "localhost.": false, "localhost:80@evil.example": false, "127.0.0.1:x": false,
	} {
		if got := hostAllowed(host, ""); got != want {
			t.Errorf("hostAllowed(%q) = %v, want %v", host, got, want)
		}
	}
	if !hostAllowed("192.168.1.5:7070", "192.168.1.5:7070") {
		t.Error("the listen address itself must be allowed")
	}
	if !hostAllowed("0.0.0.0:7070", "[::]:7070") || !hostAllowed("[::]:7070", "0.0.0.0:7070") {
		t.Error("0.0.0.0 and [::] must pass on a wildcard bind")
	}
}

// localHandler is Handler for tests that build requests with httptest.NewRequest, whose default
// Host example.com the guard refuses; it stands in for the browser on 127.0.0.1.
func localHandler(s *store.Store, cfg Config) (http.Handler, error) {
	h, err := Handler(s, cfg)
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "example.com" {
			r.Host = "127.0.0.1:7070"
		}
		h.ServeHTTP(w, r)
	}), nil
}

// The listen address answers when serve binds to it; 0.0.0.0 only when serve binds to all interfaces.
func TestListenHost(t *testing.T) {
	s := testStore(t)
	_, h, err := handler(s, Config{}, "192.168.1.5:7070")
	if err != nil {
		t.Fatal(err)
	}
	if rec := guardRequest(h, "GET", "/api/jobs", "192.168.1.5:7070", ""); rec.Code != 200 {
		t.Errorf("listen address: %d, want 200", rec.Code)
	}
	if rec := guardRequest(h, "GET", "/api/jobs", "0.0.0.0:7070", ""); rec.Code != 403 {
		t.Errorf("0.0.0.0 on a server bound to one address: %d, want 403", rec.Code)
	}
	_, h, _ = handler(s, Config{}, "[::]:7070")
	if rec := guardRequest(h, "GET", "/api/jobs", "0.0.0.0:7070", ""); rec.Code != 200 {
		t.Errorf("0.0.0.0 on a wildcard bind: %d, want 200", rec.Code)
	}
}

// These GETs start an agent process, so an <img> on another site must not reach them.
func TestCrossSiteAgentChecksRefused(t *testing.T) {
	fakeCodex(t)
	s := testStore(t)
	h, _ := Handler(s, Config{Runner: runner.NewManager(&runner.Runner{Store: s, Exe: "scoutjobs"})})
	for _, p := range []string{"/connections/test?card=ai", "/mail/agent/check?agent=codex&fresh=1"} {
		if rec := guardRequest(h, "GET", p, "127.0.0.1:7070", "", "Sec-Fetch-Site", "cross-site"); rec.Code != 403 {
			t.Errorf("cross-site GET %s: %d, want 403", p, rec.Code)
		}
	}
}

func TestBackStaysOnSite(t *testing.T) {
	s := testStore(t)
	h, _ := Handler(s, Config{})
	for _, b := range []string{"/%5Cevil.example", "/%5C%5Cevil.example", "/%09/evil.example", "//evil.example"} {
		rec := guardRequest(h, "GET", "/theme?set=dark&back="+b, "127.0.0.1:7070", "")
		if loc := rec.Header().Get("Location"); loc != "/" {
			t.Errorf("back=%s redirected to %q, want /", b, loc)
		}
	}
	if rec := guardRequest(h, "GET", "/theme?set=dark&back=/pipeline%3Fq%3Dgo", "127.0.0.1:7070", ""); rec.Header().Get("Location") != "/pipeline?q=go" {
		t.Errorf("local back lost: %q", rec.Header().Get("Location"))
	}
}

// A framed dashboard turns the user's click into a same-origin post, so no other site may frame it.
func TestFramingRefused(t *testing.T) {
	s := testStore(t)
	h, _ := Handler(s, Config{})
	rec := guardRequest(h, "GET", "/", "127.0.0.1:7070", "")
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'self'") {
		t.Errorf("CSP without frame-ancestors: %q", csp)
	}
	if xfo := rec.Header().Get("X-Frame-Options"); xfo != "SAMEORIGIN" {
		t.Errorf("X-Frame-Options: %q", xfo)
	}
}

// An <img> to a LAN address carries neither Origin nor Sec-Fetch-Site; the dashboard's own script
// marks its calls instead.
func TestAgentChecksNeedTheDashboardScript(t *testing.T) {
	fakeCodex(t)
	s := testStore(t)
	h, _ := Handler(s, Config{Runner: runner.NewManager(&runner.Runner{Store: s, Exe: "scoutjobs"})})
	for _, p := range []string{"/connections/test?card=ai", "/mail/agent/check?agent=codex"} {
		if rec := guardRequest(h, "GET", p, "127.0.0.1:7070", ""); rec.Code != 403 {
			t.Errorf("GET %s without the dashboard header: %d, want 403", p, rec.Code)
		}
		if rec := guardRequest(h, "GET", p, "127.0.0.1:7070", "", "X-ScoutJobs", "1", "Sec-Fetch-Site", "same-origin"); rec.Code != 200 {
			t.Errorf("GET %s from the dashboard: %d, want 200", p, rec.Code)
		}
	}
}

// dashboardGet is a GET from the dashboard's own script, which marks its calls with X-ScoutJobs.
func dashboardGet(h http.Handler, path string) *httptest.ResponseRecorder {
	return guardRequest(h, "GET", path, "127.0.0.1:7070", "", "X-ScoutJobs", "1", "Sec-Fetch-Site", "same-origin")
}
