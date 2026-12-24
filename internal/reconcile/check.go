package reconcile

import (
	"context"
	"errors"
	"slices"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	speedlog "github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

type checkRequest struct {
	Project         external.ProjectID
	Now             time.Time
	Rules           *rules.Rules
	RulesProblem    string
	Task            ledger.ItemID
	NotBefore       time.Time
	contentBaseline *ledger.EventID
	limitsBaseline  *ledger.EventID
}

type checkInputs struct {
	project external.Project
	scope   map[ledger.ItemID]bool
}

type gatherOutcome struct {
	input   judgeInput
	seq     int64
	scope   map[ledger.ItemID]bool
	shelved []notify.ShelvedChange
}

type aliveMark struct {
	present bool
	at      time.Time
}

func readAliveMark(tx *gorm.DB) (aliveMark, error) {
	var row positionRow
	err := tx.Where("name = ? AND project_id = ?", positionNameAlive, 0).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return aliveMark{}, nil
	}
	if err != nil {
		return aliveMark{}, err
	}
	mark := aliveMark{present: true}
	if row.At != nil {
		mark.at = *row.At
	}
	return mark, nil
}

func checkRolledBack(tx *gorm.DB, now time.Time) (bool, error) {
	current, err := readAliveMark(tx)
	if err != nil {
		return false, err
	}
	return current.present && !current.at.IsZero() && now.After(current.at), nil
}

func (s *service) check(ctx context.Context, r checkRequest) error {
	first, proceed, err := s.prepareCheck(ctx, r, true)
	if err != nil {
		return err
	}
	if !proceed {
		return nil
	}

	reach := s.resolveReach(ctx, r.Project, neededReach(first.input))

	secondReq := r
	if first.input.Rules != nil && first.input.Rules.Content != nil {
		baseline := first.input.ContentBaseline
		secondReq.contentBaseline = &baseline
	}
	if first.input.Rules != nil && first.input.Rules.Limits != nil {
		baseline := first.input.LimitsBaseline
		secondReq.limitsBaseline = &baseline
	}
	second, proceed, err := s.prepareCheck(ctx, secondReq, false)
	if err != nil {
		return err
	}
	if !proceed {
		return nil
	}
	second.input.Reach = reach

	result := combineJudgements(judgeExternal(second.input), judgeFlow(second.input))
	if r.Task == 0 {
		result.Found = append(result.Found, serviceFaults(r.Project, second.input.Outages, r.RulesProblem)...)
		if cand, ok := shelvedCandidate(second.input.Project, second.shelved); ok {
			result.Found = append(result.Found, cand)
		}
	}

	return s.saveCheck(ctx, r, second, result)
}

func (s *service) saveCheck(ctx context.Context, r checkRequest, second gatherOutcome, result judgement) error {
	rollbackErr := errors.New("reconcile: check discarded after clock rollback")
	published := 0
	writeErr := dbtx.Write(ctx, s.db, func(tx *gorm.DB) error {
		rolledBack, checkErr := checkRolledBack(tx, r.Now)
		if checkErr != nil {
			return checkErr
		}
		if rolledBack {
			return rollbackErr
		}
		toNotify, applyErr := s.apply(tx, checked{
			Project: r.Project,
			Now:     r.Now,
			Result:  result,
			Scope:   second.scope,
			Waits:   second.input.Waits,
		})
		if applyErr != nil {
			return applyErr
		}
		notices, noticeErr := prepareNotices(r.Now, toNotify)
		if noticeErr != nil {
			return noticeErr
		}
		notified := make([]AnomalyID, 0, len(toNotify))
		for _, notice := range notices {
			if publishErr := s.publishNotice(tx, notice.Notice); publishErr != nil {
				return publishErr
			}
			published++
			notified = append(notified, notice.IDs...)
		}
		if markErr := s.markNotified(tx, notified, r.Now); markErr != nil {
			return markErr
		}
		if r.Rules != nil && r.Rules.Content != nil {
			if baselineErr := writeContentBaseline(tx, second.input.ContentBaseline); baselineErr != nil {
				return baselineErr
			}
		}
		if r.Rules != nil && r.Rules.Limits != nil {
			if baselineErr := writeLimitsBaseline(tx, second.input.LimitsBaseline); baselineErr != nil {
				return baselineErr
			}
		}
		if r.Task == 0 && r.Rules != nil {
			if positionErr := advanceFlowPosition(tx, r.Project, second.seq); positionErr != nil {
				return positionErr
			}
		}
		return nil
	})
	if errors.Is(writeErr, rollbackErr) {
		return nil
	}
	if writeErr != nil {
		return writeErr
	}
	if published > 0 && s.notifier != nil {
		s.notifier.Published()
	}
	return nil
}

