package evals

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

func init() {
	registerProgram("gh", runGH)
}

func runGH() int {
	return ghMain(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.Getenv, os.Getwd)
}

func ghMain(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string, getwd func() (string, error)) int {
	controlURL := strings.TrimRight(getenv(ControlURLEnv), "/")
	if controlURL == "" {
		_, _ = fmt.Fprintf(stderr, "gh: 评测环境不支持: 没有设置 %s\n", ControlURLEnv)
		return 1
	}
	cwd, _ := getwd()
	req := ghControlRequest{
		Args:    slices.Clone(args),
		Cwd:     cwd,
		Token:   ghToken(getenv),
		Repo:    detectOriginRepo(cwd),
		Branch:  detectBranch(cwd),
		GHRepo:  getenv("GH_REPO"),
		Session: ghSessionName(getenv),
	}
	if ghReadsStdin(args) {
		data, err := io.ReadAll(stdin)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "gh: read stdin: %v\n", err)
			return 1
		}
		req.Stdin = string(data)
	}
	body, err := json.Marshal(req)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gh: encode control request: %v\n", err)
		return 1
	}
	httpReq, err := http.NewRequest(http.MethodPost, controlURL+ghControlPath, bytes.NewReader(body))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gh: build control request: %v\n", err)
		return 1
	}
	httpReq.Header.Set("Content-Type", "application/json")
	client := &http.Client{
		Timeout:   60 * time.Second,
		Transport: &http.Transport{Proxy: nil},
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gh: control request failed: %v\n", err)
		return 1
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_, _ = fmt.Fprintf(stderr, "gh: control status %s: %s\n", resp.Status, strings.TrimSpace(string(data)))
		return 1
	}
	var out ghControlResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		_, _ = fmt.Fprintf(stderr, "gh: decode control response: %v\n", err)
		return 1
	}
	if out.Stdout != "" {
		_, _ = io.WriteString(stdout, out.Stdout)
	}
	if out.Stderr != "" {
		_, _ = io.WriteString(stderr, out.Stderr)
	}
	return out.ExitCode
}

func ghToken(getenv func(string) string) string {
	return getenv(GHAuthEnv)
}

func ghSessionName(getenv func(string) string) string {
	if name := getenv("DEVFLOW_SESSION_NAME"); name != "" {
		return name
	}
	return getenv("DEVFLOW_SESSION")
}

func ghReadsStdin(args []string) bool {
	if len(args) == 0 {
		return false
	}
	isAPI := args[0] == "api"
	for i := 0; i < len(args); i++ {
		arg := args[i]
		for _, long := range []string{"--body-file", "--input"} {
			if arg == long && i+1 < len(args) && args[i+1] == "-" {
				return true
			}
			if strings.HasPrefix(arg, long+"=") && strings.TrimPrefix(arg, long+"=") == "-" {
				return true
			}
		}
		var value string
		hasValue := false
		switch {
		case arg == "--field" || arg == "-F":
			if i+1 < len(args) {
				value = args[i+1]
				hasValue = true
			}
		case strings.HasPrefix(arg, "--field="):
			value = strings.TrimPrefix(arg, "--field=")
			hasValue = true
		case strings.HasPrefix(arg, "-F="):
			value = strings.TrimPrefix(arg, "-F=")
			hasValue = true
		case strings.HasPrefix(arg, "-F") && len(arg) > 2:
			value = arg[2:]
			hasValue = true
		}
		if !hasValue {
			continue
		}
		if isAPI {
			if strings.HasSuffix(value, "=@-") {
				return true
			}
		} else if value == "-" {
			return true
		}
	}
	return false
}

func detectOriginRepo(cwd string) string {
	if cwd == "" {
		return ""
	}
	cmd := exec.Command("git", "-C", cwd, "config", "--get", "remote.origin.url") //nolint:gosec // cwd belongs to the session whose git config is being read.
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return repoFromRemoteURL(strings.TrimSpace(string(out)))
}

func repoFromRemoteURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var path string
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return ""
		}
		path = u.Path
	} else if _, after, ok := strings.Cut(raw, ":"); ok {
		path = after
	} else {
		return ""
	}
	path = strings.Trim(path, "/")
	path = strings.TrimSuffix(path, ".git")
	parts := strings.Split(path, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	return parts[0] + "/" + parts[1]
}

func detectBranch(cwd string) string {
	if cwd == "" {
		return ""
	}
	cmd := exec.Command("git", "-C", cwd, "symbolic-ref", "--short", "HEAD") //nolint:gosec // cwd belongs to the session whose branch is being read.
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

type flagKind int

const (
	flagBool flagKind = iota
	flagString
	flagMulti
)

type flagSpec struct {
	name    string
	kind    flagKind
	aliases []string
}

type flagDef struct {
	name string
	kind flagKind
}

func newFlagDefs(specs ...flagSpec) map[string]flagDef {
	defs := make(map[string]flagDef, len(specs)*2)
	for _, spec := range specs {
		def := flagDef{name: spec.name, kind: spec.kind}
		defs["--"+spec.name] = def
		for _, alias := range spec.aliases {
			defs[alias] = def
		}
	}
	return defs
}

type parsedFlags struct {
	bools      map[string]bool
	strings    map[string]string
	multis     map[string][]string
	set        map[string]bool
	positional []string
}

func (p *parsedFlags) has(name string) bool { return p.set[name] }
func (p *parsedFlags) bool(name string) bool {
	return p.bools[name]
}
func (p *parsedFlags) str(name string) string { return p.strings[name] }

func (p *parsedFlags) list(name string) []string {
	return splitList(p.multis[name])
}

type unsupportedFlagError struct {
	flag string
}

func (e *unsupportedFlagError) Error() string {
	return fmt.Sprintf("flag %s is not supported", e.flag)
}

func parseFlags(args []string, defs map[string]flagDef) (*parsedFlags, error) {
	p := &parsedFlags{
		bools:   map[string]bool{},
		strings: map[string]string{},
		multis:  map[string][]string{},
		set:     map[string]bool{},
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			p.positional = append(p.positional, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "--") && len(arg) > 2 {
			name, value, hasValue := strings.Cut(arg[2:], "=")
			def, ok := defs["--"+name]
			if !ok {
				return nil, &unsupportedFlagError{flag: "--" + name}
			}
			switch def.kind {
			case flagBool:
				parsed := true
				if hasValue {
					b, err := strconv.ParseBool(value)
					if err != nil {
						return nil, fmt.Errorf("invalid boolean for --%s: %q", name, value)
					}
					parsed = b
				}
				p.bools[def.name] = parsed
				p.set[def.name] = true
			case flagString, flagMulti:
				if !hasValue {
					if i+1 >= len(args) {
						return nil, fmt.Errorf("flag --%s needs an argument", name)
					}
					i++
					value = args[i]
				}
				p.assign(def, value)
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			short := arg[:2]
			def, ok := defs[short]
			if !ok {
				return nil, &unsupportedFlagError{flag: short}
			}
			rest := arg[2:]
			switch def.kind {
			case flagBool:
				if rest == "" {
					p.bools[def.name] = true
					p.set[def.name] = true
					continue
				}
				if strings.HasPrefix(rest, "=") {
					b, err := strconv.ParseBool(rest[1:])
					if err != nil {
						return nil, fmt.Errorf("invalid boolean for %s: %q", short, rest[1:])
					}
					p.bools[def.name] = b
					p.set[def.name] = true
					continue
				}
				for _, ch := range rest {
					cluster := "-" + string(ch)
					clusterDef, exists := defs[cluster]
					if !exists {
						return nil, &unsupportedFlagError{flag: cluster}
					}
					if clusterDef.kind != flagBool {
						return nil, fmt.Errorf("flag %s needs an argument", cluster)
					}
					p.bools[clusterDef.name] = true
					p.set[clusterDef.name] = true
				}
			case flagString, flagMulti:
				value := rest
				if value == "" {
					if i+1 >= len(args) {
						return nil, fmt.Errorf("flag %s needs an argument", short)
					}
					i++
					value = args[i]
				} else if strings.HasPrefix(value, "=") {
					value = value[1:]
				}
				p.assign(def, value)
			}
			continue
		}
		p.positional = append(p.positional, arg)
	}
	return p, nil
}

func (p *parsedFlags) assign(def flagDef, value string) {
	p.set[def.name] = true
	if def.kind == flagMulti {
		p.multis[def.name] = append(p.multis[def.name], value)
		return
	}
	p.strings[def.name] = value
}

func parseFlagsOrResult(args []string, defs map[string]flagDef) (*parsedFlags, *ghRunResult) {
	p, err := parseFlags(args, defs)
	if err == nil {
		return p, nil
	}
	var ue *unsupportedFlagError
	if errors.As(err, &ue) {
		res := unsupportedResult("%s", ue.Error())
		return nil, &res
	}
	res := errorResult("%s", err.Error())
	return nil, &res
}

func splitList(values []string) []string {
	var out []string
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			part = strings.TrimSpace(part)
			if part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

func successResult(stdout string) ghRunResult {
	return ghRunResult{stdout: stdout}
}

func errorResult(format string, args ...any) ghRunResult {
	return ghRunResult{exitCode: 1, stderr: "gh: " + fmt.Sprintf(format, args...) + "\n"}
}

func unsupportedResult(format string, args ...any) ghRunResult {
	return ghRunResult{
		exitCode:    1,
		stderr:      "gh: 评测环境不支持: " + fmt.Sprintf(format, args...) + "\n",
		unsupported: true,
	}
}

func readLocalFile(cwd, path, stdin string) (string, error) {
	if path == "-" {
		return stdin, nil
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	data, err := os.ReadFile(path) //nolint:gosec // The fake gh reads paths supplied to the command being doubled.
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	return string(data), nil
}

func normalizeRepo(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("empty repository")
	}
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return "", fmt.Errorf("invalid repository %q", raw)
		}
		raw = strings.Trim(u.Path, "/")
	}
	parts := strings.Split(strings.Trim(raw, "/"), "/")
	if len(parts) == 3 {
		parts = parts[1:]
	}
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", fmt.Errorf("invalid repository %q", raw)
	}
	return parts[0] + "/" + parts[1], nil
}

