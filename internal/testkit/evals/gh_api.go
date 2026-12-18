package evals

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

type apiReply struct {
	status      int
	body        any
	noBody      bool
	unsupported *ghRunResult
}

func apiError(status int, message string) apiReply {
	return apiReply{status: status, body: map[string]any{"message": message}}
}

func apiValidation(message string) apiReply {
	return apiError(422, message)
}

func apiUnsupported(format string, args ...any) apiReply {
	res := unsupportedResult(format, args...)
	return apiReply{unsupported: &res}
}

func apiUnsupportedEndpoint(endpoint string) apiReply {
	return apiUnsupported("API endpoint %q is not supported by the fake gh", endpoint)
}

func apiUnsupportedMethod(method, endpoint string) apiReply {
	return apiUnsupported("HTTP method %q is not supported for API endpoint %q by the fake gh", method, endpoint)
}

func repositoryAPIPath(project string, segments ...string) string {
	parts := make([]string, 0, len(segments)+2)
	parts = append(parts, "repos", project)
	parts = append(parts, segments...)
	return strings.Join(parts, "/")
}

func issueAPIPath(project string, number int, segments ...string) string {
	parts := make([]string, 0, len(segments)+4)
	parts = append(parts, "repos", project, "issues", strconv.Itoa(number))
	parts = append(parts, segments...)
	return strings.Join(parts, "/")
}

func apiPathWithTail(base string, tail []string) string {
	if len(tail) == 0 {
		return base
	}
	return base + "/" + strings.Join(tail, "/")
}

func apiNotFound() apiReply {
	return apiError(404, "Not Found")
}

func (c *Control) executeAPI(req ghControlRequest, args []string) ghRunResult {
	defs := newFlagDefs(
		flagSpec{name: "method", kind: flagString, aliases: []string{"-X"}},
		flagSpec{name: "raw-field", kind: flagMulti, aliases: []string{"-f"}},
		flagSpec{name: "field", kind: flagMulti, aliases: []string{"-F"}},
		flagSpec{name: "input", kind: flagString},
		flagSpec{name: "jq", kind: flagString, aliases: []string{"-q"}},
		flagSpec{name: "silent", kind: flagBool},
	)
	p, bad := parseFlagsOrResult(args, defs)
	if bad != nil {
		return *bad
	}
	if len(p.positional) != 1 {
		return errorResult("expected one API endpoint")
	}
	endpoint := p.positional[0]
	lowerEndpoint := strings.ToLower(strings.TrimSpace(endpoint))
	if lowerEndpoint == "graphql" || strings.HasPrefix(lowerEndpoint, "graphql?") || strings.HasPrefix(lowerEndpoint, "graphql/") {
		return unsupportedResult("GraphQL is not supported by the fake gh")
	}

	defaultProject := ""
	if req.GHRepo != "" {
		project, err := normalizeRepo(req.GHRepo)
		if err != nil {
			return errorResult("%s", err.Error())
		}
		defaultProject = project
	} else if req.Repo != "" {
		defaultProject = req.Repo
	}
	expanded, err := substitutePlaceholders(endpoint, defaultProject, req.Branch)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	rawFields := p.multis["raw-field"]
	typedFields := p.multis["field"]
	fields, err := parseAPIFields(req, rawFields, typedFields, defaultProject, req.Branch)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	method := strings.ToUpper(strings.TrimSpace(p.str("method")))
	if !p.has("method") {
		if len(rawFields) > 0 || len(typedFields) > 0 || p.has("input") {
			method = http.MethodPost
		} else {
			method = http.MethodGet
		}
	}
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete:
	default:
		return unsupportedResult("HTTP method %q is not supported by the fake gh", method)
	}

	endpointPath, rawQuery, err := splitEndpoint(expanded)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return errorResult("invalid endpoint query: %v", err)
	}
	var payload any
	if p.has("input") {
		data, readErr := readLocalFile(req.Cwd, p.str("input"), req.Stdin)
		if readErr != nil {
			return errorResult("%s", readErr.Error())
		}
		if unmarshalErr := json.Unmarshal([]byte(data), &payload); unmarshalErr != nil {
			return errorResult("invalid JSON input: %v", unmarshalErr)
		}
		mergeQueryFields(query, fields)
	} else if len(fields) > 0 {
		if method == http.MethodGet {
			mergeQueryFields(query, fields)
		} else {
			payload = fields
		}
	}

	segments, err := splitEndpointPath(endpointPath)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	if len(segments) == 0 {
		return unsupportedResult("empty API endpoint")
	}
	if strings.EqualFold(segments[0], "graphql") {
		return unsupportedResult("GraphQL is not supported by the fake gh")
	}
	if segments[0] != "repos" || len(segments) < 3 {
		return unsupportedResult("API endpoint %q is not supported by the fake gh", endpoint)
	}
	project := segments[1] + "/" + segments[2]
	if !c.repoExists(project) {
		return apiOutput(apiNotFound(), p.str("jq"), p.bool("silent"))
	}
	rest := segments[3:]
	reply, unsupported := c.dispatchAPI(req, project, method, rest, payload, query)
	if unsupported != nil {
		return *unsupported
	}
	if reply.unsupported != nil {
		return *reply.unsupported
	}
	return apiOutput(reply, p.str("jq"), p.bool("silent"))
}

