// Package host implements the devflow service's HTTP host.
package host

import (
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/log"
)

const (
	guardAllowedDetail           = "only IP addresses, localhost, or the local hostname are accepted"
	guardAllowedNoHostnameDetail = "only IP addresses or localhost are accepted"
)

func hostGuard(hostname string) gin.HandlerFunc {
	local := normalizeHostnameForGuard(hostname)
	var warnOnce sync.Once

	return func(c *gin.Context) {
		if local == "" {
			warnOnce.Do(func() {
				log.FromContext(c.Request.Context()).Warn(
					"local hostname is unavailable; only IP addresses and localhost are accepted")
			})
		}
		raw := c.Request.Host
		if !hostHeaderAllowed(raw, local) {
			speedhttp.Fail(c, speedhttp.Problem{
				Status: http.StatusForbidden,
				Detail: hostRefusalDetail(raw, local),
			})
			return
		}
		c.Next()
	}
}

func hostHeaderAllowed(raw, hostname string) bool {
	host, ok := parseHostHeader(raw)
	if !ok {
		return false
	}
	if net.ParseIP(host) != nil {
		return true
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	return hostname != "" && strings.EqualFold(host, hostname)
}

func parseHostHeader(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	if strings.HasPrefix(raw, "[") {
		end := strings.IndexByte(raw, ']')
		if end < 0 {
			return "", false
		}
		inside := raw[1:end]
		if inside == "" || !strings.Contains(inside, ":") || net.ParseIP(inside) == nil {
			return "", false
		}
		rest := raw[end+1:]
		switch {
		case rest == "":
			return inside, true
		case strings.HasPrefix(rest, ":"):
			if !validHostPort(rest[1:]) {
				return "", false
			}
			return inside, true
		default:
			return "", false
		}
	}
	if strings.ContainsAny(raw, "[]") {
		return "", false
	}

	var host string
	switch strings.Count(raw, ":") {
	case 0:
		host = raw
	case 1:
		parsedHost, port, err := net.SplitHostPort(raw)
		if err != nil || parsedHost == "" || !validHostPort(port) {
			return "", false
		}
		host = parsedHost
	default:
		// More than one colon can only be an unbracketed IPv6 address; a
		// port after one is read as part of a longer IPv6 address.
		if net.ParseIP(raw) == nil {
			return "", false
		}
		return raw, true
	}
	host = strings.TrimSuffix(host, ".")
	if host == "" {
		return "", false
	}
	return host, true
}

func validHostPort(port string) bool {
	if port == "" {
		return false
	}
	for i := 0; i < len(port); i++ {
		if port[i] < '0' || port[i] > '9' {
			return false
		}
	}
	_, err := strconv.ParseUint(port, 10, 16)
	return err == nil
}

func normalizeHostnameForGuard(hostname string) string {
	return strings.TrimSuffix(hostname, ".")
}

func hostRefusalDetail(raw, hostname string) string {
	allowed := guardAllowedDetail
	if hostname == "" {
		allowed = guardAllowedNoHostnameDetail
	}
	return "Host " + strconv.Quote(raw) + " is not allowed: " + allowed
}
