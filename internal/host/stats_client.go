package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
)

const (
	statsPath        = "/api/v1/stats"
	statsOriginsPath = "/api/v1/stats/origins"
)

var statsHTTPClient = newProjectClientWithTimeouts

func getStats(ctx context.Context, address, project, from, to string) ([]byte, error) {
	return getStatsFrom(ctx, statsPath, address, project, from, to, projectConnectTimeout, projectRequestTimeout)
}

func getStatsOrigins(ctx context.Context, address, project, from, to string) ([]byte, error) {
	return getStatsFrom(ctx, statsOriginsPath, address, project, from, to, projectConnectTimeout, projectRequestTimeout)
}

func getStatsWithTimeouts(ctx context.Context, address, project, from, to string, connectTimeout, requestTimeout time.Duration) ([]byte, error) {
	return getStatsFrom(ctx, statsPath, address, project, from, to, connectTimeout, requestTimeout)
}

func getStatsFrom(ctx context.Context, path, address, project, from, to string, connectTimeout, requestTimeout time.Duration) ([]byte, error) {
	dialAddr, err := normalizeProjectAddress(address)
	if err != nil {
		return nil, err
	}
	label := statsAddressLabel(address, dialAddr)
	query := url.Values{}
	query.Set("project", project)
	if from != "" {
		query.Set("from", from)
	}
	if to != "" {
		query.Set("to", to)
	}
	endpoint := url.URL{Scheme: "http", Host: dialAddr, Path: path, RawQuery: query.Encode()}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("build stats request for %s: %w", label, err)
	}

	client := statsHTTPClient(connectTimeout, requestTimeout)
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return nil, statsTransportError(ctx, label, requestTimeout, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, statsReadError(ctx, label, requestTimeout, err)
	}
	if resp.StatusCode == http.StatusOK {
		if !statsResponseBody(body) {
			return nil, notDevflowError(label)
		}
		return body, nil
	}
	if isProblemMediaType(resp.Header.Get("Content-Type")) {
		var problem problemDocument
		if err := json.Unmarshal(body, &problem); err == nil && problemPresent(problem) {
			if code, ok := apperr.FromType(problem.Type); ok {
				return nil, &apperr.Error{Code: code, Detail: problem.Detail}
			}
			return nil, projectProblemError(label, resp.StatusCode, problem)
		}
	}
	return nil, notDevflowError(label)
}

func statsAddressLabel(address, dialAddr string) string {
	if address == dialAddr {
		return dialAddr
	}
	return fmt.Sprintf("%s (dialing %s)", address, dialAddr)
}

type statsResponseHeader struct {
	Project *string `json:"project"`
	From    *string `json:"from"`
	To      *string `json:"to"`
}

func statsResponseBody(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return false
	}
	var header statsResponseHeader
	if err := json.Unmarshal(trimmed, &header); err != nil {
		return false
	}
	return header.Project != nil && *header.Project != "" &&
		header.From != nil && *header.From != "" &&
		header.To != nil && *header.To != ""
}

func statsTransportError(ctx context.Context, label string, requestTimeout time.Duration, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		if errors.Is(ctxErr, context.DeadlineExceeded) {
			return fmt.Errorf("timed out waiting for a response from %s: %w", label, ctxErr)
		}
		return fmt.Errorf("canceled while waiting for a devflow response from %s: %w", label, ctxErr)
	}
	var netErr *net.OpError
	if errors.As(err, &netErr) && netErr.Op == "dial" {
		return fmt.Errorf("cannot connect to %s: the devflow service is not running (%w)", label, err)
	}
	if projectTimeoutError(err) {
		return fmt.Errorf("timed out waiting for a response from %s (%s): %w", label, requestTimeout, err)
	}
	if projectDisconnected(err) {
		return fmt.Errorf("disconnected from %s before receiving a devflow response (%w)", label, err)
	}
	return fmt.Errorf("%s is not the devflow service (%w)", label, err)
}

func statsReadError(ctx context.Context, label string, requestTimeout time.Duration, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		if errors.Is(ctxErr, context.DeadlineExceeded) {
			return fmt.Errorf("timed out reading the response from %s: %w", label, ctxErr)
		}
		return fmt.Errorf("canceled while waiting for a devflow response from %s: %w", label, ctxErr)
	}
	if projectTimeoutError(err) {
		return fmt.Errorf("timed out reading the response from %s (%s): %w", label, requestTimeout, err)
	}
	if projectDisconnected(err) {
		return fmt.Errorf("disconnected from %s before receiving a devflow response (%w)", label, err)
	}
	return fmt.Errorf("read the response from %s: %w", label, err)
}
