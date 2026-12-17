package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
)

const (
	projectConnectTimeout   = 5 * time.Second
	projectRequestTimeout   = 2 * time.Minute
	projectProblemMediaType = "application/problem+json"
)

var projectHTTPClient = newProjectClientWithTimeouts

type addProjectRequest struct {
	Path   string `json:"path"`
	Target string `json:"target,omitempty"`
}

type addProjectReply struct {
	Name   *string `json:"name"`
	Target *string `json:"target"`
}

type problemDocument struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
}

func addProject(ctx context.Context, address, path, target string) (name, savedTarget string, err error) {
	return addProjectWithTimeouts(ctx, address, path, target, projectConnectTimeout, projectRequestTimeout)
}

func addProjectWithTimeouts(ctx context.Context, address, path, target string, connectTimeout, requestTimeout time.Duration) (name, savedTarget string, err error) {
	dialAddr, err := normalizeProjectAddress(address)
	if err != nil {
		return "", "", err
	}
	payload, err := json.Marshal(addProjectRequest{Path: path, Target: target})
	if err != nil {
		return "", "", fmt.Errorf("编码登记项目请求失败：%w", err)
	}
	endpoint := url.URL{Scheme: "http", Host: dialAddr, Path: "/api/v1/projects"}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(payload))
	if err != nil {
		return "", "", fmt.Errorf("构造登记项目请求失败：%w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	client := projectHTTPClient(connectTimeout, requestTimeout)
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", "", fmt.Errorf("等待 devflow 服务应答时取消：%w", ctxErr)
		}
		var netErr *net.OpError
		if errors.As(err, &netErr) && netErr.Op == "dial" {
			return "", "", fmt.Errorf("无法连接 %s：devflow 服务没有运行（%w）", dialAddr, err)
		}
		if projectTimeoutError(err) {
			return "", "", fmt.Errorf("等待 %s 的应答超时（%s）：%w", dialAddr, requestTimeout, err)
		}
		if projectDisconnected(err) {
			return "", "", fmt.Errorf("连接 %s 后在收到 devflow 应答之前断开，登记结果不确定（%w）", dialAddr, err)
		}
		return "", "", fmt.Errorf("地址 %s 上不是 devflow 服务（%w）", dialAddr, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", "", fmt.Errorf("等待 devflow 服务应答时取消：%w", ctxErr)
		}
		if projectTimeoutError(err) {
			return "", "", fmt.Errorf("读取 %s 的应答超时（%s）：%w", dialAddr, requestTimeout, err)
		}
		if projectDisconnected(err) {
			return "", "", fmt.Errorf("连接 %s 后在收到 devflow 应答之前断开，登记结果不确定（%w）", dialAddr, err)
		}
		return "", "", fmt.Errorf("读取 %s 的应答失败：%w", dialAddr, err)
	}
	if resp.StatusCode == http.StatusOK {
		var reply addProjectReply
		if err := json.Unmarshal(body, &reply); err != nil || reply.Name == nil || *reply.Name == "" || reply.Target == nil || *reply.Target == "" {
			return "", "", notDevflowError(dialAddr)
		}
		return *reply.Name, *reply.Target, nil
	}
	if isProblemMediaType(resp.Header.Get("Content-Type")) {
		var problem problemDocument
		if err := json.Unmarshal(body, &problem); err == nil && problemPresent(problem) {
			if code, ok := apperr.FromType(problem.Type); ok {
				return "", "", &apperr.Error{Code: code, Detail: problem.Detail}
			}
			return "", "", projectProblemError(dialAddr, resp.StatusCode, problem)
		}
	}
	return "", "", notDevflowError(dialAddr)
}

func projectProblemError(address string, status int, problem problemDocument) error {
	summary := problem.Detail
	if summary == "" {
		summary = problem.Title
	}
	if (status == http.StatusNotFound || status == http.StatusMethodNotAllowed) && !strings.HasPrefix(problem.Type, "urn:devflow:") {
		if summary != "" {
			return fmt.Errorf("地址 %s 返回 %d，这个地址上可能不是 devflow 服务：%s", address, status, summary)
		}
		return fmt.Errorf("地址 %s 返回 %d，这个地址上可能不是 devflow 服务", address, status)
	}
	if summary != "" {
		return fmt.Errorf("地址 %s 返回 %d：%s", address, status, summary)
	}
	return fmt.Errorf("地址 %s 返回 %d", address, status)
}

func projectTimeoutError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func projectDisconnected(err error) bool {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNABORTED) {
		return true
	}
	var netErr *net.OpError
	return errors.As(err, &netErr) && (netErr.Op == "read" || netErr.Op == "write")
}

func normalizeProjectAddress(address string) (string, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return "", fmt.Errorf("监听地址 %q 无效：%w", address, err)
	}
	switch host {
	case "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return net.JoinHostPort(host, port), nil
}

func newProjectClientWithTimeouts(connectTimeout, requestTimeout time.Duration) *http.Client {
	dialer := newProjectDialerWithTimeout(connectTimeout)
	return &http.Client{
		Transport: &http.Transport{
			Proxy:       nil,
			DialContext: dialer.DialContext,
		},
		Timeout:       requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func newProjectDialerWithTimeout(timeout time.Duration) *net.Dialer {
	return &net.Dialer{Timeout: timeout}
}

func isProblemMediaType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	return err == nil && mediaType == projectProblemMediaType
}

func problemPresent(problem problemDocument) bool {
	return problem.Type != "" || problem.Title != "" || problem.Detail != "" || problem.Status != 0
}

func notDevflowError(address string) error {
	return fmt.Errorf("地址 %s 上不是 devflow 服务", address)
}
