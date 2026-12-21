package fakegithub

import (
	"fmt"
	"net/http"
	"slices"
)

// SetProtection replaces the required status checks declared by branch
// protection for branch in project. Calling it with no checks declares
// protection with empty contexts and checks; branches never set answer 404.
func (s *Server) SetProtection(project, branch string, checks ...RequiredCheck) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repoForSet(project, "SetProtection")
	if repo == nil {
		return
	}
	if repo.protection == nil {
		repo.protection = map[string][]RequiredCheck{}
	}
	copied := cloneRequiredChecks(checks)
	if copied == nil {
		copied = []RequiredCheck{}
	}
	repo.protection[branch] = copied
}

// SetRuleset replaces the required status checks declared by rulesets for
// branch in project. Branches never set answer an empty rules array.
func (s *Server) SetRuleset(project, branch string, checks ...RequiredCheck) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repoForSet(project, "SetRuleset")
	if repo == nil {
		return
	}
	if repo.rulesets == nil {
		repo.rulesets = map[string][]RequiredCheck{}
	}
	copied := cloneRequiredChecks(checks)
	if copied == nil {
		copied = []RequiredCheck{}
	}
	repo.rulesets[branch] = copied
}

// SetPushRestriction sets or clears the push restriction rule checked by ref
// updates for branch in project. An empty rule clears the restriction; a
// restricted ref update answers 422 with a ProtectedBranch marker naming rule.
func (s *Server) SetPushRestriction(project, branch, rule string) {
	s.setPushRestriction(project, branch, rule)
}

func cloneRequiredChecks(in []RequiredCheck) []RequiredCheck {
	return slices.Clone(in)
}

type protectionCheckJSON struct {
	Context string `json:"context"`
	AppID   any    `json:"app_id"`
}

type protectionRequiredStatusChecksJSON struct {
	Contexts []string              `json:"contexts"`
	Checks   []protectionCheckJSON `json:"checks"`
}

type branchProtectionJSON struct {
	RequiredStatusChecks protectionRequiredStatusChecksJSON `json:"required_status_checks"`
}

func readBranchProtection(r *repository, req *http.Request) reply {
	branch := req.PathValue("branch")
	checks, ok := r.protection[branch]
	if !ok {
		return reply{Status: http.StatusNotFound, Body: messageBody{Message: "Branch not protected"}}
	}
	contexts := make([]string, 0, len(checks))
	apiChecks := make([]protectionCheckJSON, 0, len(checks))
	for _, check := range checks {
		contexts = append(contexts, check.Context)
		var appID any
		if check.AppID > 0 {
			appID = check.AppID
		}
		apiChecks = append(apiChecks, protectionCheckJSON{Context: check.Context, AppID: appID})
	}
	return reply{Body: branchProtectionJSON{
		RequiredStatusChecks: protectionRequiredStatusChecksJSON{
			Contexts: contexts,
			Checks:   apiChecks,
		},
	}}
}

type rulesetRequiredCheckJSON struct {
	Context       string `json:"context"`
	IntegrationID int64  `json:"integration_id"`
}

type rulesetParametersJSON struct {
	RequiredStatusChecks []rulesetRequiredCheckJSON `json:"required_status_checks"`
}

type rulesetRuleJSON struct {
	Type       string                `json:"type"`
	Parameters rulesetParametersJSON `json:"parameters"`
}

func readBranchRules(r *repository, req *http.Request) reply {
	branch := req.PathValue("branch")
	rules := make([]any, 0, 1)
	checks, present := r.rulesets[branch]
	if !present {
		return reply{List: rules}
	}
	items := make([]rulesetRequiredCheckJSON, 0, len(checks))
	for _, check := range checks {
		integrationID := check.AppID
		if integrationID < 0 {
			integrationID = 0
		}
		items = append(items, rulesetRequiredCheckJSON{
			Context:       check.Context,
			IntegrationID: integrationID,
		})
	}
	rules = append(rules, rulesetRuleJSON{
		Type: "required_status_checks",
		Parameters: rulesetParametersJSON{
			RequiredStatusChecks: items,
		},
	})
	return reply{List: rules}
}

func requiredCheckFailureReply(message string) reply {
	return reply{Status: http.StatusUnprocessableEntity, Body: messageBody{Message: message}}
}

func (r *repository) requiredChecksFor(branch string) []RequiredCheck {
	var out []RequiredCheck
	seen := map[RequiredCheck]bool{}
	add := func(checks []RequiredCheck) {
		for _, check := range checks {
			if seen[check] {
				continue
			}
			seen[check] = true
			out = append(out, check)
		}
	}
	add(r.protection[branch])
	add(r.rulesets[branch])
	return out
}

// requiredCheckFailureFor reports the message-only 422 GitHub returns when a
// ref update target SHA does not satisfy the required checks of protection and
// rulesets for branch. Push restrictions take precedence.
func (r *repository) requiredCheckFailureFor(branch, sha string) string {
	required := r.requiredChecksFor(branch)
	if len(required) == 0 {
		return ""
	}
	var failing, queued, expected []string
	for _, check := range required {
		switch requiredCheckOutcome(check, r.checks[sha], r.statuses[sha]) {
		case "failing":
			failing = append(failing, check.Context)
		case "queued":
			queued = append(queued, check.Context)
		case "expected":
			expected = append(expected, check.Context)
		}
	}
	unmet := len(failing) + len(queued) + len(expected)
	if unmet == 0 {
		return ""
	}
	if unmet > 1 {
		return "Required status checks must pass"
	}
	switch {
	case len(failing) > 0:
		return fmt.Sprintf("Required status check %q is failing.", failing[0])
	case len(queued) > 0:
		return fmt.Sprintf("Required status check %q is queued.", queued[0])
	default:
		return fmt.Sprintf("Required status check %q is expected.", expected[0])
	}
}

func requiredCheckOutcome(required RequiredCheck, runs []CheckRun, statuses []Status) string {
	var latest *CheckRun
	for i := range runs {
		run := runs[i]
		if run.Name != required.Context {
			continue
		}
		if required.AppID > 0 && run.AppID != required.AppID {
			continue
		}
		if latest == nil || run.StartedAt.After(latest.StartedAt) ||
			(run.StartedAt.Equal(latest.StartedAt) && run.ID > latest.ID) {
			copied := run
			latest = &copied
		}
	}
	if latest != nil {
		if latest.Status == "completed" {
			if latest.Conclusion == "success" {
				return "pass"
			}
			return "failing"
		}
		return "queued"
	}
	if required.AppID <= 0 {
		var latestStatus *Status
		for i := range statuses {
			status := statuses[i]
			if status.Context != required.Context {
				continue
			}
			if latestStatus == nil || status.CreatedAt.After(latestStatus.CreatedAt) {
				copied := status
				latestStatus = &copied
			}
		}
		if latestStatus != nil {
			switch latestStatus.State {
			case "success":
				return "pass"
			case "failure", "error":
				return "failing"
			default:
				return "queued"
			}
		}
	}
	return "expected"
}
