package collections

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// setGalaxyAPIBase points the version lookup at a test server and restores the
// real endpoint afterwards.
func setGalaxyAPIBase(t *testing.T, base string) {
	t.Helper()
	old := galaxyAPIBase
	galaxyAPIBase = strings.TrimRight(base, "/")
	t.Cleanup(func() { galaxyAPIBase = old })
}

func TestSplitCollectionName(t *testing.T) {
	cases := []struct {
		in       string
		ns, name string
		ok       bool
	}{
		{"community.general", "community", "general", true},
		{"  ansible.posix  ", "ansible", "posix", true},
		{"community.general.extra", "community", "general.extra", true},
		{"", "", "", false},
		{"nodot", "", "", false},
		{"community.", "", "", false},
		{".general", "", "", false},
	}
	for _, tc := range cases {
		ns, name, ok := splitCollectionName(tc.in)
		if ns != tc.ns || name != tc.name || ok != tc.ok {
			t.Errorf("splitCollectionName(%q) = (%q, %q, %v), want (%q, %q, %v)",
				tc.in, ns, name, ok, tc.ns, tc.name, tc.ok)
		}
	}
}

func TestFetchLatestResolvesPublishedVersion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/community/general/versions/" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		if got := r.URL.Query().Get("limit"); got != "1" {
			t.Errorf("limit = %q, want 1", got)
		}
		if got := r.URL.Query().Get("ordering"); got != "-version" {
			t.Errorf("ordering = %q, want -version", got)
		}
		_, _ = w.Write([]byte(`{"data":[{"version":"13.5.0"}]}`))
	}))
	defer srv.Close()
	setGalaxyAPIBase(t, srv.URL)

	results, errs := New(t.TempDir()).fetchLatest([]string{CommunityGeneral})
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	entry, ok := results[CommunityGeneral]
	if !ok || entry.Version != "13.5.0" || entry.CheckedAt == 0 {
		t.Fatalf("unexpected result: %+v", results)
	}
}

func TestFetchLatestReportsPerCollectionFailures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/ns/badjson/"):
			_, _ = w.Write([]byte("not json"))
		case strings.Contains(r.URL.Path, "/ns/empty/"):
			_, _ = w.Write([]byte(`{"data":[]}`))
		case strings.Contains(r.URL.Path, "/ns/blank/"):
			_, _ = w.Write([]byte(`{"data":[{"version":"   "}]}`))
		default:
			http.Error(w, "boom", http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	setGalaxyAPIBase(t, srv.URL)

	names := []string{"ns.http500", "ns.badjson", "ns.empty", "ns.blank", "notacollection"}
	results, errs := New(t.TempDir()).fetchLatest(names)
	if len(results) != 0 {
		t.Fatalf("no version may be invented: %+v", results)
	}
	for _, name := range names {
		if errs[name] == nil {
			t.Errorf("expected an error for %q, got none (errs: %v)", name, errs)
		}
	}
}

func TestFetchLatestDoesNotFollowRedirects(t *testing.T) {
	var hits int32
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(`{"data":[{"version":"9.9.9"}]}`))
	}))
	defer redirectTarget.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirectTarget.URL+r.URL.Path, http.StatusFound)
	}))
	defer redirector.Close()
	setGalaxyAPIBase(t, redirector.URL)

	results, errs := New(t.TempDir()).fetchLatest([]string{CommunityGeneral})
	if len(results) != 0 {
		t.Fatalf("no version may be invented from a redirect target: %+v", results)
	}
	if errs[CommunityGeneral] == nil || !strings.Contains(errs[CommunityGeneral].Error(), "HTTP 302") {
		t.Fatalf("expected a non-200 status error, got %v", errs[CommunityGeneral])
	}
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Fatalf("redirect target was hit %d times, want 0", got)
	}
}

func TestFetchLatestSurvivesAnUnreachableGalaxy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()
	setGalaxyAPIBase(t, url)

	results, errs := New(t.TempDir()).fetchLatest([]string{CommunityGeneral})
	if len(results) != 0 || errs[CommunityGeneral] == nil {
		t.Fatalf("an unreachable galaxy must report an error, got results=%v errs=%v", results, errs)
	}
}

func TestFetchLatestReportsMalformedEndpoint(t *testing.T) {
	setGalaxyAPIBase(t, "http://invalid\x7fhost")

	results, errs := New(t.TempDir()).fetchLatest([]string{CommunityGeneral})
	if len(results) != 0 || errs[CommunityGeneral] == nil {
		t.Fatalf("a malformed endpoint must report an error, got results=%v errs=%v", results, errs)
	}
}