func (s *service) prepareCheck(ctx context.Context, r checkRequest, skipTarget bool) (gatherOutcome, bool, error) {
	var out gatherOutcome
	proceed := false
	err := dbtx.Read(ctx, s.db, func(tx *gorm.DB) error {
		inputs, ok, err := s.checkInputs(tx, r)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		in, seq, err := s.gather(tx, gatherRequest{
			Project:         inputs.project,
			Now:             r.Now,
			Rules:           r.Rules,
			Scope:           inputs.scope,
			NotBefore:       r.NotBefore,
			SkipTarget:      skipTarget,
			ContentBaseline: r.contentBaseline,
			LimitsBaseline:  r.limitsBaseline,
		})
		if err != nil {
			return err
		}
		var shelved []notify.ShelvedChange
		if r.Task == 0 && !skipTarget {
			if s.notifier == nil {
				return errors.New("reconcile: no notify service is attached")
			}
			shelved, err = s.notifier.Shelved(tx)
			if err != nil {
				return err
			}
		}
		proceed = true
		out = gatherOutcome{input: in, seq: seq, scope: inputs.scope, shelved: shelved}
		return nil
	})
	return out, proceed, err
}

func (s *service) checkInputs(tx *gorm.DB, r checkRequest) (checkInputs, bool, error) {
	project, err := s.external.Get(tx, r.Project)
	if err != nil {
		return checkInputs{}, false, err
	}
	if r.Task == 0 {
		return checkInputs{project: project}, true, nil
	}
	task, err := s.ledger.Get(tx, r.Task)
	if err != nil {
		return checkInputs{}, false, err
	}
	if task.Status != ledger.EventCompleted {
		return checkInputs{project: project}, false, nil
	}
	units, err := s.ledger.List(tx, ledger.Filter{
		Project: r.Project,
		Parent:  r.Task,
		Kinds:   []ledger.Kind{ledger.KindUnit},
	})
	if err != nil {
		return checkInputs{}, false, err
	}
	scope := map[ledger.ItemID]bool{r.Task: true}
	for _, unit := range units {
		if unit.Kind == ledger.KindUnit {
			scope[unit.ID] = true
		}
	}
	return checkInputs{project: project, scope: scope}, true, nil
}

func (s *service) resolveReach(ctx context.Context, project external.ProjectID, queries []reachQuery) map[reachKey]bool {
	reach := make(map[reachKey]bool)
	if len(queries) == 0 {
		return reach
	}
	logger := speedlog.FromContext(ctx)
	for _, query := range queries {
		unreachable, err := s.external.NotReachable(ctx, project, query.From, slices.Clone(query.Commits))
		if err != nil {
			logger.Warn("reconcile: commit reachability check failed",
				"project", project, "from", query.From, "error", err)
			continue
		}
		missing := make(map[string]bool, len(unreachable))
		for _, commit := range unreachable {
			missing[commit] = true
		}
		for _, commit := range query.Commits {
			reach[reachKey{From: query.From, Commit: commit}] = !missing[commit]
		}
	}
	return reach
}

func combineJudgements(a, b judgement) judgement {
	var out judgement
	out.Found = append(out.Found, a.Found...)
	out.Found = append(out.Found, b.Found...)
	out.Frozen = append(out.Frozen, a.Frozen...)
	out.Frozen = append(out.Frozen, b.Frozen...)
	return out
}

func advanceFlowPosition(tx *gorm.DB, project external.ProjectID, seq int64) error {
	row := positionRow{Name: positionNameFlow, ProjectID: project, Seq: seq}
	return tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "name"}, {Name: "project_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"seq"}),
	}).Create(&row).Error
}