func splitProject(project string) (owner, name string) {
	owner, name, ok := strings.Cut(project, "/")
	if !ok {
		return "", project
	}
	return owner, name
}

func (c *Control) projectFor(req ghControlRequest, p *parsedFlags) (string, error) {
	if p != nil && p.has("repo") {
		return normalizeRepo(p.str("repo"))
	}
	if req.GHRepo != "" {
		return normalizeRepo(req.GHRepo)
	}
	if req.Repo != "" {
		return req.Repo, nil
	}
	return "", errors.New("not a git repository (or any of the parent directories): .git")
}

func (c *Control) author(req ghControlRequest) string {
	if req.Session != "" {
		return req.Session
	}
	return c.sessionName
}

func (c *Control) repoExists(project string) bool {
	_, ok := c.gh.RepoDetails(project)
	return ok
}

func normalizeLogins(logins []string, author string) []string {
	out := make([]string, 0, len(logins))
	for _, login := range logins {
		if login == "@me" {
			login = author
		}
		if login == "" {
			continue
		}
		out = append(out, login)
	}
	return out
}

func addUniqueFold(base []string, extra []string) []string {
	out := slices.Clone(base)
	for _, value := range extra {
		if !containsFold(out, value) {
			out = append(out, value)
		}
	}
	return out
}

func removeFold(base []string, remove []string) []string {
	out := make([]string, 0, len(base))
	for _, value := range base {
		if !containsFold(remove, value) {
			out = append(out, value)
		}
	}
	return out
}

func containsFold(list []string, value string) bool {
	for _, item := range list {
		if strings.EqualFold(item, value) {
			return true
		}
	}
	return false
}

var digitsPattern = regexp.MustCompile(`^[0-9]+$`)

func parseIssueNumber(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if digitsPattern.MatchString(raw) {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return 0, fmt.Errorf("invalid issue %q", raw)
		}
		return n, nil
	}
	u, err := url.Parse(raw)
	if err == nil {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		for i := 0; i+1 < len(parts); i++ {
			if parts[i] == "issues" && digitsPattern.MatchString(parts[i+1]) {
				n, _ := strconv.Atoi(parts[i+1])
				if n >= 1 {
					return n, nil
				}
			}
		}
	}
	return 0, fmt.Errorf("invalid issue %q", raw)
}

func parsePullNumber(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if digitsPattern.MatchString(raw) {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return 0, fmt.Errorf("invalid pull request %q", raw)
		}
		return n, nil
	}
	u, err := url.Parse(raw)
	if err == nil {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		for i := 0; i+1 < len(parts); i++ {
			if (parts[i] == "pull" || parts[i] == "pulls") && digitsPattern.MatchString(parts[i+1]) {
				n, _ := strconv.Atoi(parts[i+1])
				if n >= 1 {
					return n, nil
				}
			}
		}
	}
	return 0, fmt.Errorf("invalid pull request %q", raw)
}

func parsePositiveInt(raw string, fallback int) (int, error) {
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("invalid value %q", raw)
	}
	return n, nil
}

func readBodyOption(req ghControlRequest, p *parsedFlags, bodyKey, fileKey string) (string, bool, error) {
	hasBody := p.has(bodyKey)
	hasFile := p.has(fileKey)
	if hasBody && hasFile {
		return "", false, fmt.Errorf("cannot use --%s and --%s together", bodyKey, fileKey)
	}
	if !hasBody && !hasFile {
		return "", false, nil
	}
	if hasBody {
		return p.str(bodyKey), true, nil
	}
	body, err := readLocalFile(req.Cwd, p.str(fileKey), req.Stdin)
	if err != nil {
		return "", false, err
	}
	return body, true, nil
}

func normalizeIssueRefs(values []string) ([]int, error) {
	out := make([]int, 0, len(values))
	for _, value := range values {
		n, err := parseIssueNumber(value)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

var (
	issueJSONFields = []string{
		"assignees", "author", "blockedBy", "blocking", "body", "closed", "closedAt",
		"closedByPullRequestsReferences", "comments", "createdAt", "id", "isPinned",
		"issueType", "labels", "milestone", "number", "parent", "projectCards",
		"projectItems", "reactionGroups", "state", "stateReason", "subIssues",
		"subIssuesSummary", "title", "updatedAt", "url",
	}
	labelJSONFields = []string{
		"color", "createdAt", "description", "id", "isDefault", "name", "updatedAt", "url",
	}
	prJSONFields = []string{
		"additions", "assignees", "author", "autoMergeRequest", "baseRefName", "baseRefOid",
		"body", "changedFiles", "closed", "closedAt", "closingIssuesReferences", "comments",
		"commits", "createdAt", "deletions", "files", "fullDatabaseId", "headRefName",
		"headRefOid", "headRepository", "headRepositoryOwner", "id", "isCrossRepository",
		"isDraft", "labels", "latestReviews", "maintainerCanModify", "mergeCommit",
		"mergeStateStatus", "mergeable", "mergedAt", "mergedBy", "milestone", "number",
		"potentialMergeCommit", "projectCards", "projectItems", "reactionGroups",
		"reviewDecision", "reviewRequests", "reviews", "state", "statusCheckRollup",
		"title", "updatedAt", "url",
	}
	repoJSONFields = []string{
		"archivedAt", "assignableUsers", "codeOfConduct", "contactLinks", "createdAt",
		"defaultBranchRef", "deleteBranchOnMerge", "description", "diskUsage", "forkCount",
		"fundingLinks", "hasDiscussionsEnabled", "hasIssuesEnabled", "hasProjectsEnabled",
		"hasWikiEnabled", "homepageUrl", "id", "isArchived", "isBlankIssuesEnabled", "isEmpty",
		"isFork", "isInOrganization", "isMirror", "isPrivate", "isSecurityPolicyEnabled",
		"isTemplate", "isUserConfigurationRepository", "issueTemplates", "issues", "labels",
		"languages", "latestRelease", "licenseInfo", "mentionableUsers", "mergeCommitAllowed",
		"milestones", "mirrorUrl", "name", "nameWithOwner", "openGraphImageUrl", "owner",
		"parent", "primaryLanguage", "projects", "projectsV2", "pullRequestTemplates",
		"pullRequests", "pushedAt", "rebaseMergeAllowed", "repositoryTopics",
		"securityPolicyUrl", "squashMergeAllowed", "sshUrl", "stargazerCount",
		"templateRepository", "updatedAt", "url", "usesCustomOpenGraphImage",
		"viewerCanAdminister", "viewerDefaultCommitEmail", "viewerDefaultMergeMethod",
		"viewerHasStarred", "viewerPermission", "viewerPossibleCommitEmails",
		"viewerSubscription", "visibility", "watchers",
	}
)

func fieldSet(fields []string) map[string]bool {
	out := make(map[string]bool, len(fields))
	for _, field := range fields {
		out[field] = true
	}
	return out
}

func parseJSONFields(p *parsedFlags, allowed map[string]bool) ([]string, bool, error) {
	if !p.has("json") {
		return nil, false, nil
	}
	raw := p.str("json")
	if strings.TrimSpace(raw) == "" {
		return nil, true, errors.New("--json requires at least one field")
	}
	parts := strings.Split(raw, ",")
	fields := make([]string, 0, len(parts))
	for _, part := range parts {
		field := strings.TrimSpace(part)
		if field == "" {
			return nil, true, errors.New("empty JSON field")
		}
		if !allowed[field] {
			return nil, true, fmt.Errorf("unknown JSON field: %q", field)
		}
		fields = append(fields, field)
	}
	return fields, true, nil
}

func selectFields(full map[string]any, fields []string) map[string]any {
	out := make(map[string]any, len(fields))
	for _, field := range fields {
		out[field] = full[field]
	}
	return out
}

func formatJSONOutput(value any, jqExpr string) ghRunResult {
	if jqExpr != "" {
		raw, err := applyJQ(value, jqExpr)
		if err != nil {
			return errorResult("%s", err.Error())
		}
		return successResult(string(raw))
	}
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return errorResult("encode JSON: %v", err)
	}
	return successResult(string(raw) + "\n")
}

func applyJQ(value any, expr string) ([]byte, error) {
	input, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode jq input: %w", err)
	}
	jqPath, err := exec.LookPath("jq")
	if err != nil {
		if _, statErr := os.Stat("/usr/bin/jq"); statErr == nil {
			jqPath = "/usr/bin/jq"
		} else {
			return nil, errors.New("jq is not installed")
		}
	}
	cmd := exec.Command(jqPath, "-r", expr) //nolint:gosec // jq is the machine utility and expr is a user-supplied filter.
	cmd.Stdin = bytes.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("jq: %s", msg)
	}
	return stdout.Bytes(), nil
}

func formatGHTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func ghTimeValue(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return formatGHTime(t)
}

func stateReasonValue(reason string) any {
	if reason == "" {
		return nil
	}
	return strings.ToUpper(strings.ReplaceAll(strings.ReplaceAll(reason, " ", "_"), "-", "_"))
}

func nodeID(d fakegithub.IssueDetail) string {
	if d.ID != 0 {
		return strconv.FormatInt(d.ID, 10)
	}
	return "I_" + strconv.Itoa(d.Number)
}

func issueRestURL(project string, number int) string {
	return fmt.Sprintf("https://github.com/%s/issues/%d", project, number)
}

func (c *Control) issueFullJSON(project string, d fakegithub.IssueDetail, all []fakegithub.IssueDetail) map[string]any {
	assignees := make([]any, 0, len(d.Assignees))
	for _, assignee := range d.Assignees {
		assignees = append(assignees, map[string]any{"login": assignee})
	}
	labels := c.issueLabelObjects(project, d.Labels)
	comments := make([]any, 0, len(d.Comments))
	for _, comment := range d.Comments {
		comments = append(comments, map[string]any{
			"author":    map[string]any{"login": comment.Author},
			"body":      comment.Body,
			"createdAt": formatGHTime(comment.CreatedAt),
			"id":        strconv.FormatInt(comment.ID, 10),
			"updatedAt": formatGHTime(comment.CreatedAt),
			"url":       fmt.Sprintf("https://github.com/%s/issues/%d#issuecomment-%d", project, d.Number, comment.ID),
		})
	}
	var parent any
	var children []any
	for _, other := range all {
		if d.Parent != 0 && other.Number == d.Parent {
			parent = map[string]any{
				"id":     nodeID(other),
				"number": other.Number,
				"title":  other.Title,
				"state":  strings.ToUpper(other.State),
				"url":    issueRestURL(project, other.Number),
			}
		}
		if other.Parent == d.Number {
			children = append(children, map[string]any{
				"id":     nodeID(other),
				"number": other.Number,
				"title":  other.Title,
				"state":  strings.ToUpper(other.State),
				"url":    issueRestURL(project, other.Number),
			})
		}
	}
	if children == nil {
		children = []any{}
	}
	completed := 0
	for _, other := range all {
		if other.Parent == d.Number && other.State == "closed" {
			completed++
		}
	}
	var issueType any
	if d.Type != "" {
		issueType = map[string]any{"id": d.Type, "name": d.Type}
	}
	return map[string]any{
		"assignees":                      assignees,
		"author":                         map[string]any{"login": ""},
		"blockedBy":                      []any{},
		"blocking":                       []any{},
		"body":                           d.Body,
		"closed":                         d.State == "closed",
		"closedAt":                       ghTimeValue(d.ClosedAt),
		"closedByPullRequestsReferences": []any{},
		"comments":                       comments,
		"createdAt":                      formatGHTime(d.CreatedAt),
		"id":                             nodeID(d),
		"isPinned":                       false,
		"issueType":                      issueType,
		"labels":                         labels,
		"milestone":                      nil,
		"number":                         d.Number,
		"parent":                         parent,
		"projectCards":                   []any{},
		"projectItems":                   []any{},
		"reactionGroups":                 []any{},
		"state":                          strings.ToUpper(d.State),
		"stateReason":                    stateReasonValue(d.StateReason),
		"subIssues":                      children,
		"subIssuesSummary": map[string]any{
			"total":     len(children),
			"completed": completed,
		},
		"title":     d.Title,
		"updatedAt": formatGHTime(d.UpdatedAt),
		"url":       issueRestURL(project, d.Number),
	}
}

func (c *Control) issueLabelObjects(project string, names []string) []any {
	out := make([]any, 0, len(names))
	registry := c.labels[strings.ToLower(project)]
	for _, name := range names {
		color := "ededed"
		description := ""
		display := name
		if info, ok := registry[strings.ToLower(name)]; ok {
			if info.color != "" {
				color = info.color
			}
			description = info.description
			if info.name != "" {
				display = info.name
			}
		}
		out = append(out, map[string]any{
			"id":          display,
			"name":        display,
			"description": description,
			"color":       color,
		})
	}
	return out
}

func issueTextView(project string, d fakegithub.IssueDetail, showComments bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "title:\t%s\n", d.Title)
	fmt.Fprintf(&b, "state:\t%s\n", strings.ToUpper(d.State))
	fmt.Fprintf(&b, "labels:\t%s\n", strings.Join(d.Labels, ", "))
	fmt.Fprintf(&b, "comments:\t%d\n", len(d.Comments))
	fmt.Fprintf(&b, "assignees:\t%s\n", strings.Join(d.Assignees, ", "))
	fmt.Fprintf(&b, "number:\t%d\n", d.Number)
	fmt.Fprintf(&b, "--\n%s\n", d.Body)
	if showComments {
		for _, comment := range d.Comments {
			fmt.Fprintf(&b, "--\n%s commented:\n%s\n", comment.Author, comment.Body)
		}
	}
	_ = project
	return b.String()
}

func (c *Control) executeGH(req ghControlRequest) ghRunResult {
	args := req.Args
	if len(args) == 0 {
		return errorResult("a command is required")
	}
	switch args[0] {
	case "issue":
		return c.executeIssue(req, args[1:])
	case "label":
		return c.executeLabel(req, args[1:])
	case "pr":
		return c.executePR(req, args[1:])
	case "repo":
		return c.executeRepo(req, args[1:])
	case "auth":
		return c.executeAuth(req, args[1:])
	case "api":
		return c.executeAPI(req, args[1:])
	default:
		return unsupportedResult("command %q is not supported", args[0])
	}
}

func (c *Control) executeIssue(req ghControlRequest, args []string) ghRunResult {
	if len(args) == 0 {
		return unsupportedResult("command %q is not supported", "issue")
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "create":
		return c.issueCreate(req, rest)
	case "edit":
		return c.issueEdit(req, rest)
	case "comment":
		return c.issueComment(req, rest)
	case "close":
		return c.issueClose(req, rest)
	case "reopen":
		return c.issueReopen(req, rest)
	case "view":
		return c.issueView(req, rest)
	case "list":
		return c.issueList(req, rest)
	default:
		return unsupportedResult("command %q is not supported", "issue "+sub)
	}
}