func substitutePlaceholders(value, project, branch string) (string, error) {
	if strings.Contains(value, "{owner}") || strings.Contains(value, "{repo}") {
		if project == "" {
			return "", errors.New("not a git repository (or any of the parent directories): .git")
		}
		owner, name := splitProject(project)
		value = strings.ReplaceAll(value, "{owner}", owner)
		value = strings.ReplaceAll(value, "{repo}", name)
	}
	if strings.Contains(value, "{branch}") {
		if branch == "" {
			return "", errors.New("current branch not found")
		}
		value = strings.ReplaceAll(value, "{branch}", branch)
	}
	return value, nil
}

func splitEndpoint(endpoint string) (string, string, error) {
	path, rawQuery, ok := strings.Cut(endpoint, "?")
	if !ok {
		return path, "", nil
	}
	return path, rawQuery, nil
}

func splitEndpointPath(path string) ([]string, error) {
	path = strings.Trim(path, "/")
	if path == "" {
		return nil, nil
	}
	parts := strings.Split(path, "/")
	segments := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		decoded, err := url.PathUnescape(part)
		if err != nil {
			return nil, fmt.Errorf("invalid endpoint path segment %q: %w", part, err)
		}
		segments = append(segments, decoded)
	}
	return segments, nil
}

func apiOutput(reply apiReply, jqExpr string, silent bool) ghRunResult {
	if reply.status >= 400 {
		message := http.StatusText(reply.status)
		if body, ok := reply.body.(map[string]any); ok {
			if s, ok := body["message"].(string); ok && s != "" {
				message = s
			}
		}
		return errorResult("%s (HTTP %d)", message, reply.status)
	}
	if reply.noBody || reply.body == nil {
		return successResult("")
	}
	if jqExpr != "" {
		raw, err := applyJQ(reply.body, jqExpr)
		if err != nil {
			return errorResult("%s", err.Error())
		}
		return successResult(string(raw))
	}
	if silent {
		return successResult("")
	}
	raw, err := json.MarshalIndent(reply.body, "", "  ")
	if err != nil {
		return errorResult("encode JSON: %v", err)
	}
	return successResult(string(raw) + "\n")
}

func parseAPIFields(req ghControlRequest, rawFields, typedFields []string, project, branch string) (map[string]any, error) {
	root := map[string]any{}
	for _, raw := range rawFields {
		key, value, ok := strings.Cut(raw, "=")
		if !ok {
			base, segments, err := parseFieldKey(raw)
			if err != nil {
				return nil, err
			}
			if len(segments) == 1 && segments[0] == "" {
				root[base] = []any{}
				continue
			}
			return nil, fmt.Errorf("invalid field %q: expected key=value", raw)
		}
		base, segments, err := parseFieldKey(key)
		if err != nil {
			return nil, err
		}
		setFieldValue(root, base, segments, value)
	}
	for _, raw := range typedFields {
		key, value, ok := strings.Cut(raw, "=")
		if !ok {
			base, segments, err := parseFieldKey(raw)
			if err != nil {
				return nil, err
			}
			if len(segments) == 1 && segments[0] == "" {
				root[base] = []any{}
				continue
			}
			return nil, fmt.Errorf("invalid field %q: expected key=value", raw)
		}
		base, segments, err := parseFieldKey(key)
		if err != nil {
			return nil, err
		}
		var parsed any
		if strings.HasPrefix(value, "@") {
			content, err := readLocalFile(req.Cwd, strings.TrimPrefix(value, "@"), req.Stdin)
			if err != nil {
				return nil, err
			}
			parsed = content
		} else {
			expanded, err := substitutePlaceholders(value, project, branch)
			if err != nil {
				return nil, err
			}
			parsed = convertTypedField(expanded)
		}
		setFieldValue(root, base, segments, parsed)
	}
	return root, nil
}

func convertTypedField(value string) any {
	switch value {
	case "true":
		return true
	case "false":
		return false
	case "null":
		return nil
	}
	if regexp.MustCompile(`^-?[0-9]+$`).MatchString(value) {
		if n, err := strconv.ParseInt(value, 10, 64); err == nil {
			return n
		}
	}
	return value
}

func parseFieldKey(key string) (string, []string, error) {
	if key == "" {
		return "", nil, errors.New("empty field name")
	}
	open := strings.IndexByte(key, '[')
	if open < 0 {
		return key, nil, nil
	}
	base := key[:open]
	if base == "" {
		return "", nil, fmt.Errorf("invalid field name %q", key)
	}
	rest := key[open:]
	var segments []string
	for rest != "" {
		if rest[0] != '[' {
			return "", nil, fmt.Errorf("invalid field name %q", key)
		}
		end := strings.IndexByte(rest, ']')
		if end < 0 {
			return "", nil, fmt.Errorf("invalid field name %q", key)
		}
		segments = append(segments, rest[1:end])
		rest = rest[end+1:]
	}
	return base, segments, nil
}

