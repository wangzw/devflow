//go:build l3test

package train

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	speedhttp "github.com/vislake/speed/pkg/http"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
)

const (
	l3TestBurstPath        = "/api/v1/l3test/trains/burst"
	l3TestSocketSndBufPath = "/api/v1/l3test/trains/socket-sndbuf"
)

type l3TestSocketSndBufRequest struct {
	Port  int `json:"port"`
	Bytes int `json:"bytes"`
}

type l3TestSocketSndBufResponse struct {
	Inode      string `json:"inode"`
	FD         int    `json:"fd"`
	SendBuffer int    `json:"send_buffer"`
}

type l3TestBurstRequest struct {
	Project     string `json:"project"`
	Target      string `json:"target"`
	Count       int    `json:"count"`
	Reason      string `json:"reason"`
	RequestedBy string `json:"requested_by"`
}

type l3TestBurstResponse struct {
	Count  int   `json:"count"`
	Cursor int64 `json:"cursor"`
}

// registerL3TestRoutes installs the l3test-only test controls. The burst route
// appends alternating target_paused and target_resumed events through the real
// actor commit path in one transaction, matching the payloads pause and resume
// write, so L3 tests can generate byte-bounded backpressure without one HTTP
// round trip per event. The socket route shrinks the listening socket's send
// buffer so a blocked MCP event write triggers the real speed write timeout
// without generating megabytes of stored events.
func registerL3TestRoutes(endpoint speedhttp.Endpoint, _ speedhttp.Spec, m *Manager) {
	if m == nil {
		return
	}
	endpoint.Route(http.MethodPost, l3TestBurstPath, func(c *gin.Context) {
		serveL3TestBurst(c, m)
	})
	endpoint.Route(http.MethodPost, l3TestSocketSndBufPath, serveL3TestSocketSndBuf)
}

func serveL3TestSocketSndBuf(c *gin.Context) {
	var req l3TestSocketSndBufRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		apperr.Fail(c, newInvalidRequestProblem("socket send buffer request body must be a JSON object", nil))
		return
	}
	if req.Port <= 0 || req.Port > 65535 {
		apperr.Fail(c, newInvalidRequestProblem("socket port must be between 1 and 65535", nil))
		return
	}
	if req.Bytes <= 0 {
		apperr.Fail(c, newInvalidRequestProblem("socket send buffer must be positive", nil))
		return
	}
	inode, err := l3TestListeningInode(req.Port)
	if err != nil {
		apperr.Fail(c, newInternalProblem(nil, err))
		return
	}
	fd, err := l3TestSocketFD(inode)
	if err != nil {
		apperr.Fail(c, newInternalProblem(nil, err))
		return
	}
	if err := syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_SNDBUF, req.Bytes); err != nil {
		apperr.Fail(c, newInternalProblem(nil, fmt.Errorf("setting SO_SNDBUF=%d on fd %d: %w", req.Bytes, fd, err)))
		return
	}
	sendBuffer, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_SNDBUF)
	if err != nil {
		apperr.Fail(c, newInternalProblem(nil, fmt.Errorf("reading SO_SNDBUF on fd %d: %w", fd, err)))
		return
	}
	if sendBuffer <= 0 {
		apperr.Fail(c, newInternalProblem(nil, fmt.Errorf("SO_SNDBUF on fd %d = %d, want positive", fd, sendBuffer)))
		return
	}
	c.JSON(http.StatusOK, l3TestSocketSndBufResponse{Inode: inode, FD: fd, SendBuffer: sendBuffer})
}

func l3TestListeningInode(port int) (string, error) {
	for _, name := range []string{"tcp", "tcp6"} {
		raw, err := os.ReadFile("/proc/self/net/" + name)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return "", fmt.Errorf("reading /proc/self/net/%s: %w", name, err)
		}
		lines := strings.Split(string(raw), "\n")
		for _, line := range lines[1:] {
			fields := strings.Fields(line)
			if len(fields) < 10 || fields[3] != "0A" {
				continue
			}
			local := fields[1]
			colon := strings.LastIndexByte(local, ':')
			if colon < 0 {
				continue
			}
			value, parseErr := strconv.ParseInt(local[colon+1:], 16, 32)
			if parseErr != nil || int(value) != port {
				continue
			}
			return fields[9], nil
		}
	}
	return "", fmt.Errorf("no listening TCP socket on port %d in /proc/self/net", port)
}