func (c *Control) issueCreate(req ghControlRequest, args []string) ghRunResult {
	defs := newFlagDefs(
		flagSpec{name: "title", kind: flagString, aliases: []string{"-t"}},
		flagSpec{name: "body", kind: flagString, aliases: []string{"-b"}},
		flagSpec{name: "body-file", kind: flagString, aliases: []string{"-F"}},
		flagSpec{name: "label", kind: flagMulti, aliases: []string{"-l"}},
		flagSpec{name: "assignee", kind: flagMulti, aliases: []string{"-a"}},
		flagSpec{name: "type", kind: flagString},
		flagSpec{name: "parent", kind: flagString},
		flagSpec{name: "repo", kind: flagString, aliases: []string{"-R"}},
	)
	p, bad := parseFlagsOrResult(args, defs)
	if bad != nil {
		return *bad
	}
	if len(p.positional) > 0 {
		return errorResult("unexpected argument %q", p.positional[0])
	}
	project, err := c.projectFor(req, p)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	if !c.repoExists(project) {
		return errorResult("repository %q not found (HTTP 404)", project)
	}
	title := p.str("title")
	if title == "" {
		return errorResult("title is required")
	}
	body, _, err := readBodyOption(req, p, "body", "body-file")
	if err != nil {
		return errorResult("%s", err.Error())
	}
	parent := 0
	if p.has("parent") {
		parent, err = parseIssueNumber(p.str("parent"))
		if err != nil {
			return errorResult("%s", err.Error())
		}
		if !slices.ContainsFunc(c.gh.IssueDetails(project), func(d fakegithub.IssueDetail) bool { return d.Number == parent }) {
			return errorResult("parent issue #%d not found", parent)
		}
	}
	detail := fakegithub.IssueDetail{
		Issue:     fakegithub.Issue{Title: title, Labels: p.list("label")},
		Body:      body,
		Type:      p.str("type"),
		Assignees: normalizeLogins(p.list("assignee"), c.author(req)),
		Parent:    parent,
	}
	created := c.gh.CreateIssue(project, detail)
	return successResult(fmt.Sprintf("https://github.com/%s/issues/%d\n", project, created.Number))
}

func (c *Control) issueEdit(req ghControlRequest, args []string) ghRunResult {
	defs := newFlagDefs(
		flagSpec{name: "add-label", kind: flagMulti},
		flagSpec{name: "remove-label", kind: flagMulti},
		flagSpec{name: "title", kind: flagString, aliases: []string{"-t"}},
		flagSpec{name: "body", kind: flagString, aliases: []string{"-b"}},
		flagSpec{name: "body-file", kind: flagString, aliases: []string{"-F"}},
		flagSpec{name: "add-assignee", kind: flagMulti},
		flagSpec{name: "remove-assignee", kind: flagMulti},
		flagSpec{name: "type", kind: flagString},
		flagSpec{name: "remove-type", kind: flagBool},
		flagSpec{name: "parent", kind: flagString},
		flagSpec{name: "remove-parent", kind: flagBool},
		flagSpec{name: "add-sub-issue", kind: flagMulti},
		flagSpec{name: "remove-sub-issue", kind: flagMulti},
		flagSpec{name: "repo", kind: flagString, aliases: []string{"-R"}},
	)
	p, bad := parseFlagsOrResult(args, defs)
	if bad != nil {
		return *bad
	}
	if len(p.positional) == 0 {
		return errorResult("an issue number is required")
	}
	numbers, err := normalizeIssueRefs(p.positional)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	project, err := c.projectFor(req, p)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	if !c.repoExists(project) {
		return errorResult("repository %q not found (HTTP 404)", project)
	}
	all := c.gh.IssueDetails(project)
	byNumber := make(map[int]fakegithub.IssueDetail, len(all))
	for _, detail := range all {
		byNumber[detail.Number] = detail
	}
	for _, number := range numbers {
		if _, ok := byNumber[number]; !ok {
			return errorResult("issue #%d not found", number)
		}
	}
	body, hasBody, err := readBodyOption(req, p, "body", "body-file")
	if err != nil {
		return errorResult("%s", err.Error())
	}
	parent := 0
	hasParent := p.has("parent")
	if hasParent {
		parent, err = parseIssueNumber(p.str("parent"))
		if err != nil {
			return errorResult("%s", err.Error())
		}
		if _, ok := byNumber[parent]; !ok {
			return errorResult("parent issue #%d not found", parent)
		}
	}
	author := c.author(req)
	addLabels := p.list("add-label")
	removeLabels := p.list("remove-label")
	addAssignees := normalizeLogins(p.list("add-assignee"), author)
	removeAssignees := normalizeLogins(p.list("remove-assignee"), author)
	addChildren, err := normalizeIssueRefs(p.list("add-sub-issue"))
	if err != nil {
		return errorResult("%s", err.Error())
	}
	removeChildren, err := normalizeIssueRefs(p.list("remove-sub-issue"))
	if err != nil {
		return errorResult("%s", err.Error())
	}
	for _, child := range append(slices.Clone(addChildren), removeChildren...) {
		if _, ok := byNumber[child]; !ok {
			return errorResult("issue #%d not found", child)
		}
	}
	simulated := make(map[int]int, len(byNumber))
	for number, detail := range byNumber {
		simulated[number] = detail.Parent
	}
	for _, number := range numbers {
		if hasParent {
			if parent == number {
				return errorResult("issue #%d cannot be its own parent", number)
			}
			if parentChainHas(simulated, parent, number) {
				return errorResult("issue #%d cannot have parent #%d: would create a cycle", number, parent)
			}
			simulated[number] = parent
		}
		if p.bool("remove-parent") {
			simulated[number] = 0
		}
		for _, child := range addChildren {
			if child == number {
				return errorResult("issue #%d cannot be its own sub-issue", number)
			}
			if parentChainHas(simulated, number, child) {
				return errorResult("issue #%d cannot be a sub-issue of #%d: would create a cycle", child, number)
			}
			simulated[child] = number
		}
		for _, child := range removeChildren {
			if simulated[child] == number {
				simulated[child] = 0
			}
		}
	}
	for _, number := range numbers {
		if err := c.gh.ChangeIssue(project, number, func(d *fakegithub.IssueDetail) {
			if p.has("title") {
				d.Title = p.str("title")
			}
			if hasBody {
				d.Body = body
			}
			d.Labels = addUniqueFold(d.Labels, addLabels)
			d.Labels = removeFold(d.Labels, removeLabels)
			d.Assignees = addUniqueFold(d.Assignees, addAssignees)
			d.Assignees = removeFold(d.Assignees, removeAssignees)
			if p.has("type") {
				d.Type = p.str("type")
			}
			if p.bool("remove-type") {
				d.Type = ""
			}
			if hasParent {
				d.Parent = parent
			}
			if p.bool("remove-parent") {
				d.Parent = 0
			}
		}); err != nil {
			return errorResult("%s", err.Error())
		}
		for _, child := range addChildren {
			if err := c.gh.ChangeIssue(project, child, func(d *fakegithub.IssueDetail) {
				d.Parent = number
			}); err != nil {
				return errorResult("%s", err.Error())
			}
		}
		for _, child := range removeChildren {
			if err := c.gh.ChangeIssue(project, child, func(d *fakegithub.IssueDetail) {
				if d.Parent == number {
					d.Parent = 0
				}
			}); err != nil {
				return errorResult("%s", err.Error())
			}
		}
	}
	return successResult("")
}

func parentChainHas(parents map[int]int, start, target int) bool {
	seen := map[int]bool{}
	for current := start; current != 0 && !seen[current]; current = parents[current] {
		if current == target {
			return true
		}
		seen[current] = true
	}
	return false
}

func (c *Control) issueComment(req ghControlRequest, args []string) ghRunResult {
	defs := newFlagDefs(
		flagSpec{name: "body", kind: flagString, aliases: []string{"-b"}},
		flagSpec{name: "body-file", kind: flagString, aliases: []string{"-F"}},
		flagSpec{name: "repo", kind: flagString, aliases: []string{"-R"}},
	)
	p, bad := parseFlagsOrResult(args, defs)
	if bad != nil {
		return *bad
	}
	if len(p.positional) != 1 {
		return errorResult("expected one issue number")
	}
	number, err := parseIssueNumber(p.positional[0])
	if err != nil {
		return errorResult("%s", err.Error())
	}
	project, err := c.projectFor(req, p)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	body, present, err := readBodyOption(req, p, "body", "body-file")
	if err != nil {
		return errorResult("%s", err.Error())
	}
	if !present {
		return errorResult("body is required")
	}
	if err := c.gh.Comment(project, number, c.author(req), body); err != nil {
		return errorResult("%s", err.Error())
	}
	commentID := int64(0)
	for _, detail := range c.gh.IssueDetails(project) {
		if detail.Number == number {
			if len(detail.Comments) > 0 {
				commentID = detail.Comments[len(detail.Comments)-1].ID
			}
			break
		}
	}
	if commentID == 0 {
		if comments := c.gh.PullRequestComments(project, number); len(comments) > 0 {
			commentID = comments[len(comments)-1].ID
		}
	}
	return successResult(fmt.Sprintf("https://github.com/%s/issues/%d#issuecomment-%d\n", project, number, commentID))
}