func setFieldValue(root map[string]any, base string, segments []string, value any) {
	if len(segments) == 0 {
		root[base] = value
		return
	}
	if segments[0] == "" {
		arr, _ := root[base].([]any)
		if len(segments) == 1 {
			root[base] = append(arr, value)
			return
		}
		var elem map[string]any
		if len(arr) > 0 {
			if existing, ok := arr[len(arr)-1].(map[string]any); ok {
				elem = existing
			}
		}
		if elem == nil {
			elem = map[string]any{}
			arr = append(arr, elem)
			root[base] = arr
		}
		setFieldValue(elem, segments[1], segments[2:], value)
		return
	}
	sub, _ := root[base].(map[string]any)
	if sub == nil {
		sub = map[string]any{}
		root[base] = sub
	}
	setFieldValue(sub, segments[0], segments[1:], value)
}

func mergeQueryFields(query url.Values, fields map[string]any) {
	for key, value := range fields {
		switch v := value.(type) {
		case string:
			query.Set(key, v)
		case []any:
			parts := make([]string, 0, len(v))
			for _, item := range v {
				if s, ok := item.(string); ok {
					parts = append(parts, s)
				}
			}
			query.Set(key, strings.Join(parts, ","))
		case nil:
		default:
			query.Set(key, fmt.Sprint(v))
		}
	}
}

func (c *Control) dispatchAPI(req ghControlRequest, project, method string, rest []string, payload any, query url.Values) (apiReply, *ghRunResult) {
	if len(rest) == 0 {
		res := unsupportedResult("API endpoint %q is not supported by the fake gh", "repos/"+project)
		return apiReply{}, &res
	}
	switch rest[0] {
	case "issues":
		return c.dispatchAPIIssues(req, project, method, rest[1:], payload, query)
	case "labels":
		return c.dispatchAPIRepoLabels(req, project, method, rest[1:], payload)
	default:
		res := unsupportedResult("API endpoint %q is not supported by the fake gh", "repos/"+project+"/"+strings.Join(rest, "/"))
		return apiReply{}, &res
	}
}

func (c *Control) dispatchAPIIssues(req ghControlRequest, project, method string, rest []string, payload any, query url.Values) (apiReply, *ghRunResult) {
	if len(rest) == 0 {
		switch method {
		case http.MethodGet:
			return c.apiListIssues(project, query), nil
		case http.MethodPost:
			return c.apiCreateIssue(project, payload), nil
		default:
			return apiUnsupportedMethod(method, repositoryAPIPath(project, "issues")), nil
		}
	}
	if rest[0] == "comments" && len(rest) == 2 && method == http.MethodGet {
		id, err := strconv.ParseInt(rest[1], 10, 64)
		if err != nil {
			return apiNotFound(), nil
		}
		for _, detail := range c.gh.IssueDetails(project) {
			for _, comment := range detail.Comments {
				if comment.ID == id {
					return apiReply{status: 200, body: restCommentObject(project, detail.Number, comment)}, nil
				}
			}
		}
		return apiNotFound(), nil
	}
	number, err := strconv.Atoi(rest[0])
	if err != nil || number < 1 {
		res := unsupportedResult("API endpoint %q is not supported by the fake gh", "repos/"+project+"/issues/"+strings.Join(rest, "/"))
		return apiReply{}, &res
	}
	tail := rest[1:]
	if len(tail) == 0 {
		switch method {
		case http.MethodGet:
			detail, ok := c.issueDetail(project, number)
			if !ok {
				return apiNotFound(), nil
			}
			return apiReply{status: 200, body: c.restIssueObject(project, detail)}, nil
		case http.MethodPatch:
			return c.apiPatchIssue(project, number, payload), nil
		default:
			return apiUnsupportedMethod(method, issueAPIPath(project, number)), nil
		}
	}
	switch tail[0] {
	case "labels":
		return c.apiIssueLabels(project, number, method, tail[1:], payload), nil
	case "comments":
		return c.apiIssueComments(req, project, number, method, tail[1:], payload), nil
	case "sub_issues":
		return c.apiSubIssues(project, number, method, tail[1:], payload), nil
	case "sub_issue":
		if len(tail) == 1 && method == http.MethodDelete {
			return c.apiRemoveSubIssueWithID(project, number, payload), nil
		}
		endpoint := apiPathWithTail(issueAPIPath(project, number, "sub_issue"), tail[1:])
		if len(tail) != 1 {
			return apiUnsupportedEndpoint(endpoint), nil
		}
		return apiUnsupportedMethod(method, endpoint), nil
	case "parent":
		if len(tail) == 1 && method == http.MethodGet {
			detail, ok := c.issueDetail(project, number)
			if !ok {
				return apiNotFound(), nil
			}
			if detail.Parent == 0 {
				return apiNotFound(), nil
			}
			parent, ok := c.issueDetail(project, detail.Parent)
			if !ok {
				return apiNotFound(), nil
			}
			return apiReply{status: 200, body: c.restIssueObject(project, parent)}, nil
		}
		endpoint := apiPathWithTail(issueAPIPath(project, number, "parent"), tail[1:])
		if len(tail) != 1 {
			return apiUnsupportedEndpoint(endpoint), nil
		}
		return apiUnsupportedMethod(method, endpoint), nil
	case "dependencies":
		switch method {
		case http.MethodGet:
			return apiReply{status: 200, body: []any{}}, nil
		case http.MethodPost, http.MethodPatch, http.MethodPut:
			return apiReply{status: 201, body: map[string]any{}}, nil
		case http.MethodDelete:
			return apiReply{status: 204, noBody: true}, nil
		default:
			return apiUnsupportedMethod(method, apiPathWithTail(issueAPIPath(project, number, "dependencies"), tail[1:])), nil
		}
	default:
		res := unsupportedResult("API endpoint %q is not supported by the fake gh", "repos/"+project+"/issues/"+strconv.Itoa(number)+"/"+strings.Join(tail, "/"))
		return apiReply{}, &res
	}
}

