package train

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github"
	"github.com/wangzw/devflow/internal/session"
)

const (
	submitModeNormal = "normal"
	submitModeUrgent = "urgent"
)

type submitBranchInFlight struct {
	ID int64
}

type submitUrgentAcceptedPayload struct {
	Target         string  `json:"target,omitempty"`
	SchemaVersion  int     `json:"schema_version,omitempty"`
	SegmentID      int64   `json:"segment_id"`
	Kind           string  `json:"kind"`
	Branch         string  `json:"branch"`
	Base           string  `json:"base"`
	Head           string  `json:"head"`
	Tag            string  `json:"tag,omitempty"`
	RequestedBy    string  `json:"requested_by"`
	Reason         string  `json:"reason"`
	VoidedSegments []int64 `json:"voided_segments"`
}

// Error returns "train: branch is already in flight".
func (e submitBranchInFlight) Error() string {
	return "train: branch is already in flight"
}

// Submit validates and accepts a merge segment for a target.
func (s *Service) Submit(ctx context.Context, in SubmitRequest) (SubmitResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil {
		return SubmitResponse{}, newInternalProblem(nil, errors.New("train: service is nil"))
	}
	ctx, cancel := context.WithTimeoutCause(ctx, s.submitTimeLimit(), errSubmitTimeLimit)
	defer cancel()
	req := in
	mode, reqProblem := submitNormalizeRequest(&req)
	if reqProblem != nil {
		return SubmitResponse{}, reqProblem
	}
	if !s.cfg.AllowsTarget(req.Target) {
		return SubmitResponse{}, targetNotAllowedProblem(s.cfg, req.Target)
	}
	if strings.HasPrefix(req.Target, "train/") {
		return SubmitResponse{}, newInvalidRequestProblem("target must not start with train/", nil)
	}
	if _, actorErr := s.actorFor(ctx, req.Target, targetAutoRegister); actorErr != nil {
		return SubmitResponse{}, actorErr
	}
	if err := ctxErr(ctx); err != nil {
		if timeoutErr := submitTimeLimitProblem(ctx, s, err); timeoutErr != nil {
			return SubmitResponse{}, timeoutErr
		}
		return SubmitResponse{}, contextProblem(s, err)
	}
	gh := s.githubFor(req.Target)
	if gh == nil {
		return SubmitResponse{}, newProblemError(errorCodeGitHubError, "GitHub request failed", "GitHub client is not configured", nil, nil)
	}
	if _, err := gh.BranchHead(ctx, req.Target); err != nil {
		if timeoutErr := submitTimeLimitProblem(ctx, s, err); timeoutErr != nil {
			return SubmitResponse{}, timeoutErr
		}
		return SubmitResponse{}, submitBranchHeadProblem(s, err, "target not found", "target branch does not exist")
	}
	actualHead, branchErr := gh.BranchHead(ctx, req.Branch)

	var facts submitFacts
	var callerID session.SessionID
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var loadErr error
		facts, loadErr = s.loadSubmitFacts(tx, req.Target, req.Branch)
		if loadErr != nil {
			return loadErr
		}
		callerID, loadErr = s.callerSessionID(ctx, tx)
		return loadErr
	}, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		if timeoutErr := submitTimeLimitProblem(ctx, s, err); timeoutErr != nil {
			return SubmitResponse{}, timeoutErr
		}
		if isContextError(err) {
			return SubmitResponse{}, contextProblem(s, err)
		}
		return SubmitResponse{}, newStoreProblem(s, "loading submit facts", err)
	}
	if !facts.Found {
		return SubmitResponse{}, addSubmitBranchInFlight(newNotFoundProblem("target not found", "target is not registered or is invalid"), facts)
	}
	if branchErr != nil {
		if timeoutErr := submitTimeLimitProblem(ctx, s, branchErr); timeoutErr != nil {
			return SubmitResponse{}, timeoutErr
		}
		return SubmitResponse{}, addSubmitBranchInFlight(submitBranchHeadProblem(s, branchErr, "branch not found", "segment branch does not exist"), facts)
	}
	if actualHead != req.Head {
		fields := apperr.Extensions{"actual_head": actualHead}
		if facts.SameBranch != nil {
			fields["branch_in_flight"] = facts.SameBranch.ID
		}
		ext := submitConflictFields(mode, facts.Target, facts.Open, fields)
		return SubmitResponse{}, newConflictProblem("head mismatch", "submitted head does not match the remote branch head", ext)
	}
	if !strings.HasPrefix(req.Branch, "train/"+req.Target+"/") || req.Branch == req.Target {
		return SubmitResponse{}, newInvalidRequestProblem("branch must start with train/<target>/ and must not be the target", submitBranchInFlightFields(facts))
	}
	plan, decisionProblem := decideSubmit(facts.Target, facts.Open, facts.SameBranch, facts.Undecided, req, mode, s.cfg.TrainCapacity, facts.HeldWindow, callerID)
	if decisionProblem != nil {
		return SubmitResponse{}, decisionProblem
	}
	if plan.Replay != nil {
		return submitReplayResponse(facts.Open, *plan.Replay), nil
	}
	state, lperr := s.validateSubmitLinear(ctx, req)
	if lperr != nil {
		return SubmitResponse{}, lperr
	}
	ext := submitConflictFields(mode, facts.Target, facts.Open, nil)
	switch state {
	case external.LinearOK:
	case external.LinearNotDescendant:
		return SubmitResponse{}, newConflictProblem("head is not a linear descendant of base", "base must be an ancestor of head", ext)
	case external.LinearMergeCommit:
		return SubmitResponse{}, newConflictProblem("history contains a merge commit", "base..head must not contain merge commits", ext)
	default:
		return SubmitResponse{}, s.submitLinearValidationProblem(req.Target, errors.New("train: unexpected linear validation state"))
	}

	for attempt := 0; attempt < 2; attempt++ {
		resp, err := s.submitWriteAttempt(ctx, req, mode)
		if err == nil {
			return resp, nil
		}
		if errors.Is(err, errActorStopped) {
			continue
		}
		if perr := problemErrorFrom(err); perr != nil {
			return SubmitResponse{}, perr
		}
		if timeoutErr := submitTimeLimitProblem(ctx, s, err); timeoutErr != nil {
			return SubmitResponse{}, timeoutErr
		}
		if isContextError(err) {
			return SubmitResponse{}, contextProblem(s, err)
		}
		return SubmitResponse{}, newStoreProblem(s, "submitting segment", err)
	}
	return SubmitResponse{}, newStoreProblem(s, "submitting segment", errActorStopped)
}