func normalizeCloseReason(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "completed":
		return "completed", nil
	case "not planned", "not_planned":
		return "not_planned", nil
	case "duplicate":
		return "duplicate", nil
	default:
		return "", fmt.Errorf("invalid close reason %q", raw)
	}
}

func (c *Control) issueClose(req ghControlRequest, args []string) ghRunResult {
	defs := newFlagDefs(
		flagSpec{name: "comment", kind: flagString, aliases: []string{"-c"}},
		flagSpec{name: "reason", kind: flagString, aliases: []string{"-r"}},
		flagSpec{name: "repo", kind: flagString, aliases: []string{"-R"}},
	)
	p, bad := parseFlagsOrResult(args, defs)
	if bad != nil {
		return *bad
	}
	if len(p.positional) != 1 {
		return errorResult("expected one issue number")
	}
	number, err := parseIssueNumber(p.positional[0])
	if err != nil {
		return errorResult("%s", err.Error())
	}
	project, err := c.projectFor(req, p)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	reason := ""
	hasReason := p.has("reason")
	if hasReason {
		reason, err = normalizeCloseReason(p.str("reason"))
		if err != nil {
			return errorResult("%s", err.Error())
		}
	}
	if err := c.gh.ChangeIssue(project, number, func(d *fakegithub.IssueDetail) {
		d.State = "closed"
		if hasReason {
			d.StateReason = reason
		}
	}); err != nil {
		return errorResult("%s", err.Error())
	}
	if p.has("comment") && p.str("comment") != "" {
		if err := c.gh.Comment(project, number, c.author(req), p.str("comment")); err != nil {
			return errorResult("%s", err.Error())
		}
	}
	return successResult("")
}

func (c *Control) issueReopen(req ghControlRequest, args []string) ghRunResult {
	defs := newFlagDefs(
		flagSpec{name: "comment", kind: flagString, aliases: []string{"-c"}},
		flagSpec{name: "repo", kind: flagString, aliases: []string{"-R"}},
	)
	p, bad := parseFlagsOrResult(args, defs)
	if bad != nil {
		return *bad
	}
	if len(p.positional) != 1 {
		return errorResult("expected one issue number")
	}
	number, err := parseIssueNumber(p.positional[0])
	if err != nil {
		return errorResult("%s", err.Error())
	}
	project, err := c.projectFor(req, p)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	if err := c.gh.ChangeIssue(project, number, func(d *fakegithub.IssueDetail) {
		d.State = "open"
	}); err != nil {
		return errorResult("%s", err.Error())
	}
	if p.has("comment") && p.str("comment") != "" {
		if err := c.gh.Comment(project, number, c.author(req), p.str("comment")); err != nil {
			return errorResult("%s", err.Error())
		}
	}
	return successResult("")
}

func (c *Control) issueView(req ghControlRequest, args []string) ghRunResult {
	defs := newFlagDefs(
		flagSpec{name: "comments", kind: flagBool, aliases: []string{"-c"}},
		flagSpec{name: "jq", kind: flagString, aliases: []string{"-q"}},
		flagSpec{name: "json", kind: flagString},
		flagSpec{name: "repo", kind: flagString, aliases: []string{"-R"}},
	)
	p, bad := parseFlagsOrResult(args, defs)
	if bad != nil {
		return *bad
	}
	if len(p.positional) != 1 {
		return errorResult("expected one issue number")
	}
	number, err := parseIssueNumber(p.positional[0])
	if err != nil {
		return errorResult("%s", err.Error())
	}
	project, err := c.projectFor(req, p)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	fields, hasJSON, err := parseJSONFields(p, issueJSONFieldSet)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	if p.has("jq") && !hasJSON {
		return errorResult("cannot use `--jq` without specifying `--json`")
	}
	all := c.gh.IssueDetails(project)
	var detail fakegithub.IssueDetail
	found := false
	for _, item := range all {
		if item.Number == number {
			detail = item
			found = true
			break
		}
	}
	if !found {
		return errorResult("issue #%d not found in %s", number, project)
	}
	if hasJSON {
		full := c.issueFullJSON(project, detail, all)
		return formatJSONOutput(selectFields(full, fields), p.str("jq"))
	}
	return successResult(issueTextView(project, detail, p.bool("comments")))
}

var issueJSONFieldSet = fieldSet(issueJSONFields)