func (c *Control) issueDetail(project string, number int) (fakegithub.IssueDetail, bool) {
	for _, detail := range c.gh.IssueDetails(project) {
		if detail.Number == number {
			return detail, true
		}
	}
	return fakegithub.IssueDetail{}, false
}

func (c *Control) apiListIssues(project string, query url.Values) apiReply {
	state := strings.ToLower(query.Get("state"))
	if state == "" {
		state = "open"
	}
	if state != "open" && state != "closed" && state != "all" {
		return apiValidation("invalid state")
	}
	filterLabels := splitList([]string{query.Get("labels")})
	details := c.gh.IssueDetails(project)
	filtered := make([]fakegithub.IssueDetail, 0, len(details))
	for _, detail := range details {
		if state != "all" && detail.State != state {
			continue
		}
		ok := true
		for _, label := range filterLabels {
			if !containsFold(detail.Labels, label) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		filtered = append(filtered, detail)
	}
	slices.SortStableFunc(filtered, func(a, b fakegithub.IssueDetail) int {
		if cmp := b.CreatedAt.Compare(a.CreatedAt); cmp != 0 {
			return cmp
		}
		return b.Number - a.Number
	})
	items := make([]any, 0, len(filtered))
	for _, detail := range filtered {
		items = append(items, c.restIssueObject(project, detail))
	}
	return apiReply{status: 200, body: items}
}

func payloadObject(payload any) (map[string]any, bool) {
	if payload == nil {
		return map[string]any{}, true
	}
	obj, ok := payload.(map[string]any)
	return obj, ok
}

func stringValue(obj map[string]any, key string) (string, bool) {
	value, ok := obj[key]
	if !ok {
		return "", false
	}
	s, ok := value.(string)
	return s, ok
}

func typeFieldValue(value any) (string, bool) {
	switch v := value.(type) {
	case nil:
		return "", true
	case string:
		return v, true
	case map[string]any:
		if name, ok := v["name"].(string); ok {
			return name, true
		}
	}
	return "", false
}

func stringListValue(value any) ([]string, error) {
	switch v := value.(type) {
	case nil:
		return nil, nil
	case string:
		return splitList([]string{v}), nil
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			switch element := item.(type) {
			case string:
				if element != "" {
					out = append(out, element)
				}
			case map[string]any:
				if login, ok := element["login"].(string); ok && login != "" {
					out = append(out, login)
				} else {
					return nil, errors.New("invalid list element")
				}
			default:
				return nil, errors.New("invalid list element")
			}
		}
		return out, nil
	case []string:
		return slices.Clone(v), nil
	default:
		return nil, errors.New("invalid list value")
	}
}

func normalizeStateReason(raw string) (string, bool) {
	raw = strings.ToLower(strings.TrimSpace(raw))
	raw = strings.ReplaceAll(raw, " ", "_")
	raw = strings.ReplaceAll(raw, "-", "_")
	switch raw {
	case "", "completed", "not_planned", "duplicate", "reopened":
		return raw, true
	default:
		return "", false
	}
}

func (c *Control) apiCreateIssue(project string, payload any) apiReply {
	obj, ok := payloadObject(payload)
	if !ok {
		return apiValidation("request body must be a JSON object")
	}
	_, hasTitle := obj["title"]
	title, titleIsString := stringValue(obj, "title")
	if hasTitle && !titleIsString {
		return apiValidation("invalid title")
	}
	if strings.TrimSpace(title) == "" {
		return apiValidation("title is required")
	}
	body := ""
	if value, present := obj["body"]; present {
		text, ok := value.(string)
		if !ok {
			return apiValidation("invalid body")
		}
		body = text
	}
	issueType := ""
	if value, present := obj["type"]; present {
		parsed, ok := typeFieldValue(value)
		if !ok {
			return apiValidation("invalid type")
		}
		issueType = parsed
	}
	labels, err := stringListValue(obj["labels"])
	if err != nil {
		return apiValidation("invalid labels")
	}
	assignees, err := stringListValue(obj["assignees"])
	if err != nil {
		return apiValidation("invalid assignees")
	}
	detail := fakegithub.IssueDetail{
		Issue:     fakegithub.Issue{Title: title, Labels: labels},
		Body:      body,
		Type:      issueType,
		Assignees: assignees,
	}
	created := c.gh.CreateIssue(project, detail)
	return apiReply{status: 201, body: c.restIssueObject(project, created)}
}

