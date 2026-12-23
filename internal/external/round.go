package external

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/vislake/speed/pkg/log"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
)

type roundOptions struct {
	Scheduled bool
	Skip      map[Source]bool
}

var roundSources = [...]Source{SourceGitHub, SourceRemote, SourceClone}

type sourceRoundResult struct {
	source Source
	failed bool
	detail string
	err    error
}

func (m *module) runRound(ctx context.Context, id ProjectID, r roundOptions) (map[Source]string, error) {
	logger := log.FromContext(ctx)
	start := m.clock.Now()
	failures := make(map[Source]string)
	projectName := ""
	logRound := func(runErr error) {
		failedSources := make([]string, 0, len(failures))
		for _, source := range roundSources {
			if _, ok := failures[source]; ok {
				failedSources = append(failedSources, string(source))
			}
		}
		attrs := []any{
			"project", projectName,
			"project_id", id,
			"duration", m.clock.Now().Sub(start),
			"failed_sources", failedSources,
		}
		if runErr != nil {
			attrs = append(attrs, "error", runErr)
		}
		logger.Info("observation round", attrs...)
	}
	if ctx.Err() != nil {
		logRound(nil)
		return failures, nil
	}
	in, err := m.loadRound(ctx, id)
	if err != nil {
		if ctx.Err() != nil {
			logRound(nil)
			return failures, nil
		}
		logRound(err)
		return nil, err
	}
	projectName = in.Project.Name

	partsBySource := make(map[Source][]part)
	for _, p := range m.parts {
		partsBySource[p.source] = append(partsBySource[p.source], p)
	}

	results := make(chan sourceRoundResult, len(roundSources))
	var wg sync.WaitGroup
	for _, source := range roundSources {
		parts := partsBySource[source]
		if len(parts) == 0 || r.Skip[source] {
			continue
		}
		wg.Add(1)
		go func(source Source, parts []part) {
			defer wg.Done()
			results <- m.runSourceRound(ctx, id, in, source, parts, r, logger)
		}(source, parts)
	}
	wg.Wait()
	close(results)

	var writeErrs []error
	for result := range results {
		if result.err != nil {
			writeErrs = append(writeErrs, result.err)
		}
		if result.failed {
			failures[result.source] = result.detail
		}
	}
	if err := errors.Join(writeErrs...); err != nil {
		logRound(err)
		return failures, err
	}
	logRound(nil)
	return failures, nil
}

func (m *module) runSourceRound(ctx context.Context, id ProjectID, in roundInput, source Source, parts []part, r roundOptions, logger *slog.Logger) sourceRoundResult {
	result := sourceRoundResult{source: source}
	startedAt := m.clock.Now()
	in.startedAt = startedAt
	if source == SourceGitHub {
		if err := m.gh.Authenticate(ctx); err != nil {
			if ctx.Err() != nil {
				return result
			}
			err = githubAuthenticateError(ctx, err)
			return m.finishSourceFailure(ctx, logger, id, in.Project.Name, source, startedAt, r.Scheduled, []error{err}, result)
		}
	}

	var partErrs []error
	for i, p := range parts {
		if ctx.Err() != nil {
			return result
		}
		a, err := readPartSafely(ctx, logger, id, in.Project.Name, p, in)
		if err != nil {
			if ctx.Err() != nil {
				return result
			}
			partErrs = append(partErrs, err)
			continue
		}
		if ctx.Err() != nil {
			return result
		}
		var then func(tx *gorm.DB) error
		if i == len(parts)-1 && len(partErrs) == 0 {
			then = func(tx *gorm.DB) error {
				return m.sourceRead(tx, id, source, startedAt)
			}
		}
		if a != nil || then != nil {
			if err := m.commitPartSafely(ctx, logger, id, in.Project.Name, p, a, then); err != nil {
				if ctx.Err() != nil {
					return result
				}
				partErrs = append(partErrs, err)
			}
		}
	}
	if len(partErrs) == 0 {
		return result
	}
	if ctx.Err() != nil {
		return result
	}
	return m.finishSourceFailure(ctx, logger, id, in.Project.Name, source, startedAt, r.Scheduled, partErrs, result)
}

func (m *module) finishSourceFailure(ctx context.Context, logger *slog.Logger, id ProjectID, project string, source Source, startedAt time.Time, scheduled bool, errs []error, result sourceRoundResult) sourceRoundResult {
	if ctx.Err() != nil {
		return result
	}
	detail := composeRoundDetail(errs)
	result.failed = true
	result.detail = detail
	logger.Warn("observation source failed",
		"project", project,
		"project_id", id,
		"source", source,
		"detail", detail,
	)
	err := dbtx.Write(ctx, m.db, func(tx *gorm.DB) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return m.sourceFailed(tx, id, source, startedAt, scheduled, detail)
	})
	if err != nil && ctx.Err() == nil {
		result.err = err
	}
	return result
}

func readPartSafely(ctx context.Context, logger *slog.Logger, id ProjectID, project string, p part, in roundInput) (a apply, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			logger.Error("observation part panicked",
				"project", project,
				"project_id", id,
				"source", p.source,
				"part", p.name,
				"panic", recovered,
				"stack", string(debug.Stack()),
			)
			err = fmt.Errorf("part %s panicked while reading: %v", p.name, recovered)
		}
	}()
	return p.read(ctx, in)
}

func (m *module) commitPartSafely(ctx context.Context, logger *slog.Logger, id ProjectID, project string, p part, a apply, then func(tx *gorm.DB) error) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			logger.Error("observation part panicked",
				"project", project,
				"project_id", id,
				"source", p.source,
				"part", p.name,
				"panic", recovered,
				"stack", string(debug.Stack()),
			)
			err = fmt.Errorf("part %s panicked while writing: %v", p.name, recovered)
		}
	}()
	return m.commitPart(ctx, id, a, then)
}

func composeRoundDetail(errs []error) string {
	type group struct {
		reason string
		whats  []string
	}
	type entry struct {
		group *group
		raw   string
	}
	byReason := make(map[string]*group)
	entries := make([]entry, 0, len(errs))
	for _, err := range errs {
		var readErr *readError
		if errors.As(err, &readErr) && readErr != nil {
			g, ok := byReason[readErr.Reason]
			if !ok {
				g = &group{reason: readErr.Reason}
				byReason[readErr.Reason] = g
				entries = append(entries, entry{group: g})
			}
			g.whats = append(g.whats, readErr.What)
			continue
		}
		raw := err.Error()
		var appErr *apperr.Error
		if errors.As(err, &appErr) && appErr != nil && appErr.Detail != "" {
			raw = appErr.Detail
		}
		entries = append(entries, entry{raw: raw})
	}
	parts := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.group != nil {
			parts = append(parts, "cannot read "+strings.Join(e.group.whats, ", ")+": "+e.group.reason)
			continue
		}
		parts = append(parts, e.raw)
	}
	return strings.Join(parts, "; ")
}
