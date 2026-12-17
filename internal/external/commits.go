package external

import (
	"context"

	"github.com/wangzw/devflow/internal/apperr"
)

func (m *module) ResolveCommit(_ context.Context, _ ProjectID, _ string) (string, CommitState, error) {
	return "", "", apperr.New(apperr.Internal, "ResolveCommit 还没有实现")
}

func (m *module) OnTarget(_ context.Context, _ ProjectID, _ string) (bool, error) {
	return false, apperr.New(apperr.Internal, "OnTarget 还没有实现")
}

func (m *module) NotReachable(_ context.Context, _ ProjectID, _ string, _ []string) ([]string, error) {
	return nil, apperr.New(apperr.Internal, "NotReachable 还没有实现")
}

func (m *module) SegmentCommits(_ context.Context, _ ProjectID, _, _ string) ([]string, error) {
	return nil, apperr.New(apperr.Internal, "SegmentCommits 还没有实现")
}