func (s *Service) validateSubmitLinear(ctx context.Context, req SubmitRequest) (external.LinearState, *apperr.Error) {
	if s == nil || s.external == nil {
		return "", s.submitLinearValidationProblem(req.Target, errors.New("train: external service is not configured"))
	}
	state, err := s.external.ValidateSegmentLinear(ctx, s.project.ID, req.Base, req.Head)
	if err != nil {
		if timeoutErr := submitTimeLimitProblem(ctx, s, err); timeoutErr != nil {
			return "", timeoutErr
		}
		if isContextError(err) {
			return "", contextProblem(s, err)
		}
		return "", s.submitLinearValidationProblem(req.Target, err)
	}
	return state, nil
}

func (s *Service) submitLinearValidationProblem(target string, err error) *apperr.Error {
	if s != nil && s.logger != nil {
		s.logger.Warn("train linear validation failed", "target", target, "error", err)
	}
	return newProblemError(errorCodeGitHubError, "linear validation failed", "could not validate linear history", nil, nil)
}

func submitNormalizeRequest(req *SubmitRequest) (string, *apperr.Error) {
	if req.Target == "" {
		return "", newInvalidRequestProblem("target is required", nil)
	}
	if req.Branch == "" {
		return "", newInvalidRequestProblem("branch is required", nil)
	}
	if req.Head == "" {
		return "", newInvalidRequestProblem("head is required", nil)
	}
	if !submitIsSHA(req.Head) {
		return "", newInvalidRequestProblem("head must be a 40-character lowercase hex commit SHA", nil)
	}
	if req.Base == "" {
		return "", newInvalidRequestProblem("base is required", nil)
	}
	if !submitIsSHA(req.Base) {
		return "", newInvalidRequestProblem("base must be a 40-character lowercase hex commit SHA", nil)
	}
	if perr := validateRequiredTextField("requested_by", req.RequestedBy); perr != nil {
		return "", perr
	}
	mode := req.Mode
	if mode == "" {
		mode = submitModeNormal
	}
	switch mode {
	case submitModeNormal, submitModeUrgent:
	default:
		return "", newInvalidRequestProblem("mode must be normal or urgent", nil)
	}
	req.Mode = mode
	return mode, nil
}

