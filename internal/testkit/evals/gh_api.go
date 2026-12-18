package evals

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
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
