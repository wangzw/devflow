package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/vislake/speed/pkg/core/coretest"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/browser"
)

const (
	pageProject      = "example/app"
	pageOtherProject = "example/web"
)

type pageBlockedWire struct {
	Step  string    `json:"step"`
	Since time.Time `json:"since"`
}

type pageItemWire struct {
	ID     int64   `json:"id"`
	Kind   string  `json:"kind"`
	Title  string  `json:"title"`
	Issue  *string `json:"issue"`
	Status string  `json:"status"`
}

type pageCreateItemWire struct {
	ID        int64            `json:"id"`
	Kind      string           `json:"kind"`
	Title     string           `json:"title"`
	Issue     *string          `json:"issue"`
	Status    string           `json:"status"`
	Parent    *int64           `json:"parent"`
	Owner     *string          `json:"owner"`
	Assignee  *string          `json:"assignee"`
	Branch    *string          `json:"branch"`
	StatusAt  time.Time        `json:"status_at"`
	Blocked   *pageBlockedWire `json:"blocked"`
	Duplicate bool             `json:"duplicate"`
}

type pageCreateResponse struct {
	Items []pageCreateItemWire `json:"items"`
}

type pageRecordResultWire struct {
	Item      pageItemWire `json:"item"`
	Event     string       `json:"event"`
	EventID   int64        `json:"event_id"`
	At        time.Time    `json:"at"`
	Duplicate bool         `json:"duplicate"`
}

type pageRecordResponse struct {
	Records []pageRecordResultWire `json:"records"`
}

type pageRequest struct {
	Method string
	URL    string
}

type pageRequestLog struct {
	mu      sync.Mutex
	entries []pageRequest
}

func (l *pageRequestLog) add(method, url string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, pageRequest{Method: method, URL: url})
}

func (l *pageRequestLog) snapshot() []pageRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]pageRequest(nil), l.entries...)
}

func pageDecodeStrict(t *testing.T, raw []byte, out any) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		t.Fatalf("page: decoding %s: %v", raw, err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatalf("page: decoding %s: unexpected trailing data (%v)", raw, err)
	}
}

func pageCallOK(t *testing.T, s *testkit.FakeSession, tool string, args any) testkit.Result {
	t.Helper()
	r := s.Call(tool, args)
	if r.Err != nil {
		t.Fatalf("page: tool %s failed: %v", tool, r.Err)
	}
	if r.Status != http.StatusOK {
		t.Fatalf("page: tool %s answered status %d, code %q, body %s", tool, r.Status, r.Code, r.Body)
	}
	return r
}

func pageCreateItems(t *testing.T, s *testkit.FakeSession, items []map[string]any) pageCreateResponse {
	t.Helper()
	r := pageCallOK(t, s, "ledger.create", map[string]any{"items": items})
	var out pageCreateResponse
	pageDecodeStrict(t, r.Body, &out)
	if len(out.Items) != len(items) {
		t.Fatalf("page: ledger.create returned %d items, want %d: %s", len(out.Items), len(items), r.Body)
	}
	for i, item := range out.Items {
		if item.ID == 0 {
			t.Fatalf("page: ledger.create item %d has zero ID: %s", i, r.Body)
		}
		if item.Duplicate {
			t.Fatalf("page: ledger.create item %d is unexpectedly duplicate: %s", i, r.Body)
		}
	}
	return out
}

func pageRecordEvents(t *testing.T, s *testkit.FakeSession, event string, ids []int64, extra map[string]any) pageRecordResponse {
	t.Helper()
	refs := make([]string, len(ids))
	for i, id := range ids {
		refs[i] = strconv.FormatInt(id, 10)
	}
	args := map[string]any{"items": refs, "event": event}
	for key, value := range extra {
		args[key] = value
	}
	r := pageCallOK(t, s, "ledger.record", args)
	var out pageRecordResponse
	pageDecodeStrict(t, r.Body, &out)
	if len(out.Records) != len(ids) {
		t.Fatalf("page: ledger.record returned %d records, want %d: %s", len(out.Records), len(ids), r.Body)
	}
	return out
}

func pageShowRaw(t *testing.T, s *testkit.FakeSession) []byte {
	t.Helper()
	r := pageCallOK(t, s, "ledger.show", nil)
	return append([]byte(nil), r.Body...)
}

