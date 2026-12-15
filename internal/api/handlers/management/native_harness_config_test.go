package management

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestConfigV8PutRoutingNativeHarness(t *testing.T) {
	gin.SetMode(gin.TestMode)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("config-version: 8\nserver: {port: 8317}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{cfg: cfg, configFilePath: path}
	router := gin.New()
	router.PUT("/v8/management/config/*path", h.ConfigV8)

	body := `{"claude":["claude"],"antigravity":["gemini"],"gemini-cli":["gemini"]}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/v8/management/config/routing/native-harness", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT routing/native-harness: status=%d body=%s", rec.Code, rec.Body.String())
	}

	saved, err := config.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"claude": {"claude"}, "antigravity": {"gemini"}, "gemini-cli": {"gemini"}}
	if !reflect.DeepEqual(saved.Routing.NativeHarness, want) {
		t.Fatalf("saved native-harness = %v, want %v", saved.Routing.NativeHarness, want)
	}
}
