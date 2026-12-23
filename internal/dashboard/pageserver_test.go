package dashboard

import (
	"bytes"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func init() {
	gin.SetMode(gin.TestMode)
}

func servePage(t *testing.T, api http.Handler) string {
	t.Helper()
	files := http.FileServerFS(WebFS())
	engine := gin.New()
	engine.Use(PageHeaders)
	engine.HandleMethodNotAllowed = true
	engine.GET("/*path", func(c *gin.Context) {
		if serveReplayPage(c.Writer, c.Request) {
			return
		}
		switch c.Request.URL.Path {
		case "/api/v1/dashboard", "/api/v1/replay", "/api/v1/replay/telemetry":
			api.ServeHTTP(c.Writer, c.Request)
			return
		}
		if strings.HasPrefix(c.Request.URL.Path, observePathPrefix) {
			api.ServeHTTP(c.Writer, c.Request)
			return
		}
		files.ServeHTTP(c.Writer, c.Request)
	})
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)
	return server.URL
}

func serveReplayPage(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path == "/replay" {
		location := "/replay/"
		if query := r.URL.RawQuery; query != "" {
			location += "?" + query
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusMovedPermanently)
		return true
	}
	if r.URL.Path != "/replay/" {
		return false
	}
	page, err := fs.ReadFile(WebFS(), "replay/index.html")
	if err != nil {
		http.Error(w, "replay page unavailable", http.StatusInternalServerError)
		return true
	}
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(page))
	return true
}

func sample(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "page", name+".json"))
	if err != nil {
		t.Fatalf("read sample %s: %v", name, err)
	}
	return data
}
