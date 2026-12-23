// Package fakegithub provides a fake GitHub REST API for tests.
//
// Responses are raw GitHub API wire payloads and errors, not devflow error
// values. The package is test-only and imports no production packages.
//
// # Write gate
//
// The fake is read-only by default. Repo.WriteEnabled or Server.EnableWrites
// enables non-GET requests per project; DisableWrites disables them again and
// WritesEnabled reports the current state. Non-GET requests for a disabled
// project, an unknown project, an unknown route, or an unknown project under a
// registered route are unmodelled: they answer 501 Not Implemented, record
// Request.Modelled=false and an empty Request.Route, do not run handlers or
// apply faults, and are reported by the cleanup registered on the test's TB.
// Reads stay modelled regardless of the write gate.
//
// # Endpoint matrix
//
// Every route is served under /repos/{owner}/{repo}; the same routes are also
// available under /repositories/{id}. Request.Route records the canonical
// /repos/<project-name>... form. Optional parameters shown without a leading
// slash are query parameters.
//
//	| Endpoint | Behaviour and scripted state |
//	| --- | --- |
//	| GET /repos/{owner}/{repo} | repository metadata from Repo |
//	| GET /repos/{owner}/{repo}/git/ref/heads/{ref} | branch head from RemoteBridge.RemoteHead or Repo.Heads; 404 when absent |
//	| GET /repos/{owner}/{repo}/compare/{base}...{head} | relation and counts from RemoteComparer; 404 when missing |
//	| GET /repos/{owner}/{repo}/pulls | pull request list with state, sort, direction, head, page and per_page filters |
//	| GET /repos/{owner}/{repo}/commits/{ref}/check-runs | scripted CheckRun list with check_name, app_id, filter, page and per_page |
//	| GET /repos/{owner}/{repo}/commits/{ref}/status | combined Status summary with page and per_page |
//	| GET /repos/{owner}/{repo}/commits/{ref}/statuses | scripted Status list with page and per_page |
//	| GET /repos/{owner}/{repo}/actions/runs | WorkflowRun list with branch, created, event, head_sha, status, page and per_page; filtered lists cap at 1000 runs; synthetic in-progress runs |
//	| GET /repos/{owner}/{repo}/actions/runs/{run_id} | one WorkflowRun, including synthetic in-progress runs |
//	| GET /repos/{owner}/{repo}/actions/runs/{run_id}/attempts/{attempt_number} | current run attempt or saved attempt history |
//	| GET /repos/{owner}/{repo}/actions/runs/{run_id}/attempts/{attempt_number}/jobs | Job list for one current or saved run attempt with page and per_page; 404 when the run or attempt is absent |
//	| GET /repos/{owner}/{repo}/actions/runs/{run_id}/jobs | Job list with filter, page and per_page |
//	| GET /repos/{owner}/{repo}/actions/jobs/{job_id}/logs | 302 redirect to the log content route, or 410 when absent |
//	| GET /repos/{owner}/{repo}/actions/jobs/{job_id}/logs/content | text log body truncated to max_bytes or Range suffix |
//	| GET /repos/{owner}/{repo}/actions/runners | scripted Runner list with page and per_page |
//	| GET /repos/{owner}/{repo}/branches/{branch}/protection | branch protection required checks; 404 when unset |
//	| GET /repos/{owner}/{repo}/rules/branches/{branch} | required-status-check rules; empty array when unset |
//	| GET /repos/{owner}/{repo}/issues | Issue and pull request list with existing filters and pagination |
//	| GET /repos/{owner}/{repo}/issues/comments | issue comment list |
//	| GET /repos/{owner}/{repo}/issues/{number} | one issue, including transferred and deleted cases |
//	| GET /repos/{owner}/{repo}/issues/{number}/events | issue close and reopen events |
//	| POST /repos/{owner}/{repo}/pulls | create a pull request from a RemoteBridge head |
//	| PATCH /repos/{owner}/{repo}/pulls/{number} | update pull request state |
//	| PATCH /repos/{owner}/{repo}/git/refs/heads/{branch} | fast-forward a remote branch; rejections, protection and required-check 422s |
//	| DELETE /repos/{owner}/{repo}/git/refs/heads/{branch} | delete a remote branch; 404 when absent |
//	| POST /repos/{owner}/{repo}/actions/runs/{run_id}/rerun-failed-jobs | increment run attempt and requeue failed jobs and checks |
//	| POST /repos/{owner}/{repo}/actions/runs/{run_id}/cancel | cancel in-progress jobs and the run; 409 when completed |
//
// Paths with slash-containing branch names are accepted on ref, compare and
// branch routes. Reads support deterministic ETag with If-None-Match 304; job
// log redirects include the log text in their ETag so conditional requests
// follow SetJobLog changes. List responses support Link first/prev/next/last
// pagination with prev clamped to the last page, plus Server.AbnormalPaginationAfter
// for intentionally abnormal pagination.
//
// # Scripted state and setters
//
// SetRepo, Rename, SetQuota, SetIssue, Issues, SetPullRequest, PullRequests,
// SetRun and RepoDetails configure repository identity and read fixtures.
// CreateIssue, ChangeIssue, Comment, AddComment, EditComment, IssueDetails and
// PullRequestComments drive issue and pull-request evaluation fixtures.
//
// Checks and statuses are stored per project and commit head. SetChecks and
// CompleteCheck script CheckRun values; SetCommitStatuses scripts Status
// values. SetWorkflowRuns, SetRunAttempt, SetAttemptJobs, SetJobs, SetJobLog,
// SetInProgressJobs and SetRunners script Actions runs, attempts, jobs, logs,
// synthetic in-progress work and runners. Reruns keep the previous attempt's
// run and jobs readable at their attempt number.
// SetProtection, SetRuleset and SetPushRestriction script branch protection,
// ruleset checks and push restriction 422 ProtectedBranch responses. Ref
// updates also answer message-only 422 required-check responses derived from
// the branch protection and ruleset required checks and the CheckRun or Status
// entries scripted for the pushed SHA (push restrictions take precedence).
// SetPullRequest and SetRun remain available for legacy fixtures.
//
// Writable ref paths use RemoteBridge for RemoteHead, UpdateRemoteRef and
// DeleteRemoteRef. Compare uses RemoteComparer when the bridge implements it.
// RemoteComparer returns "identical", "ahead", "behind" or "diverged";
// RefUpdateFailure classifies non-fast-forward and missing-ref update errors.
// Pull request creation and head refreshes read RemoteBridge.RemoteHead.
//
// # Faults and hooks
//
// Fail(Fault) keeps the legacy single-fault semantics for auth, rate-limit,
// server-error, timeout and page-failure kinds. Inject queues endpoint faults
// matched by "<METHOD> <path-pattern>" (an empty endpoint matches every
// modelled request) with Status, Body, Headers, Delay, Times and ApplyThenFail.
// ClearFaults removes queued faults and UnconsumedFaults returns copies of the
// remaining entries. Unmodelled requests ignore both fault mechanisms and do
// not consume queued Times.
//
// HookBefore and HookAfter identify request hook points. AbortAt can abort a
// matching request before side effects or after side effects but before the
// response; KillAt and KillOn run crash-injection hooks at those points.
// Rejected and handler-error requests do not run HookAfter hooks. Unmodelled
// requests run no hooks.
//
// Requests returns copies of every recorded request, including the arrival
// sequence, body and canonical route, with Authorization headers removed.
// RequestNotification returns a channel closed after the next recorded request.
//
// # Out of scope
//
// GitHub APIs not listed in the endpoint matrix above (for example repository
// contents, git trees and blobs, commit and branch creation, check-run or
// check-suite writes, issue write APIs, releases, workflow dispatch, searches
// and repository management) are intentionally out of scope. Requests to them
// are unmodelled 501 responses and fail the test at cleanup. L1, L2 and L3
// tests should rely only on the listed surface and the scripted setters.
package fakegithub
