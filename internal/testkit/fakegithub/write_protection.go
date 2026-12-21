package fakegithub

import (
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

// SetRequiredCheckFailure makes ref updates for branch in project fail with a
// message-only 422 carrying message, matching GitHub required status check
// protection rejections such as `Required status check "<name>" is failing.`,
// `Required status check "<name>" is expected.`, `Required status check
// "<name>" is queued.` and `Required status checks must pass` (baseline
// 0912e662). An empty message clears the failure; push restrictions take
// precedence when both are set.
func (s *Server) SetRequiredCheckFailure(project, branch, message string) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repoForSet(project, "SetRequiredCheckFailure")
	if repo == nil {
		return
	}
	if message == "" {
		delete(repo.pushRequiredCheckFailures, branch)
		return
	}
	if repo.pushRequiredCheckFailures == nil {
		repo.pushRequiredCheckFailures = map[string]string{}
	}
	repo.pushRequiredCheckFailures[branch] = message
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