func (c *Control) apiPatchIssue(project string, number int, payload any) apiReply {
	if _, ok := c.issueDetail(project, number); !ok {
		return apiNotFound()
	}
	obj, ok := payloadObject(payload)
	if !ok {
		return apiValidation("request body must be a JSON object")
	}
	var title, body, state, reason, typ string
	var labels, assignees []string
	hasTitle, hasBody, hasState, hasReason, hasType, hasLabels, hasAssignees := false, false, false, false, false, false, false
	if value, present := obj["title"]; present {
		if text, isString := value.(string); isString {
			title, hasTitle = text, true
		} else {
			return apiValidation("invalid title")
		}
	}
	if value, present := obj["body"]; present {
		if text, isString := value.(string); isString {
			body, hasBody = text, true
		} else {
			return apiValidation("invalid body")
		}
	}
	if value, present := obj["state"]; present {
		text, isString := value.(string)
		if !isString || (text != "open" && text != "closed") {
			return apiValidation("invalid state")
		}
		state, hasState = text, true
	}
	if value, present := obj["state_reason"]; present {
		switch v := value.(type) {
		case nil:
			reason, hasReason = "", true
		case string:
			normalized, valid := normalizeStateReason(v)
			if !valid {
				return apiValidation("invalid state_reason")
			}
			reason, hasReason = normalized, true
		default:
			return apiValidation("invalid state_reason")
		}
	}
	if value, present := obj["type"]; present {
		parsed, valid := typeFieldValue(value)
		if !valid {
			return apiValidation("invalid type")
		}
		typ, hasType = parsed, true
	}
	if value, present := obj["labels"]; present {
		list, err := stringListValue(value)
		if err != nil {
			return apiValidation("invalid labels")
		}
		labels, hasLabels = list, true
	}
	if value, present := obj["assignees"]; present {
		list, err := stringListValue(value)
		if err != nil {
			return apiValidation("invalid assignees")
		}
		assignees, hasAssignees = list, true
	}
	err := c.gh.ChangeIssue(project, number, func(d *fakegithub.IssueDetail) {
		if hasTitle {
			d.Title = title
		}
		if hasBody {
			d.Body = body
		}
		if hasState {
			d.State = state
		}
		if hasReason {
			d.StateReason = reason
		}
		if hasType {
			d.Type = typ
		}
		if hasLabels {
			d.Labels = labels
		}
		if hasAssignees {
			d.Assignees = assignees
		}
	})
	if err != nil {
		return apiNotFound()
	}
	updated, ok := c.issueDetail(project, number)
	if !ok {
		return apiNotFound()
	}
	return apiReply{status: 200, body: c.restIssueObject(project, updated)}
}

func (c *Control) restLabelObject(project, name string) map[string]any {
	color := "ededed"
	description := ""
	display := name
	if info, ok := c.labels[strings.ToLower(project)][strings.ToLower(name)]; ok {
		if info.color != "" {
			color = info.color
		}
		description = info.description
		if info.name != "" {
			display = info.name
		}
	}
	return map[string]any{
		"id":          display,
		"name":        display,
		"color":       color,
		"description": description,
		"default":     false,
	}
}

func (c *Control) restIssueObject(project string, d fakegithub.IssueDetail) map[string]any {
	labels := make([]any, 0, len(d.Labels))
	for _, name := range d.Labels {
		labels = append(labels, c.restLabelObject(project, name))
	}
	assignees := make([]any, 0, len(d.Assignees))
	for _, assignee := range d.Assignees {
		assignees = append(assignees, map[string]any{"login": assignee})
	}
	var stateReason any
	if d.StateReason != "" {
		stateReason = d.StateReason
	}
	var closedAt any
	if !d.ClosedAt.IsZero() {
		closedAt = formatGHTime(d.ClosedAt)
	}
	var issueType any
	if d.Type != "" {
		issueType = map[string]any{"id": d.Type, "name": d.Type}
	}
	id := d.ID
	if id == 0 {
		id = int64(d.Number)
	}
	out := map[string]any{
		"id":                 id,
		"number":             d.Number,
		"title":              d.Title,
		"state":              d.State,
		"state_reason":       stateReason,
		"body":               d.Body,
		"labels":             labels,
		"assignees":          assignees,
		"type":               issueType,
		"created_at":         formatGHTime(d.CreatedAt),
		"updated_at":         formatGHTime(d.UpdatedAt),
		"closed_at":          closedAt,
		"html_url":           issueRestURL(project, d.Number),
		"url":                fmt.Sprintf("https://api.github.com/repos/%s/issues/%d", project, d.Number),
		"repository_url":     fmt.Sprintf("https://api.github.com/repos/%s", project),
		"user":               map[string]any{"login": ""},
		"comments":           len(d.Comments),
		"author_association": "NONE",
	}
	if d.Parent != 0 {
		out["parent_issue_url"] = fmt.Sprintf("https://api.github.com/repos/%s/issues/%d", project, d.Parent)
	}
	return out
}

