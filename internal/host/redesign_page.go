package host

import (
	"bytes"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/wangzw/devflow/internal/dashboard"
)

const (
	redesignPageLayerName = "dashboard-redesign-page"
	redesignPageFile      = "redesign/index.html"
	redesignPagePrefix    = "/redesign/"
)

func redesignPageMiddleware() (gin.HandlerFunc, error) {
	fsys := dashboard.WebFS()
	page, err := fs.ReadFile(fsys, redesignPageFile)
	if err != nil {
		return nil, fmt.Errorf("reading embedded redesign page: %w", err)
	}
	return func(c *gin.Context) {
		method := c.Request.Method
		if method != http.MethodGet && method != http.MethodHead {
			c.Next()
			return
		}
		path := c.Request.URL.Path
		if path == "/redesign" {
			target := redesignPagePrefix
			if c.Request.URL.RawQuery != "" {
				target += "?" + c.Request.URL.RawQuery
			}
			http.Redirect(c.Writer, c.Request, target, http.StatusPermanentRedirect)
			c.Abort()
			return
		}
		if path == redesignPagePrefix {
			c.Header("Cache-Control", "no-cache")
			http.ServeContent(c.Writer, c.Request, "index.html", time.Time{}, bytes.NewReader(page))
			c.Abort()
			return
		}
		if !strings.HasPrefix(path, redesignPagePrefix) {
			c.Next()
			return
		}
		relative := strings.TrimPrefix(path, redesignPagePrefix)
		if relative == "" || relative == "." || !fs.ValidPath(relative) {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		info, statErr := fs.Stat(fsys, "redesign/"+relative)
		if statErr != nil || info.IsDir() {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		c.Next()
	}, nil
}