func l3TestSocketFD(inode string) (int, error) {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return 0, fmt.Errorf("reading /proc/self/fd: %w", err)
	}
	want := "socket:[" + inode + "]"
	for _, entry := range entries {
		fd, parseErr := strconv.Atoi(entry.Name())
		if parseErr != nil {
			continue
		}
		target, readErr := os.Readlink("/proc/self/fd/" + entry.Name())
		if readErr != nil {
			continue
		}
		if target == want {
			return fd, nil
		}
	}
	return 0, fmt.Errorf("socket inode %s has no open fd in /proc/self/fd", inode)
}

func serveL3TestBurst(c *gin.Context, m *Manager) {
	var req l3TestBurstRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		apperr.Fail(c, newInvalidRequestProblem("burst request body must be a JSON object", nil))
		return
	}
	if req.Count <= 0 {
		apperr.Fail(c, newInvalidRequestProblem("burst count must be positive", nil))
		return
	}
	if perr := validatePauseFields(req.RequestedBy, req.Reason); perr != nil {
		apperr.Fail(c, perr)
		return
	}
	ctx := c.Request.Context()
	svc, err := resolveProject(ctx, m, req.Project)
	if err != nil {
		apperr.Fail(c, resolveProjectProblem(err))
		return
	}
	target := decodeTargetPath(req.Target)
	actor, perr := svc.actorFor(ctx, target, targetExistingOnly)
	if perr != nil {
		apperr.Fail(c, perr)
		return
	}
	result, commitErr := actor.commit(ctx, func(tx *gorm.DB, b *eventBatch) error {
		return appendL3TestBurst(ctx, svc, actor, tx, b, req)
	})
	if commitErr != nil {
		apperr.Fail(c, pauseOperationProblem(svc, commitErr))
		return
	}
	c.JSON(http.StatusOK, l3TestBurstResponse{Count: req.Count, Cursor: result.Cursor})
}

func appendL3TestBurst(ctx context.Context, svc *Service, actor *targetActor, tx *gorm.DB, b *eventBatch, req l3TestBurstRequest) error {
	row, found, err := svc.store.targetByKey(tx, actor.repo, actor.target)
	if err != nil {
		return err
	}
	if !found || row.InvalidAt != nil {
		return newNotFoundProblem("target not found", "target is not registered or is invalid")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	now := svc.clockNow()
	paused := row.Paused
	var pausedSince time.Time
	if row.PausedSince != nil {
		pausedSince = row.PausedSince.UTC()
	}
	for i := 0; i < req.Count; i++ {
		if paused {
			if pausedSince.IsZero() {
				pausedSince = now
			}
			b.Add(EventDraft{
				Type: "target_resumed",
				At:   now,
				Payload: TargetResumedPayload{
					Target:        actor.target,
					SchemaVersion: storeEventSchemaVersion,
					Since:         pausedSince,
					Reason:        req.Reason,
					RequestedBy:   req.RequestedBy,
				},
			})
			paused = false
			pausedSince = time.Time{}
			continue
		}
		b.Add(EventDraft{
			Type: "target_paused",
			At:   now,
			Payload: TargetPausedPayload{
				Target:        actor.target,
				SchemaVersion: storeEventSchemaVersion,
				Since:         now,
				Reason:        req.Reason,
				RequestedBy:   req.RequestedBy,
			},
		})
		paused = true
		pausedSince = now
	}
	row.Paused = paused
	if paused {
		row.PausedSince = &pausedSince
		row.PausedReason = req.Reason
	} else {
		row.PausedSince = nil
		row.PausedReason = ""
	}
	row.Updated = now
	return svc.store.updateTarget(tx, row)
}