func submitIsSHA(value string) bool {
	if len(value) != 40 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func (s *Service) submitWriteAttempt(ctx context.Context, req SubmitRequest, mode string) (SubmitResponse, error) {
	actor, perr := s.actorFor(ctx, req.Target, targetExistingOnly)
	if perr != nil {
		return SubmitResponse{}, perr
	}
	repo := s.repoKey()
	var (
		resp          SubmitResponse
		replayed      bool
		inserted      bool
		latestFacts   submitFacts
		voidedOutcome voidOutcome
	)
	commitFn := func(tx *gorm.DB, b *eventBatch) error {
		if actor.isStopping() {
			return errActorStopped
		}
		now := s.clockNow()
		facts, err := s.loadSubmitFacts(tx, req.Target, req.Branch)
		if err != nil {
			return err
		}
		latestFacts = facts
		if !facts.Found {
			return newNotFoundProblem("target not found", "target is not registered or is invalid")
		}
		callerID, callerErr := s.setCallerSession(ctx, tx, b)
		if callerErr != nil {
			return callerErr
		}
		plan, decisionProblem := decideSubmit(facts.Target, facts.Open, facts.SameBranch, facts.Undecided, req, mode, s.cfg.TrainCapacity, facts.HeldWindow, callerID)
		if decisionProblem != nil {
			return decisionProblem
		}
		if plan.Replay != nil {
			resp = submitReplayResponse(facts.Open, *plan.Replay)
			replayed = true
			return nil
		}
		if mode == submitModeNormal {
			seg := segmentRow{
				Repo:        repo,
				Target:      req.Target,
				Branch:      req.Branch,
				Kind:        "segment",
				Base:        req.Base,
				Head:        req.Head,
				Tag:         req.Tag,
				RequestedBy: req.RequestedBy,
				State:       "accepted",
				AcceptedAt:  now,
				SessionID:   sessionIDPtr(callerID),
			}
			if err := s.store.insertSegment(tx, &seg); err != nil {
				return submitInsertError(tx, repo, req.Branch, err)
			}
			inserted = true
			b.recheckCapacity = true
			updated := facts.Target
			updated.NextBase = req.Head
			updated.Updated = now
			if err := s.store.updateTarget(tx, updated); err != nil {
				return err
			}
			b.Add(EventDraft{
				Type: "segment_accepted",
				At:   now,
				Payload: SegmentAcceptedPayload{
					Target:        req.Target,
					SchemaVersion: storeEventSchemaVersion,
					SegmentID:     seg.ID,
					Kind:          seg.Kind,
					Branch:        req.Branch,
					Base:          req.Base,
					Head:          req.Head,
					Tag:           req.Tag,
					RequestedBy:   req.RequestedBy,
				},
			})
			if facts.HeldWindow != nil && callerID != 0 && session.SessionID(facts.HeldWindow.SessionID) == callerID {
				window := *facts.HeldWindow
				window.Submitted++
				segmentID := seg.ID
				window.SegmentID = &segmentID
				if window.Submitted >= window.Segments {
					if err := s.endSubmitWindowTx(tx, b, window, submitWindowEndReasonSubmitted, now, s.cfg.SubmitWindowTimeout); err != nil {
						return err
					}
				} else if err := s.store.updateSubmitWindow(tx, window); err != nil {
					return err
				}
			}
			updatedOpen := append(append([]segmentRow(nil), facts.Open...), seg)
			resp = SubmitResponse{
				SegmentID:      seg.ID,
				State:          "accepted",
				Position:       openPosition(updatedOpen, seg.ID),
				AcceptedAt:     seg.AcceptedAt.UTC(),
				VoidedSegments: []int64{},
			}
			return nil
		}
		voided := []int64{}
		if plan.VoidFromID > 0 {
			outcome, err := voidSegmentsTx(ctx, tx, s.store, repo, b, voidRequest{
				Target:        facts.Target,
				FromID:        plan.VoidFromID,
				VoidedAt:      now,
				TargetReason:  "urgent_insert",
				NextReason:    "urgent_insert",
				ReasonDetail:  req.Reason,
				By:            req.RequestedBy,
				FinalNextBase: req.Head,
				Why:           req.Reason,
			})
			if err != nil {
				return err
			}
			voidedOutcome = outcome
			if outcome.VoidedSegments != nil {
				voided = outcome.VoidedSegments
			}
		}
		seg := segmentRow{
			Repo:        repo,
			Target:      req.Target,
			Branch:      req.Branch,
			Kind:        "urgent",
			Base:        req.Base,
			Head:        req.Head,
			Tag:         req.Tag,
			RequestedBy: req.RequestedBy,
			State:       "accepted",
			AcceptedAt:  now,
			SessionID:   sessionIDPtr(callerID),
		}
		if err := s.store.insertSegment(tx, &seg); err != nil {
			return submitInsertError(tx, repo, req.Branch, err)
		}
		inserted = true
		b.recheckCapacity = true
		updated := facts.Target
		updated.NextBase = req.Head
		updated.Updated = now
		if err := s.store.updateTarget(tx, updated); err != nil {
			return err
		}
		b.Add(EventDraft{
			Type: "segment_accepted",
			At:   now,
			Payload: submitUrgentAcceptedPayload{
				Target:         req.Target,
				SchemaVersion:  storeEventSchemaVersion,
				SegmentID:      seg.ID,
				Kind:           seg.Kind,
				Branch:         req.Branch,
				Base:           req.Base,
				Head:           req.Head,
				Tag:            req.Tag,
				RequestedBy:    req.RequestedBy,
				Reason:         req.Reason,
				VoidedSegments: voided,
			},
		})
		remaining := submitRemainingAfterVoid(facts.Open, plan.VoidFromID)
		updatedOpen := append(append([]segmentRow(nil), remaining...), seg)
		resp = SubmitResponse{
			SegmentID:      seg.ID,
			State:          "accepted",
			Position:       openPosition(updatedOpen, seg.ID),
			AcceptedAt:     seg.AcceptedAt.UTC(),
			VoidedSegments: voided,
		}
		return nil
	}
	post := func(hookCtx context.Context, _ commitResult) error {
		if replayed {
			return nil
		}
		if mode == submitModeUrgent {
			_ = s.runVoidHooks(hookCtx, req.Target, voidedOutcome)
		}
		if inserted {
			s.queueSchedule(hookCtx, actor, resp.SegmentID)
		}
		return nil
	}
	_, err := actor.commitWithHooks(ctx, commitFn, post)
	if err != nil {
		if errors.Is(err, errActorStopped) {
			return SubmitResponse{}, err
		}
		if timeoutErr := submitTimeLimitProblem(ctx, s, err); timeoutErr != nil {
			return SubmitResponse{}, timeoutErr
		}
		return SubmitResponse{}, submitCommitProblem(s, repo, mode, latestFacts.Target, latestFacts.Open, req, err)
	}
	return resp, nil
}

type submitPlan struct {
	Replay     *segmentRow
	VoidFromID int64
}

type submitFacts struct {
	Target     targetRow
	Found      bool
	Open       []segmentRow
	SameBranch *segmentRow
	Undecided  *segmentRow
	HeldWindow *submitWindowRow
}

func (s *Service) loadSubmitFacts(tx *gorm.DB, target, branch string) (submitFacts, error) {
	repo := s.repoKey()
	var facts submitFacts
	row, found, err := s.store.targetByKey(tx, repo, target)
	if err != nil {
		return submitFacts{}, err
	}
	facts.Target = row
	facts.Found = found && row.InvalidAt == nil
	open, err := s.store.openSegments(tx, repo, target)
	if err != nil {
		return submitFacts{}, err
	}
	facts.Open = open
	sameBranch, ok, err := submitOpenSegmentByBranch(tx, repo, branch)
	if err != nil {
		return submitFacts{}, err
	}
	if ok {
		same := sameBranch
		facts.SameBranch = &same
	}
	undecided, _, err := findUnknownLandingSegment(s.store, tx, repo, target)
	if err != nil {
		return submitFacts{}, err
	}
	if undecided != nil {
		facts.Undecided = undecided
	}
	held, err := s.store.heldSubmitWindow(tx, repo, target)
	if err != nil {
		return submitFacts{}, err
	}
	if held != nil {
		window := *held
		if s.sessions != nil && window.SessionID != 0 {
			current, currentErr := s.sessions.CurrentOf(tx, []session.SessionID{session.SessionID(window.SessionID)})
			if currentErr != nil {
				return submitFacts{}, currentErr
			}
			window.SessionID = int64(submitWindowEffectiveSession(window, current))
		}
		facts.HeldWindow = &window
	}
	return facts, nil
}

func decideSubmit(target targetRow, open []segmentRow, sameBranch *segmentRow, undecided *segmentRow, req SubmitRequest, mode string, capacity int, heldWindow *submitWindowRow, callerID session.SessionID) (submitPlan, *apperr.Error) {
	wantKind := submitKindForMode(mode)
	if sameBranch != nil {
		inTarget := sameBranch.Repo == target.Repo && sameBranch.Target == target.Target
		if inTarget && sameBranch.Head == req.Head && sameBranch.Kind == wantKind {
			replay := *sameBranch
			return submitPlan{Replay: &replay}, nil
		}
	}
	if mode == submitModeNormal && heldWindow != nil && (callerID == 0 || session.SessionID(heldWindow.SessionID) != callerID) {
		ext := submitConflictFields(mode, target, open, apperr.Extensions{
			"window_holder": submitWindowHolderOf(*heldWindow),
			"next_base":     nextBaseFor(target, open),
		})
		return submitPlan{}, newConflictProblem("submit window is held", "another session holds the submit window for this target; claim the window and submit when it is granted", ext)
	}
	if sameBranch != nil {
		detail := "branch already has an open segment"
		if sameBranch.Repo == target.Repo && sameBranch.Target == target.Target && sameBranch.Head == req.Head {
			detail = "branch already has an open segment with a different mode"
		}
		ext := submitConflictFields(mode, target, open, apperr.Extensions{"branch_in_flight": sameBranch.ID})
		return submitPlan{}, newConflictProblem("branch is already in flight", detail, ext)
	}

	nextBase := nextBaseFor(target, open)
	if mode == submitModeNormal {
		if req.Base != nextBase {
			ext := submitConflictFields(mode, target, open, apperr.Extensions{
				"next_base":           nextBase,
				"current_target_head": target.TargetHead,
			})
			return submitPlan{}, newConflictProblem("base is stale", "base must equal next_base", ext)
		}
		if submitTargetBroken(target) {
			return submitPlan{}, newInvalidStateProblem("target is broken", "target is broken and does not accept normal submissions", nil)
		}
		if target.Paused {
			return submitPlan{}, newInvalidStateProblem("target is paused", "target is paused", nil)
		}
		if len(open) >= capacity {
			ext := submitConflictFields(mode, target, open, apperr.Extensions{"capacity": capacity})
			return submitPlan{}, newConflictProblem("train capacity reached", "open segments have reached train_capacity", ext)
		}
		return submitPlan{}, nil
	}

	if strings.TrimSpace(req.Reason) == "" {
		return submitPlan{}, newInvalidRequestProblem("reason is required for urgent mode", nil)
	}
	if perr := validateTextFieldLimit("reason", req.Reason); perr != nil {
		return submitPlan{}, perr
	}
	if target.Paused {
		return submitPlan{}, newInvalidStateProblem("target is paused", "target is paused", nil)
	}
	insertionIdx := -1
	if req.Base != target.TargetHead {
		insertionIdx = -2
		for i, seg := range open {
			if seg.Head == req.Base {
				insertionIdx = i
				break
			}
		}
		if insertionIdx == -2 {
			ext := submitConflictFields(mode, target, open, apperr.Extensions{
				"next_base":     nextBase,
				"insert_points": submitInsertPoints(target, open),
			})
			return submitPlan{}, newConflictProblem("base is not an insert point", "urgent base must be the target head or the head of an open segment", ext)
		}
	}
	remaining := open[:insertionIdx+1]
	if len(remaining)+1 > capacity {
		ext := submitConflictFields(mode, target, open, apperr.Extensions{"capacity": capacity})
		return submitPlan{}, newConflictProblem("train capacity reached", "urgent insert would exceed train_capacity", ext)
	}
	if undecided != nil {
		unknownIdx := -1
		for i, seg := range open {
			if seg.ID == undecided.ID {
				unknownIdx = i
				break
			}
		}
		if unknownIdx > insertionIdx {
			return submitPlan{}, urgentLandingUnknownProblem(undecided.ID)
		}
	}
	voidFromID := int64(0)
	if insertionIdx+1 < len(open) {
		voidFromID = open[insertionIdx+1].ID
	}
	return submitPlan{VoidFromID: voidFromID}, nil
}

func submitRemainingAfterVoid(open []segmentRow, voidFromID int64) []segmentRow {
	if voidFromID == 0 {
		return open
	}
	remaining := make([]segmentRow, 0, len(open))
	for _, seg := range open {
		if seg.ID < voidFromID {
			remaining = append(remaining, seg)
		}
	}
	return remaining
}

func submitReplayResponse(open []segmentRow, seg segmentRow) SubmitResponse {
	return SubmitResponse{
		SegmentID:      seg.ID,
		State:          seg.State,
		Position:       openPosition(open, seg.ID),
		AcceptedAt:     seg.AcceptedAt.UTC(),
		VoidedSegments: []int64{},
	}
}

func submitKindForMode(mode string) string {
	if mode == submitModeUrgent {
		return "urgent"
	}
	return "segment"
}

func submitTargetBroken(target targetRow) bool {
	return target.BrokenAt != nil || target.BrokenHead != ""
}

func submitInsertPoints(target targetRow, open []segmentRow) []string {
	points := make([]string, 0, len(open)+1)
	points = append(points, target.TargetHead)
	for _, seg := range open {
		points = append(points, seg.Head)
	}
	return points
}

func submitBranchInFlightFields(facts submitFacts) apperr.Extensions {
	if facts.SameBranch == nil {
		return nil
	}
	return apperr.Extensions{"branch_in_flight": facts.SameBranch.ID}
}

func addSubmitBranchInFlight(perr *apperr.Error, facts submitFacts) *apperr.Error {
	if perr == nil || facts.SameBranch == nil {
		return perr
	}
	ext := make(apperr.Extensions, len(perr.Extensions)+1)
	for key, value := range perr.Extensions {
		ext[key] = value
	}
	ext["branch_in_flight"] = facts.SameBranch.ID
	perr.Extensions = ext
	return perr
}

func submitConflictFields(mode string, target targetRow, open []segmentRow, fields apperr.Extensions) apperr.Extensions {
	var ext apperr.Extensions
	if mode == submitModeUrgent {
		ext = apperr.Extensions{
			"next_base":     nextBaseFor(target, open),
			"insert_points": submitInsertPoints(target, open),
		}
	}
	for key, value := range fields {
		if ext == nil {
			ext = apperr.Extensions{}
		}
		ext[key] = value
	}
	return ext
}

func submitBranchHeadProblem(s *Service, err error, notFoundTitle, notFoundDetail string) *apperr.Error {
	if isGitHubKind(err, github.NotFound) {
		return newNotFoundProblem(notFoundTitle, notFoundDetail)
	}
	if isContextError(err) {
		return githubContextProblem(s, err)
	}
	return problemFromGitHub(err, notFoundDetail, "")
}

func submitOpenSegmentByBranch(db *gorm.DB, repo, branch string) (segmentRow, bool, error) {
	if err := requireRepo(repo); err != nil {
		return segmentRow{}, false, err
	}
	var row segmentRow
	err := db.Table("train_segments").
		Where("repo = ? AND branch = ? AND ended IS NULL", repo, branch).
		Order("id ASC").
		Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return segmentRow{}, false, nil
	}
	if err != nil {
		return segmentRow{}, false, err
	}
	return canonicalSegment(row), true, nil
}

