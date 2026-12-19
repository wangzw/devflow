package host

import (
	"bytes"
	"fmt"
	"io/fs"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/wangzw/devflow/internal/dashboard"
)

const (
	replayPageLayerName = "dashboard-replay-page"
	replayPageFile      = "replay/index.html"
)

func replayPageMiddleware() (gin.HandlerFunc, error) {
	page, err := fs.ReadFile(dashboard.WebFS(), replayPageFile)
	if err != nil {
		return nil, fmt.Errorf("reading embedded replay page: %w", err)
	}
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		method := c.Request.Method
		if (method != http.MethodGet && method != http.MethodHead) || (path != "/replay" && path != "/replay/") {
			c.Next()
			return
		}
		c.Header("Cache-Control", "no-cache")
		http.ServeContent(c.Writer, c.Request, "index.html", time.Time{}, bytes.NewReader(page))
		c.Abort()
	}, nil
}
