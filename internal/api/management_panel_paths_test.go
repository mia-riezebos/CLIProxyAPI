package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestManagementPanelServedAtEveryPanelPath(t *testing.T) {
	staticDir := t.TempDir()
	t.Setenv("MANAGEMENT_STATIC_PATH", staticDir)
	if err := os.WriteFile(filepath.Join(staticDir, "management.html"), []byte("<html>management app</html>"), 0o600); err != nil {
		t.Fatalf("write management asset: %v", err)
	}
	server := newTestServer(t)

	for _, path := range []string{"/management.html", "/app", "/dashboard"} {
		rr := httptest.NewRecorder()
		server.engine.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		if rr.Code != http.StatusOK || rr.Body.String() != "<html>management app</html>" {
			t.Fatalf("GET %s = %d %q, want the panel", path, rr.Code, rr.Body.String())
		}
	}
}