func submitInsertError(tx *gorm.DB, repo, branch string, err error) error {
	if !submitIsUniqueConstraint(err) {
		return err
	}
	existing, ok, queryErr := submitOpenSegmentByBranch(tx, repo, branch)
	if queryErr == nil && ok {
		return submitBranchInFlight{ID: existing.ID}
	}
	return submitBranchInFlight{}
}

func submitIsUniqueConstraint(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToUpper(err.Error())
	return strings.Contains(text, "UNIQUE CONSTRAINT") || strings.Contains(text, "CONSTRAINT UNIQUE")
}

func submitCommitProblem(s *Service, repo, mode string, target targetRow, open []segmentRow, req SubmitRequest, err error) error {
	var inFlight submitBranchInFlight
	if errors.As(err, &inFlight) {
		id := inFlight.ID
		if id == 0 && s != nil && s.db != nil {
			if existing, ok, queryErr := submitOpenSegmentByBranch(s.db, repo, req.Branch); queryErr == nil && ok {
				id = existing.ID
			}
		}
		ext := submitConflictFields(mode, target, open, apperr.Extensions{"branch_in_flight": id})
		return newConflictProblem("branch is already in flight", "branch already has an open segment", ext)
	}
	if perr := problemErrorFrom(err); perr != nil {
		return perr
	}
	if isContextError(err) {
		return contextProblem(s, err)
	}
	return newStoreProblem(s, "committing segment", err)
}
