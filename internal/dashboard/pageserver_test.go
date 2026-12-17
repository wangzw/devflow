package dashboard

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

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
		if c.Request.URL.Path == "/api/v1/dashboard" {
			api.ServeHTTP(c.Writer, c.Request)
			return
		}
		files.ServeHTTP(c.Writer, c.Request)
	})
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)
	return server.URL
}

func sample(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "page", name+".json"))
	if err != nil {
		t.Fatalf("read sample %s: %v", name, err)
	}
	return data
}
