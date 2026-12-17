package dashboard

import (
	"embed"
	"io/fs"

	"github.com/gin-gonic/gin"
)

//go:embed web
var webFiles embed.FS

// WebFS returns the embedded web files with the web directory as the root.
func WebFS() fs.FS {
	root, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic(err)
	}
	return root
}

// PageHeaders is gin middleware that sets Content-Security-Policy to
// "default-src 'self'; frame-ancestors 'none'" and X-Content-Type-Options to
// "nosniff" before calling the next handler.
func PageHeaders(c *gin.Context) {
	c.Header("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Next()
}
