package httpapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestWorkerReleasePairs(t *testing.T) {
	s := &Server{downloadPath: t.TempDir()}
	if got := s.workerDownloads(); got == nil || len(got) != 0 {
		t.Fatal("fresh installations should have an empty download list")
	}
	dir := filepath.Join(s.downloadPath, "worker")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const primary = "nbco-worker-darwin-amd64"
	const another = "nbco-worker-windows-arm64.exe"
	write(primary, "application")
	write(primary+".sha256", "digest")
	write(another, "application")
	write(another+".sha256", "")
	write("local-only", "private")
	write("local-only.sha256", "digest")
	if got := s.workerDownloads(); !slices.Equal(got, []string{primary}) {
		t.Errorf("incomplete release shown: %v", got)
	}
	write(another+".sha256", "digest")
	if got := s.workerDownloads(); !slices.Equal(got, []string{primary, another}) {
		t.Errorf("complete release missing: %v", got)
	}
	h := s.Handler()
	for _, tc := range []struct {
		name   string
		status int
	}{{primary, 200}, {another, 200}, {another + ".sha256", 200}, {"local-only", 404}, {primary + ".sha256.sha256", 404}, {"local-only.sha256", 404}} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/downloads/worker/"+tc.name, nil))
		if w.Code != tc.status {
			t.Errorf("GET %s = %d", tc.name, w.Code)
		}
		if got := w.Result().Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("GET %s Cache-Control = %q", tc.name, got)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/downloads/worker/"+another+"?download=1", nil)
	req.Header.Set("Range", "bytes=0-2")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusPartialContent || w.Body.String() != "app" || w.Result().Header.Get("Cache-Control") != "no-store" {
		t.Errorf("partial download = %d %s %q", w.Code, w.Result().Header.Get("Cache-Control"), w.Body.String())
	}
}
