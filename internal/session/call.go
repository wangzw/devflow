package session

import (
	"context"
	"sync"
)

type callContextKey struct{}

type call struct {
	mu             sync.RWMutex
	sessionKey     string
	name           string
	sessionProject string
	project        string
	projectNoted   bool
}

func withCall(ctx context.Context, key string) (context.Context, *call) {
	c := &call{sessionKey: key}
	return context.WithValue(ctx, callContextKey{}, c), c
}

func callFrom(ctx context.Context) *call {
	if ctx != nil {
		if c, ok := ctx.Value(callContextKey{}).(*call); ok && c != nil {
			return c
		}
	}
	return &call{}
}

func (c *call) key() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.sessionKey
}

func (c *call) noteSession(name, project string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.name = name
	c.sessionProject = project
}

func (c *call) noteProject(project string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.projectNoted {
		return
	}
	c.project = project
	c.projectNoted = true
}

func (c *call) noted() (name, project string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.projectNoted {
		return c.name, c.project
	}
	return c.name, c.sessionProject
}