func restCommentObject(project string, issue int, comment fakegithub.IssueComment) map[string]any {
	return map[string]any{
		"id":                 comment.ID,
		"body":               comment.Body,
		"user":               map[string]any{"login": comment.Author},
		"created_at":         formatGHTime(comment.CreatedAt),
		"updated_at":         formatGHTime(comment.CreatedAt),
		"html_url":           fmt.Sprintf("https://github.com/%s/issues/%d#issuecomment-%d", project, issue, comment.ID),
		"issue_url":          fmt.Sprintf("https://api.github.com/repos/%s/issues/%d", project, issue),
		"author_association": "NONE",
	}
}

func (c *Control) issueLabelReply(project string, detail fakegithub.IssueDetail) apiReply {
	labels := make([]any, 0, len(detail.Labels))
	for _, name := range detail.Labels {
		labels = append(labels, c.restLabelObject(project, name))
	}
	return apiReply{status: 200, body: labels}
}

func labelsFromPayload(payload any) ([]string, error) {
	switch v := payload.(type) {
	case map[string]any:
		value, present := v["labels"]
		if !present {
			return nil, errors.New("labels is required")
		}
		return stringListValue(value)
	case []any:
		return stringListValue(v)
	case string:
		return splitList([]string{v}), nil
	default:
		return nil, errors.New("labels is required")
	}
}

func (c *Control) apiIssueLabels(project string, number int, method string, tail []string, payload any) apiReply {
	base := issueAPIPath(project, number, "labels")
	if len(tail) > 1 {
		return apiUnsupportedEndpoint(apiPathWithTail(base, tail))
	}
	if len(tail) == 1 {
		if method != http.MethodDelete {
			return apiUnsupportedMethod(method, apiPathWithTail(base, tail))
		}
		name := tail[0]
		if _, ok := c.issueDetail(project, number); !ok {
			return apiNotFound()
		}
		if err := c.gh.ChangeIssue(project, number, func(d *fakegithub.IssueDetail) {
			d.Labels = removeFold(d.Labels, []string{name})
		}); err != nil {
			return apiNotFound()
		}
		detail, _ := c.issueDetail(project, number)
		return c.issueLabelReply(project, detail)
	}
	switch method {
	case http.MethodGet:
		detail, ok := c.issueDetail(project, number)
		if !ok {
			return apiNotFound()
		}
		return c.issueLabelReply(project, detail)
	case http.MethodPost:
		labels, err := labelsFromPayload(payload)
		if err != nil {
			return apiValidation(err.Error())
		}
		if _, ok := c.issueDetail(project, number); !ok {
			return apiNotFound()
		}
		if err := c.gh.ChangeIssue(project, number, func(d *fakegithub.IssueDetail) {
			d.Labels = addUniqueFold(d.Labels, labels)
		}); err != nil {
			return apiNotFound()
		}
		detail, _ := c.issueDetail(project, number)
		return c.issueLabelReply(project, detail)
	case http.MethodPut:
		labels, err := labelsFromPayload(payload)
		if err != nil {
			return apiValidation(err.Error())
		}
		if _, ok := c.issueDetail(project, number); !ok {
			return apiNotFound()
		}
		if err := c.gh.ChangeIssue(project, number, func(d *fakegithub.IssueDetail) {
			deduped := make([]string, 0, len(labels))
			for _, label := range labels {
				if !containsFold(deduped, label) {
					deduped = append(deduped, label)
				}
			}
			d.Labels = deduped
		}); err != nil {
			return apiNotFound()
		}
		detail, _ := c.issueDetail(project, number)
		return c.issueLabelReply(project, detail)
	case http.MethodDelete:
		if _, ok := c.issueDetail(project, number); !ok {
			return apiNotFound()
		}
		if err := c.gh.ChangeIssue(project, number, func(d *fakegithub.IssueDetail) {
			d.Labels = nil
		}); err != nil {
			return apiNotFound()
		}
		return apiReply{status: 204, noBody: true}
	default:
		return apiUnsupportedMethod(method, base)
	}
}

func (c *Control) apiIssueComments(req ghControlRequest, project string, number int, method string, tail []string, payload any) apiReply {
	base := issueAPIPath(project, number, "comments")
	if len(tail) > 0 {
		return apiUnsupportedEndpoint(apiPathWithTail(base, tail))
	}
	switch method {
	case http.MethodGet:
		detail, ok := c.issueDetail(project, number)
		if !ok {
			return apiNotFound()
		}
		items := make([]any, 0, len(detail.Comments))
		for _, comment := range detail.Comments {
			items = append(items, restCommentObject(project, number, comment))
		}
		return apiReply{status: 200, body: items}
	case http.MethodPost:
		if _, ok := c.issueDetail(project, number); !ok {
			return apiNotFound()
		}
		obj, ok := payloadObject(payload)
		if !ok {
			return apiValidation("request body must be a JSON object")
		}
		body := ""
		if value, present := obj["body"]; present {
			text, isString := value.(string)
			if !isString {
				return apiValidation("invalid body")
			}
			body = text
		}
		if body == "" {
			return apiValidation("body is required")
		}
		if err := c.gh.Comment(project, number, c.author(req), body); err != nil {
			return apiNotFound()
		}
		detail, _ := c.issueDetail(project, number)
		var created fakegithub.IssueComment
		if len(detail.Comments) > 0 {
			created = detail.Comments[len(detail.Comments)-1]
		}
		return apiReply{status: 201, body: restCommentObject(project, number, created)}
	default:
		return apiUnsupportedMethod(method, base)
	}
}