func pageJS(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

func pageSetBrowserTimezone(t *testing.T, ctx context.Context, timezone string) {
	t.Helper()
	action := chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(
			ctx,
			target,
			emulation.SetTimezoneOverride,
			emulation.SetTimezoneOverrideParams{TimezoneID: timezone},
		)
		return err
	})
	if _, err := chromedp.Run(ctx, action); err != nil {
		t.Fatalf("page: setting browser timezone %s: %v", timezone, err)
	}
}

const pageBrowserTimezone = "Asia/Shanghai"

// pageWaitBase is the page wait limit before coretest.Scale widens it.
const pageWaitBase = 10 * time.Second

func pageWait(t *testing.T, ctx context.Context, timeout time.Duration, what, expr string) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(ctx, coretest.Scale(timeout))
	defer cancel()
	err := browser.WaitFor(waitCtx, func(ctx context.Context) (bool, error) {
		return chromedp.Run(ctx, chromedp.Evaluate[bool](expr))
	})
	if err != nil {
		t.Fatalf("page: waiting for %s: %v", what, err)
	}
}

func pageEval[T any](t *testing.T, ctx context.Context, expr string) T {
	t.Helper()
	evalCtx, cancel := context.WithTimeout(ctx, coretest.Scale(pageWaitBase))
	defer cancel()
	value, err := chromedp.Run(evalCtx, chromedp.Evaluate[T](expr, chromedp.EvalAwaitPromise))
	if err != nil {
		t.Fatalf("page: evaluating %s: %v", expr, err)
	}
	return value
}

func pageNavigate(t *testing.T, ctx context.Context, url string) {
	t.Helper()
	if _, err := chromedp.Run(ctx, chromedp.Navigate(url)); err != nil {
		t.Fatalf("page: opening %s: %v", url, err)
	}
}

func pageWaitStatus(t *testing.T, ctx context.Context, timeout time.Duration, state string) {
	t.Helper()
	expr := fmt.Sprintf(
		`(() => { const status = document.getElementById("status"); return Boolean(status && status.dataset.state === %s); })()`,
		pageJS(state),
	)
	pageWait(t, ctx, timeout, "status state "+state, expr)
}

func pageText(t *testing.T, ctx context.Context, selector string) string {
	t.Helper()
	expr := fmt.Sprintf(`(() => { const el = document.querySelector(%s); return el ? el.textContent : null; })()`, pageJS(selector))
	value := pageEval[*string](t, ctx, expr)
	if value == nil {
		t.Fatalf("page: element %s not found", selector)
	}
	return *value
}

func pageInstallScriptOnNewDocument(t *testing.T, ctx context.Context, source string) {
	t.Helper()
	action := chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		runNow := false
		_, err := cdp.Call(ctx, target, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
			Source:         source,
			RunImmediately: &runNow,
		})
		return err
	})
	if _, err := chromedp.Run(ctx, action); err != nil {
		t.Fatalf("page: installing page script: %v", err)
	}
}

func pageListenRequests(t *testing.T, ctx context.Context) *pageRequestLog {
	t.Helper()
	log := &pageRequestLog{}
	err := chromedp.Listen(ctx, func(ev any) {
		event, ok := ev.(*network.EventRequestWillBeSent)
		if !ok || event.Request == nil {
			return
		}
		log.add(event.Request.Method, event.Request.URL)
	})
	if err != nil {
		t.Fatalf("page: listening for network requests: %v", err)
	}
	return log
}

func pageClickSelector(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const node = document.querySelector(%s);
		if (!node) return false;
		window.__pageClickToken = "pending";
		requestAnimationFrame(() => node.click());
		return true;
	})()`, pageJS(selector))
	if !pageEval[bool](t, ctx, expr) {
		t.Fatalf("page: cannot click %s", selector)
	}
}

func pageNextFrames(t *testing.T, ctx context.Context) {
	t.Helper()
	if !pageEval[bool](t, ctx, `new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))`) {
		t.Fatal("page: animation frames did not complete")
	}
}

func pageHTTPGet(t *testing.T, rawURL string) (int, http.Header, []byte) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatalf("page: building GET %s: %v", rawURL, err)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("page: GET %s: %v", rawURL, err)
	}
	body, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if readErr != nil {
		t.Fatalf("page: reading GET %s: %v", rawURL, readErr)
	}
	if closeErr != nil {
		t.Errorf("page: closing GET %s: %v", rawURL, closeErr)
	}
	return response.StatusCode, response.Header.Clone(), body
}