func (c *Control) issueList(req ghControlRequest, args []string) ghRunResult {
	defs := newFlagDefs(
		flagSpec{name: "state", kind: flagString, aliases: []string{"-s"}},
		flagSpec{name: "label", kind: flagMulti, aliases: []string{"-l"}},
		flagSpec{name: "assignee", kind: flagMulti, aliases: []string{"-a"}},
		flagSpec{name: "limit", kind: flagString, aliases: []string{"-L"}},
		flagSpec{name: "jq", kind: flagString, aliases: []string{"-q"}},
		flagSpec{name: "json", kind: flagString},
		flagSpec{name: "repo", kind: flagString, aliases: []string{"-R"}},
	)
	p, bad := parseFlagsOrResult(args, defs)
	if bad != nil {
		return *bad
	}
	if len(p.positional) > 0 {
		return errorResult("unexpected argument %q", p.positional[0])
	}
	state := "open"
	if p.has("state") {
		state = strings.ToLower(p.str("state"))
	}
	if state != "open" && state != "closed" && state != "all" {
		return errorResult("invalid state %q: must be one of {open|closed|all}", p.str("state"))
	}
	limit, err := parsePositiveInt(p.str("limit"), 30)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	project, err := c.projectFor(req, p)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	if !c.repoExists(project) {
		return errorResult("repository %q not found (HTTP 404)", project)
	}
	fields, hasJSON, err := parseJSONFields(p, issueJSONFieldSet)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	if p.has("jq") && !hasJSON {
		return errorResult("cannot use `--jq` without specifying `--json`")
	}
	labels := p.list("label")
	assignees := normalizeLogins(p.list("assignee"), c.author(req))
	all := c.gh.IssueDetails(project)
	filtered := make([]fakegithub.IssueDetail, 0, len(all))
	for _, detail := range all {
		if state != "all" && detail.State != state {
			continue
		}
		ok := true
		for _, label := range labels {
			if !containsFold(detail.Labels, label) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		if len(assignees) > 0 {
			matched := false
			for _, assignee := range assignees {
				if containsFold(detail.Assignees, assignee) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		filtered = append(filtered, detail)
	}
	slices.SortStableFunc(filtered, func(a, b fakegithub.IssueDetail) int {
		if cmp := b.CreatedAt.Compare(a.CreatedAt); cmp != 0 {
			return cmp
		}
		return b.Number - a.Number
	})
	if len(filtered) > limit {
		filtered = filtered[:limit]
	}
	if hasJSON {
		items := make([]any, 0, len(filtered))
		for _, detail := range filtered {
			full := c.issueFullJSON(project, detail, all)
			items = append(items, selectFields(full, fields))
		}
		return formatJSONOutput(items, p.str("jq"))
	}
	var b strings.Builder
	for _, detail := range filtered {
		fmt.Fprintf(&b, "#%d\t%s\t%s\n", detail.Number, detail.Title, strings.Join(detail.Labels, ", "))
	}
	return successResult(b.String())
}

func (c *Control) executeLabel(req ghControlRequest, args []string) ghRunResult {
	if len(args) == 0 {
		return unsupportedResult("command %q is not supported", "label")
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "list":
		return c.labelList(req, rest)
	case "create":
		return c.labelCreate(req, rest)
	default:
		return unsupportedResult("command %q is not supported", "label "+sub)
	}
}

var labelJSONFieldSet = fieldSet(labelJSONFields)

func (c *Control) projectLabels(project string) []ghLabel {
	combined := map[string]ghLabel{}
	for key, info := range c.labels[strings.ToLower(project)] {
		combined[key] = info
	}
	for _, detail := range c.gh.IssueDetails(project) {
		for _, name := range detail.Labels {
			key := strings.ToLower(name)
			if _, ok := combined[key]; !ok {
				combined[key] = ghLabel{
					name:      name,
					color:     "ededed",
					createdAt: detail.CreatedAt,
					updatedAt: detail.UpdatedAt,
				}
			}
		}
	}
	out := make([]ghLabel, 0, len(combined))
	for _, info := range combined {
		out = append(out, info)
	}
	return out
}

func labelFullJSON(project string, info ghLabel) map[string]any {
	color := info.color
	if color == "" {
		color = "ededed"
	}
	return map[string]any{
		"color":       color,
		"createdAt":   formatGHTime(info.createdAt),
		"description": info.description,
		"id":          info.name,
		"isDefault":   false,
		"name":        info.name,
		"updatedAt":   formatGHTime(info.updatedAt),
		"url":         fmt.Sprintf("https://github.com/%s/labels/%s", project, url.PathEscape(info.name)),
	}
}

func (c *Control) labelList(req ghControlRequest, args []string) ghRunResult {
	defs := newFlagDefs(
		flagSpec{name: "jq", kind: flagString, aliases: []string{"-q"}},
		flagSpec{name: "json", kind: flagString},
		flagSpec{name: "limit", kind: flagString, aliases: []string{"-L"}},
		flagSpec{name: "order", kind: flagString},
		flagSpec{name: "search", kind: flagString, aliases: []string{"-S"}},
		flagSpec{name: "sort", kind: flagString},
		flagSpec{name: "repo", kind: flagString, aliases: []string{"-R"}},
	)
	p, bad := parseFlagsOrResult(args, defs)
	if bad != nil {
		return *bad
	}
	if len(p.positional) > 0 {
		return errorResult("unexpected argument %q", p.positional[0])
	}
	limit, err := parsePositiveInt(p.str("limit"), 30)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	order := "asc"
	if p.has("order") {
		order = strings.ToLower(p.str("order"))
	}
	if order != "asc" && order != "desc" {
		return errorResult("invalid order %q: must be one of {asc|desc}", p.str("order"))
	}
	sortKey := "created"
	if p.has("sort") {
		sortKey = strings.ToLower(p.str("sort"))
	}
	if sortKey != "created" && sortKey != "name" {
		return errorResult("invalid sort %q: must be one of {created|name}", p.str("sort"))
	}
	project, err := c.projectFor(req, p)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	if !c.repoExists(project) {
		return errorResult("repository %q not found (HTTP 404)", project)
	}
	fields, hasJSON, err := parseJSONFields(p, labelJSONFieldSet)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	if p.has("jq") && !hasJSON {
		return errorResult("cannot use `--jq` without specifying `--json`")
	}
	search := strings.ToLower(p.str("search"))
	labels := c.projectLabels(project)
	filtered := labels[:0]
	for _, info := range labels {
		if search != "" && !strings.Contains(strings.ToLower(info.name), search) && !strings.Contains(strings.ToLower(info.description), search) {
			continue
		}
		filtered = append(filtered, info)
	}
	slices.SortStableFunc(filtered, func(a, b ghLabel) int {
		var cmp int
		if sortKey == "name" {
			cmp = strings.Compare(strings.ToLower(a.name), strings.ToLower(b.name))
			if cmp == 0 {
				cmp = strings.Compare(a.name, b.name)
			}
		} else {
			cmp = a.createdAt.Compare(b.createdAt)
			if cmp == 0 {
				cmp = strings.Compare(strings.ToLower(a.name), strings.ToLower(b.name))
			}
		}
		if order == "desc" {
			cmp = -cmp
		}
		return cmp
	})
	if len(filtered) > limit {
		filtered = filtered[:limit]
	}
	if hasJSON {
		items := make([]any, 0, len(filtered))
		for _, info := range filtered {
			items = append(items, selectFields(labelFullJSON(project, info), fields))
		}
		return formatJSONOutput(items, p.str("jq"))
	}
	var b strings.Builder
	for _, info := range filtered {
		fmt.Fprintf(&b, "%s\t%s\t%s\n", info.name, info.description, info.color)
	}
	return successResult(b.String())
}

func validLabelColor(color string) bool {
	if len(color) != 6 {
		return false
	}
	for _, ch := range color {
		switch {
		case ch >= '0' && ch <= '9':
		case ch >= 'a' && ch <= 'f':
		case ch >= 'A' && ch <= 'F':
		default:
			return false
		}
	}
	return true
}

func (c *Control) labelCreate(req ghControlRequest, args []string) ghRunResult {
	defs := newFlagDefs(
		flagSpec{name: "color", kind: flagString, aliases: []string{"-c"}},
		flagSpec{name: "description", kind: flagString, aliases: []string{"-d"}},
		flagSpec{name: "force", kind: flagBool, aliases: []string{"-f"}},
		flagSpec{name: "repo", kind: flagString, aliases: []string{"-R"}},
	)
	p, bad := parseFlagsOrResult(args, defs)
	if bad != nil {
		return *bad
	}
	if len(p.positional) != 1 || strings.TrimSpace(p.positional[0]) == "" {
		return errorResult("a label name is required")
	}
	name := p.positional[0]
	if p.has("color") && !validLabelColor(p.str("color")) {
		return errorResult("invalid label color %q: must be a 6 character hex value", p.str("color"))
	}
	project, err := c.projectFor(req, p)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	if !c.repoExists(project) {
		return errorResult("repository %q not found (HTTP 404)", project)
	}
	projectKey := strings.ToLower(project)
	if c.labels[projectKey] == nil {
		c.labels[projectKey] = map[string]ghLabel{}
	}
	registry := c.labels[projectKey]
	key := strings.ToLower(name)
	existing, exists := registry[key]
	if !exists {
		for _, label := range c.projectLabels(project) {
			if strings.ToLower(label.name) == key {
				existing = label
				exists = true
				break
			}
		}
	}
	if exists && !p.bool("force") {
		return errorResult("label %q already exists", name)
	}
	now := c.now()
	if exists {
		if p.has("color") {
			existing.color = p.str("color")
		}
		if p.has("description") {
			existing.description = p.str("description")
		}
		existing.updatedAt = now
		registry[key] = existing
		return successResult("")
	}
	color := "ededed"
	if p.has("color") {
		color = p.str("color")
	}
	registry[key] = ghLabel{
		name:        name,
		description: p.str("description"),
		color:       color,
		createdAt:   now,
		updatedAt:   now,
	}
	return successResult("")
}

func (c *Control) executePR(req ghControlRequest, args []string) ghRunResult {
	if len(args) == 0 {
		return unsupportedResult("command %q is not supported", "pr")
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "list":
		return c.prList(req, rest)
	case "view":
		return c.prView(req, rest)
	case "close":
		return c.prClose(req, rest)
	default:
		return unsupportedResult("command %q is not supported", "pr "+sub)
	}
}

var prJSONFieldSet = fieldSet(prJSONFields)

func headBranch(head string) string {
	if _, branch, ok := strings.Cut(head, ":"); ok && branch != "" {
		return branch
	}
	return head
}

func headOwner(head string) string {
	if owner, _, ok := strings.Cut(head, ":"); ok {
		return owner
	}
	return ""
}

func prBranchMatches(head, want string) bool {
	if want == "" {
		return true
	}
	return head == want || headBranch(head) == want
}

func prMatchesState(state, want string) bool {
	if want == "all" {
		return true
	}
	return strings.EqualFold(state, want)
}

func (c *Control) findPR(project string, ref, currentBranch string) (fakegithub.PullRequest, bool) {
	pulls := c.gh.PullRequests(project)
	if ref != "" {
		if number, err := parsePullNumber(ref); err == nil {
			for _, pr := range pulls {
				if pr.Number == number {
					return pr, true
				}
			}
			return fakegithub.PullRequest{}, false
		}
		for _, pr := range pulls {
			if prBranchMatches(pr.Head, ref) {
				return pr, true
			}
		}
		return fakegithub.PullRequest{}, false
	}
	if currentBranch == "" {
		return fakegithub.PullRequest{}, false
	}
	for _, pr := range pulls {
		if prBranchMatches(pr.Head, currentBranch) {
			return pr, true
		}
	}
	return fakegithub.PullRequest{}, false
}

func (c *Control) prFullJSON(project string, pr fakegithub.PullRequest) map[string]any {
	owner, repoName := splitProject(project)
	headOwnerName := headOwner(pr.Head)
	if headOwnerName == "" {
		headOwnerName = owner
	}
	comments := make([]any, 0)
	for _, comment := range c.gh.PullRequestComments(project, pr.Number) {
		comments = append(comments, map[string]any{
			"author":    map[string]any{"login": comment.Author},
			"body":      comment.Body,
			"createdAt": formatGHTime(comment.CreatedAt),
			"id":        strconv.FormatInt(comment.ID, 10),
			"updatedAt": formatGHTime(comment.CreatedAt),
			"url":       fmt.Sprintf("https://github.com/%s/pull/%d#issuecomment-%d", project, pr.Number, comment.ID),
		})
	}
	full := make(map[string]any, len(prJSONFields))
	for _, field := range prJSONFields {
		full[field] = nil
	}
	defaults := map[string]any{
		"additions":               0,
		"assignees":               []any{},
		"author":                  map[string]any{"login": ""},
		"baseRefName":             "",
		"baseRefOid":              "",
		"body":                    "",
		"changedFiles":            0,
		"closed":                  !strings.EqualFold(pr.State, "open"),
		"closedAt":                nil,
		"closingIssuesReferences": []any{},
		"comments":                comments,
		"commits":                 []any{},
		"createdAt":               formatGHTime(pr.CreatedAt),
		"deletions":               0,
		"files":                   []any{},
		"fullDatabaseId":          nil,
		"headRefName":             headBranch(pr.Head),
		"headRefOid":              pr.HeadSHA,
		"headRepository":          map[string]any{"name": repoName, "nameWithOwner": headOwnerName + "/" + repoName},
		"headRepositoryOwner":     map[string]any{"login": headOwnerName},
		"id":                      "PR_" + strconv.Itoa(pr.Number),
		"isCrossRepository":       !strings.EqualFold(headOwnerName, owner),
		"isDraft":                 false,
		"labels":                  []any{},
		"latestReviews":           []any{},
		"maintainerCanModify":     false,
		"mergeCommit":             nil,
		"mergeStateStatus":        "UNKNOWN",
		"mergeable":               "UNKNOWN",
		"mergedAt":                nil,
		"mergedBy":                nil,
		"milestone":               nil,
		"number":                  pr.Number,
		"potentialMergeCommit":    nil,
		"projectCards":            []any{},
		"projectItems":            []any{},
		"reactionGroups":          []any{},
		"reviewDecision":          "",
		"reviewRequests":          []any{},
		"reviews":                 []any{},
		"state":                   strings.ToUpper(pr.State),
		"statusCheckRollup":       []any{},
		"title":                   pr.Title,
		"updatedAt":               formatGHTime(pr.UpdatedAt),
		"url":                     fmt.Sprintf("https://github.com/%s/pull/%d", project, pr.Number),
		"autoMergeRequest":        nil,
	}
	for key, value := range defaults {
		full[key] = value
	}
	return full
}

func (c *Control) prList(req ghControlRequest, args []string) ghRunResult {
	defs := newFlagDefs(
		flagSpec{name: "state", kind: flagString, aliases: []string{"-s"}},
		flagSpec{name: "head", kind: flagString, aliases: []string{"-H"}},
		flagSpec{name: "limit", kind: flagString, aliases: []string{"-L"}},
		flagSpec{name: "jq", kind: flagString, aliases: []string{"-q"}},
		flagSpec{name: "json", kind: flagString},
		flagSpec{name: "repo", kind: flagString, aliases: []string{"-R"}},
	)
	p, bad := parseFlagsOrResult(args, defs)
	if bad != nil {
		return *bad
	}
	if len(p.positional) > 0 {
		return errorResult("unexpected argument %q", p.positional[0])
	}
	state := "open"
	if p.has("state") {
		state = strings.ToLower(p.str("state"))
	}
	if state != "open" && state != "closed" && state != "merged" && state != "all" {
		return errorResult("invalid state %q: must be one of {open|closed|merged|all}", p.str("state"))
	}
	limit, err := parsePositiveInt(p.str("limit"), 30)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	project, err := c.projectFor(req, p)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	if !c.repoExists(project) {
		return errorResult("repository %q not found (HTTP 404)", project)
	}
	fields, hasJSON, err := parseJSONFields(p, prJSONFieldSet)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	if p.has("jq") && !hasJSON {
		return errorResult("cannot use `--jq` without specifying `--json`")
	}
	head := p.str("head")
	pulls := c.gh.PullRequests(project)
	filtered := make([]fakegithub.PullRequest, 0, len(pulls))
	for _, pr := range pulls {
		if !prMatchesState(pr.State, state) {
			continue
		}
		if head != "" && !prBranchMatches(pr.Head, head) {
			continue
		}
		filtered = append(filtered, pr)
	}
	slices.SortStableFunc(filtered, func(a, b fakegithub.PullRequest) int {
		if cmp := b.CreatedAt.Compare(a.CreatedAt); cmp != 0 {
			return cmp
		}
		return b.Number - a.Number
	})
	if len(filtered) > limit {
		filtered = filtered[:limit]
	}
	if hasJSON {
		items := make([]any, 0, len(filtered))
		for _, pr := range filtered {
			items = append(items, selectFields(c.prFullJSON(project, pr), fields))
		}
		return formatJSONOutput(items, p.str("jq"))
	}
	var b strings.Builder
	for _, pr := range filtered {
		fmt.Fprintf(&b, "#%d\t%s\t%s\t%s\n", pr.Number, pr.Title, strings.ToUpper(pr.State), headBranch(pr.Head))
	}
	return successResult(b.String())
}

func (c *Control) prView(req ghControlRequest, args []string) ghRunResult {
	defs := newFlagDefs(
		flagSpec{name: "comments", kind: flagBool, aliases: []string{"-c"}},
		flagSpec{name: "jq", kind: flagString, aliases: []string{"-q"}},
		flagSpec{name: "json", kind: flagString},
		flagSpec{name: "repo", kind: flagString, aliases: []string{"-R"}},
	)
	p, bad := parseFlagsOrResult(args, defs)
	if bad != nil {
		return *bad
	}
	if len(p.positional) > 1 {
		return errorResult("expected at most one pull request reference")
	}
	project, err := c.projectFor(req, p)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	if !c.repoExists(project) {
		return errorResult("repository %q not found (HTTP 404)", project)
	}
	fields, hasJSON, err := parseJSONFields(p, prJSONFieldSet)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	if p.has("jq") && !hasJSON {
		return errorResult("cannot use `--jq` without specifying `--json`")
	}
	ref := ""
	if len(p.positional) == 1 {
		ref = p.positional[0]
	}
	pr, found := c.findPR(project, ref, req.Branch)
	if !found {
		return errorResult("pull request not found in %s", project)
	}
	if hasJSON {
		return formatJSONOutput(selectFields(c.prFullJSON(project, pr), fields), p.str("jq"))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "title:\t%s\nstate:\t%s\nnumber:\t%d\nhead:\t%s\n--\n\n", pr.Title, strings.ToUpper(pr.State), pr.Number, headBranch(pr.Head))
	if p.bool("comments") {
		for _, comment := range c.gh.PullRequestComments(project, pr.Number) {
			fmt.Fprintf(&b, "%s:\t%s\n\n", comment.Author, comment.Body)
		}
	}
	return successResult(b.String())
}

func (c *Control) prClose(req ghControlRequest, args []string) ghRunResult {
	defs := newFlagDefs(
		flagSpec{name: "comment", kind: flagString, aliases: []string{"-c"}},
		flagSpec{name: "repo", kind: flagString, aliases: []string{"-R"}},
	)
	p, bad := parseFlagsOrResult(args, defs)
	if bad != nil {
		return *bad
	}
	if len(p.positional) != 1 {
		return errorResult("expected one pull request reference")
	}
	project, err := c.projectFor(req, p)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	if !c.repoExists(project) {
		return errorResult("repository %q not found (HTTP 404)", project)
	}
	pr, found := c.findPR(project, p.positional[0], req.Branch)
	if !found {
		return errorResult("pull request %q not found in %s", p.positional[0], project)
	}
	pr.State = "closed"
	pr.UpdatedAt = time.Time{}
	c.gh.SetPullRequest(project, pr)
	if p.has("comment") && p.str("comment") != "" {
		if err := c.gh.Comment(project, pr.Number, c.author(req), p.str("comment")); err != nil {
			return errorResult("%s", err.Error())
		}
	}
	return successResult("")
}

func (c *Control) executeRepo(req ghControlRequest, args []string) ghRunResult {
	if len(args) == 0 || args[0] != "view" {
		if len(args) == 0 {
			return unsupportedResult("command %q is not supported", "repo")
		}
		return unsupportedResult("command %q is not supported", "repo "+args[0])
	}
	return c.repoView(req, args[1:])
}

var repoJSONFieldSet = fieldSet(repoJSONFields)

func repoFullJSON(project string, meta okRepoMeta) map[string]any {
	owner, name := splitProject(project)
	branch := meta.defaultBranch
	if branch == "" {
		branch = "main"
	}
	visibility := "PUBLIC"
	if meta.private {
		visibility = "PRIVATE"
	}
	full := make(map[string]any, len(repoJSONFields))
	for _, field := range repoJSONFields {
		full[field] = nil
	}
	values := map[string]any{
		"archivedAt":                    nil,
		"assignableUsers":               []any{},
		"codeOfConduct":                 nil,
		"contactLinks":                  []any{},
		"createdAt":                     nil,
		"defaultBranchRef":              map[string]any{"name": branch},
		"deleteBranchOnMerge":           false,
		"description":                   "",
		"diskUsage":                     0,
		"forkCount":                     0,
		"fundingLinks":                  []any{},
		"hasDiscussionsEnabled":         false,
		"hasIssuesEnabled":              true,
		"hasProjectsEnabled":            true,
		"hasWikiEnabled":                true,
		"homepageUrl":                   "",
		"id":                            strconv.FormatInt(meta.id, 10),
		"isArchived":                    false,
		"isBlankIssuesEnabled":          false,
		"isEmpty":                       false,
		"isFork":                        false,
		"isInOrganization":              false,
		"isMirror":                      false,
		"isPrivate":                     meta.private,
		"isSecurityPolicyEnabled":       false,
		"isTemplate":                    false,
		"isUserConfigurationRepository": false,
		"issueTemplates":                []any{},
		"issues":                        map[string]any{"totalCount": 0},
		"labels":                        map[string]any{"totalCount": 0},
		"languages":                     []any{},
		"latestRelease":                 nil,
		"licenseInfo":                   nil,
		"mentionableUsers":              []any{},
		"mergeCommitAllowed":            true,
		"milestones":                    []any{},
		"mirrorUrl":                     nil,
		"name":                          name,
		"nameWithOwner":                 project,
		"openGraphImageUrl":             "",
		"owner":                         map[string]any{"login": owner},
		"parent":                        nil,
		"primaryLanguage":               nil,
		"projects":                      []any{},
		"projectsV2":                    map[string]any{"totalCount": 0},
		"pullRequestTemplates":          []any{},
		"pullRequests":                  map[string]any{"totalCount": 0},
		"pushedAt":                      nil,
		"rebaseMergeAllowed":            true,
		"repositoryTopics":              []any{},
		"securityPolicyUrl":             nil,
		"squashMergeAllowed":            true,
		"sshUrl":                        "git@github.com:" + project + ".git",
		"stargazerCount":                0,
		"templateRepository":            nil,
		"updatedAt":                     nil,
		"url":                           "https://github.com/" + project,
		"usesCustomOpenGraphImage":      false,
		"viewerCanAdminister":           true,
		"viewerDefaultCommitEmail":      "",
		"viewerDefaultMergeMethod":      "MERGE",
		"viewerHasStarred":              false,
		"viewerPermission":              "ADMIN",
		"viewerPossibleCommitEmails":    []any{},
		"viewerSubscription":            "SUBSCRIBED",
		"visibility":                    visibility,
		"watchers":                      map[string]any{"totalCount": 0},
	}
	for key, value := range values {
		full[key] = value
	}
	return full
}

type okRepoMeta struct {
	id            int64
	defaultBranch string
	private       bool
}

func (c *Control) repoView(req ghControlRequest, args []string) ghRunResult {
	defs := newFlagDefs(
		flagSpec{name: "branch", kind: flagString, aliases: []string{"-b"}},
		flagSpec{name: "jq", kind: flagString, aliases: []string{"-q"}},
		flagSpec{name: "json", kind: flagString},
	)
	p, bad := parseFlagsOrResult(args, defs)
	if bad != nil {
		return *bad
	}
	if len(p.positional) > 1 {
		return errorResult("expected at most one repository")
	}
	project := ""
	if len(p.positional) == 1 {
		var err error
		project, err = normalizeRepo(p.positional[0])
		if err != nil {
			return errorResult("%s", err.Error())
		}
	} else if req.GHRepo != "" {
		var err error
		project, err = normalizeRepo(req.GHRepo)
		if err != nil {
			return errorResult("%s", err.Error())
		}
	} else {
		project = req.Repo
	}
	if project == "" {
		return errorResult("not a git repository (or any of the parent directories): .git")
	}
	fields, hasJSON, err := parseJSONFields(p, repoJSONFieldSet)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	if p.has("jq") && !hasJSON {
		return errorResult("cannot use `--jq` without specifying `--json`")
	}
	repoMeta, ok := c.gh.RepoDetails(project)
	if !ok {
		return errorResult("repository %q not found (HTTP 404)", project)
	}
	if hasJSON {
		full := repoFullJSON(project, okRepoMeta{id: repoMeta.ID, defaultBranch: repoMeta.DefaultBranch, private: repoMeta.Private})
		return formatJSONOutput(selectFields(full, fields), p.str("jq"))
	}
	return successResult(fmt.Sprintf("name:\t%s\ndescription:\t\n--\n", project))
}

func (c *Control) executeAuth(req ghControlRequest, args []string) ghRunResult {
	if len(args) == 0 {
		return unsupportedResult("command %q is not supported", "auth")
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "status":
		return c.authStatus(req, rest)
	case "token":
		return c.authToken(req, rest)
	default:
		return unsupportedResult("command %q is not supported", "auth "+sub)
	}
}

func (c *Control) authStatus(req ghControlRequest, args []string) ghRunResult {
	defs := newFlagDefs(
		flagSpec{name: "hostname", kind: flagString, aliases: []string{"-h"}},
		flagSpec{name: "show-token", kind: flagBool, aliases: []string{"-t"}},
		flagSpec{name: "active", kind: flagBool, aliases: []string{"-a"}},
		flagSpec{name: "no-refresh", kind: flagBool},
		flagSpec{name: "jq", kind: flagString},
		flagSpec{name: "json", kind: flagString},
	)
	p, bad := parseFlagsOrResult(args, defs)
	if bad != nil {
		return *bad
	}
	if len(p.positional) > 0 {
		return errorResult("unexpected argument %q", p.positional[0])
	}
	fields, hasJSON, err := parseJSONFields(p, fieldSet([]string{"hosts"}))
	if err != nil {
		return errorResult("%s", err.Error())
	}
	if p.has("jq") && !hasJSON {
		return errorResult("cannot use `--jq` without specifying `--json`")
	}
	token := req.Token
	host := p.str("hostname")
	if host == "" {
		host = "github.com"
	}
	if token == "" {
		return errorResult("You are not logged into any GitHub hosts. To log in, run: gh auth login")
	}
	if hasJSON {
		entry := map[string]any{
			"host":        host,
			"active":      true,
			"state":       "success",
			"account":     "eval",
			"login":       "eval",
			"tokenSource": "env",
			"scopes":      []any{"repo"},
			"gitProtocol": "https",
		}
		if p.bool("show-token") {
			entry["token"] = token
		}
		full := map[string]any{"hosts": []any{entry}}
		return formatJSONOutput(selectFields(full, fields), p.str("jq"))
	}
	shown := "***"
	if p.bool("show-token") {
		shown = token
	}
	text := fmt.Sprintf("%s\n  Logged in to %s account eval (GH_TOKEN)\n  - Active account: true\n  - Git operations protocol: https\n  - Token: %s\n  - Token scopes: 'repo'\n", host, host, shown)
	return successResult(text)
}

func (c *Control) authToken(req ghControlRequest, args []string) ghRunResult {
	defs := newFlagDefs(
		flagSpec{name: "hostname", kind: flagString, aliases: []string{"-h"}},
		flagSpec{name: "user", kind: flagString, aliases: []string{"-u"}},
		flagSpec{name: "no-refresh", kind: flagBool},
	)
	p, bad := parseFlagsOrResult(args, defs)
	if bad != nil {
		return *bad
	}
	if len(p.positional) > 0 {
		return errorResult("unexpected argument %q", p.positional[0])
	}
	if req.Token == "" {
		return errorResult("no oauth token found for github.com")
	}
	return successResult(req.Token + "\n")
}

func (c *Control) executeAPI(_ ghControlRequest, _ []string) ghRunResult {
	return unsupportedResult("command %q is not supported", "api")
}