func payloadInt64(value any) (int64, error) {
	switch v := value.(type) {
	case int64:
		return v, nil
	case int:
		return int64(v), nil
	case float64:
		if v != float64(int64(v)) {
			return 0, errors.New("not an integer")
		}
		return int64(v), nil
	case json.Number:
		return v.Int64()
	case string:
		return strconv.ParseInt(v, 10, 64)
	default:
		return 0, errors.New("invalid integer")
	}
}

func (c *Control) findIssueByIDOrNumber(project string, id int64) (fakegithub.IssueDetail, bool) {
	all := c.gh.IssueDetails(project)
	for _, detail := range all {
		if detail.ID == id {
			return detail, true
		}
	}
	for _, detail := range all {
		if detail.ID == 0 && int64(detail.Number) == id {
			return detail, true
		}
	}
	for _, detail := range all {
		if int64(detail.Number) == id {
			return detail, true
		}
	}
	return fakegithub.IssueDetail{}, false
}

func (c *Control) apiSubIssues(project string, number int, method string, tail []string, payload any) apiReply {
	if len(tail) == 0 {
		switch method {
		case http.MethodGet:
			if _, ok := c.issueDetail(project, number); !ok {
				return apiNotFound()
			}
			children := make([]any, 0)
			for _, detail := range c.gh.IssueDetails(project) {
				if detail.Parent == number {
					children = append(children, c.restIssueObject(project, detail))
				}
			}
			return apiReply{status: 200, body: children}
		case http.MethodPost:
			if _, ok := c.issueDetail(project, number); !ok {
				return apiNotFound()
			}
			obj, ok := payloadObject(payload)
			if !ok {
				return apiValidation("request body must be a JSON object")
			}
			value, present := obj["sub_issue_id"]
			if !present {
				return apiValidation("sub_issue_id is required")
			}
			id, err := payloadInt64(value)
			if err != nil {
				return apiValidation("invalid sub_issue_id")
			}
			child, ok := c.findIssueByIDOrNumber(project, id)
			if !ok {
				return apiNotFound()
			}
			if child.Number == number {
				return apiValidation("an issue cannot be its own sub-issue")
			}
			parents := make(map[int]int)
			for _, detail := range c.gh.IssueDetails(project) {
				parents[detail.Number] = detail.Parent
			}
			if parentChainHas(parents, number, child.Number) {
				return apiValidation(fmt.Sprintf("issue #%d cannot be a sub-issue of #%d: would create a cycle", child.Number, number))
			}
			if err := c.gh.ChangeIssue(project, child.Number, func(d *fakegithub.IssueDetail) {
				d.Parent = number
			}); err != nil {
				return apiNotFound()
			}
			updated, ok := c.issueDetail(project, child.Number)
			if !ok {
				return apiNotFound()
			}
			return apiReply{status: 201, body: c.restIssueObject(project, updated)}
		default:
			return apiUnsupportedMethod(method, issueAPIPath(project, number, "sub_issues"))
		}
	}
	base := issueAPIPath(project, number, "sub_issues")
	if len(tail) == 1 && method == http.MethodDelete {
		id, err := strconv.ParseInt(tail[0], 10, 64)
		if err != nil {
			return apiNotFound()
		}
		return c.apiDeleteSubIssue(project, number, id)
	}
	endpoint := apiPathWithTail(base, tail)
	if len(tail) != 1 {
		return apiUnsupportedEndpoint(endpoint)
	}
	return apiUnsupportedMethod(method, endpoint)
}

func (c *Control) apiRemoveSubIssueWithID(project string, number int, payload any) apiReply {
	obj, ok := payloadObject(payload)
	if !ok {
		return apiValidation("request body must be a JSON object")
	}
	value, present := obj["sub_issue_id"]
	if !present {
		return apiValidation("sub_issue_id is required")
	}
	id, err := payloadInt64(value)
	if err != nil {
		return apiValidation("invalid sub_issue_id")
	}
	return c.apiDeleteSubIssue(project, number, id)
}

func (c *Control) apiDeleteSubIssue(project string, number int, id int64) apiReply {
	child, ok := c.findIssueByIDOrNumber(project, id)
	if !ok || child.Parent != number {
		return apiNotFound()
	}
	if err := c.gh.ChangeIssue(project, child.Number, func(d *fakegithub.IssueDetail) {
		d.Parent = 0
	}); err != nil {
		return apiNotFound()
	}
	updated, ok := c.issueDetail(project, child.Number)
	if !ok {
		return apiNotFound()
	}
	return apiReply{status: 200, body: c.restIssueObject(project, updated)}
}

func (c *Control) dispatchAPIRepoLabels(req ghControlRequest, project, method string, tail []string, payload any) (apiReply, *ghRunResult) {
	if len(tail) == 0 {
		switch method {
		case http.MethodGet:
			labels := c.projectLabels(project)
			slices.SortFunc(labels, func(a, b ghLabel) int {
				if cmp := strings.Compare(strings.ToLower(a.name), strings.ToLower(b.name)); cmp != 0 {
					return cmp
				}
				return strings.Compare(a.name, b.name)
			})
			items := make([]any, 0, len(labels))
			for _, info := range labels {
				items = append(items, c.restLabelObject(project, info.name))
			}
			return apiReply{status: 200, body: items}, nil
		case http.MethodPost:
			obj, ok := payloadObject(payload)
			if !ok {
				return apiValidation("request body must be a JSON object"), nil
			}
			_, hasName := obj["name"]
			name, nameIsString := stringValue(obj, "name")
			if hasName && !nameIsString {
				return apiValidation("invalid name"), nil
			}
			if strings.TrimSpace(name) == "" {
				return apiValidation("name is required"), nil
			}
			color := "ededed"
			if value, present := obj["color"]; present {
				text, isString := value.(string)
				if !isString {
					return apiValidation("invalid color"), nil
				}
				if text != "" {
					color = text
				}
			}
			if !validLabelColor(color) {
				return apiValidation("invalid color"), nil
			}
			description := ""
			if value, present := obj["description"]; present {
				text, isString := value.(string)
				if !isString {
					return apiValidation("invalid description"), nil
				}
				description = text
			}
			key := strings.ToLower(project)
			for _, label := range c.projectLabels(project) {
				if strings.EqualFold(label.name, name) {
					return apiValidation("already_exists"), nil
				}
			}
			if c.labels[key] == nil {
				c.labels[key] = map[string]ghLabel{}
			}
			now := c.now()
			info := ghLabel{name: name, description: description, color: color, createdAt: now, updatedAt: now}
			c.labels[key][strings.ToLower(name)] = info
			return apiReply{status: 201, body: c.restLabelObject(project, name)}, nil
		default:
			return apiUnsupportedMethod(method, repositoryAPIPath(project, "labels")), nil
		}
	}
	if len(tail) != 1 {
		return apiUnsupportedEndpoint(apiPathWithTail(repositoryAPIPath(project, "labels"), tail)), nil
	}
	name := tail[0]
	key := strings.ToLower(project)
	registry := c.labels[key]
	switch method {
	case http.MethodGet:
		if info, ok := registry[strings.ToLower(name)]; ok {
			return apiReply{status: 200, body: c.restLabelObject(project, info.name)}, nil
		}
		for _, info := range c.projectLabels(project) {
			if strings.EqualFold(info.name, name) {
				return apiReply{status: 200, body: c.restLabelObject(project, info.name)}, nil
			}
		}
		return apiNotFound(), nil
	case http.MethodPatch:
		existing, ok := registry[strings.ToLower(name)]
		if !ok {
			return apiNotFound(), nil
		}
		obj, ok := payloadObject(payload)
		if !ok {
			return apiValidation("request body must be a JSON object"), nil
		}
		updated := existing
		oldKey := strings.ToLower(existing.name)
		newKey := oldKey
		changed := false
		if value, present := obj["new_name"]; present {
			newName, isString := value.(string)
			if !isString || strings.TrimSpace(newName) == "" {
				return apiValidation("invalid name"), nil
			}
			newKey = strings.ToLower(newName)
			if newKey != oldKey {
				for _, label := range c.projectLabels(project) {
					if strings.EqualFold(label.name, newName) {
						return apiValidation("already_exists"), nil
					}
				}
			}
			updated.name = newName
			changed = true
		}
		if value, present := obj["color"]; present {
			color, isString := value.(string)
			if !isString || !validLabelColor(color) {
				return apiValidation("invalid color"), nil
			}
			updated.color = color
			changed = true
		}
		if value, present := obj["description"]; present {
			description, isString := value.(string)
			if !isString {
				return apiValidation("invalid description"), nil
			}
			updated.description = description
			changed = true
		}
		if changed {
			updated.updatedAt = c.now()
		}
		if newKey != oldKey {
			delete(registry, oldKey)
		}
		registry[newKey] = updated
		return apiReply{status: 200, body: c.restLabelObject(project, updated.name)}, nil
	case http.MethodDelete:
		existing, ok := registry[strings.ToLower(name)]
		if !ok {
			return apiNotFound(), nil
		}
		delete(registry, strings.ToLower(existing.name))
		for _, detail := range c.gh.IssueDetails(project) {
			if containsFold(detail.Labels, existing.name) {
				_ = c.gh.ChangeIssue(project, detail.Number, func(d *fakegithub.IssueDetail) {
					d.Labels = removeFold(d.Labels, []string{existing.name})
				})
			}
		}
		return apiReply{status: 204, noBody: true}, nil
	default:
		return apiUnsupportedMethod(method, apiPathWithTail(repositoryAPIPath(project, "labels"), tail)), nil
	}
}
