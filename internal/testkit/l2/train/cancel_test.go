package train

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const wi6SlowBranchPath = "/repos/example/app/git/ref/heads/integ/slow"

func wi6GitHubRequestCount(f *trainL2Fixture, method, path string) int {
	count := 0
	for _, request := range f.H.GitHub().Requests() {
		if request.Method == method && request.Path == path {
			count++
		}
	}
	return count
}

func wi6SubscriptionEndedCount(f *trainL2Fixture) int {
	count := 0
	for _, record := range f.LogRecords() {
		if record.Level == "INFO" && record.Msg == "mcp: an event subscription has ended" {
			count++
		}
	}
	return count
}

// TestCanceledWatchAndEventsLogNoWarnOrError checks canceling an open watch, a
// waiting events request, a watch blocked in target registration, and closing
// an event subscription leaves no WARN or ERROR records and logs the
// cancellations at INFO.
func TestCanceledWatchAndEventsLogNoWarnOrError(t *testing.T) {
	f := startTrainFixture(t, wi6TrainConfig([]string{trainL2Target, "integ/*"}, 0))
	f.PrepareTarget(f.Project, f.Target)
	mark := f.MarkLogs()

	watch := f.OpenWatch(f.Project, f.Target)
	ready := watch.Next(t)
	readyDocument := trainL2DecodeMap(t, []byte(ready.Data), "watch ready")
	if ready.Event != "message" || readyDocument["type"] != "ready" {
		t.Fatalf("train l2: watch first frame = %+v payload %v, want message ready", ready, readyDocument)
	}
	watch.Close()

	cursor := f.Status(f.Project, f.Target).Cursor
	eventsCtx, eventsCancel := context.WithCancel(context.Background())
	defer eventsCancel()
	eventsDone := make(chan error, 1)
	go func() {
		_, err := f.HTTP.Do(http.MethodGet, trainL2TargetPath(f.Target, "/events"), nil,
			trainL2WithQuery("since", strconv.FormatInt(cursor, 10)),
			trainL2WithQuery("wait", "30"),
			trainL2WithContext(eventsCtx))
		eventsDone <- err
	}()
	select {
	case err := <-eventsDone:
		eventsCancel()
		t.Fatalf("waiting train.events returned before cancellation: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	eventsCancel()
	select {
	case <-eventsDone:
	case <-time.After(2 * time.Second):
		t.Fatal("train.events did not return after client cancellation")
	}

	beforeSlow := wi6GitHubRequestCount(f, http.MethodGet, wi6SlowBranchPath)
	f.H.GitHub().Inject(fakegithub.Fault{
		Endpoint: "GET " + wi6SlowBranchPath,
		Delay:    2 * time.Second,
	})
	slowCtx, slowCancel := context.WithCancel(context.Background())
	defer slowCancel()
	slowDone := make(chan error, 1)
	go func() {
		_, err := f.HTTP.Do(http.MethodGet, trainL2TargetPath("integ/slow", "/watch"), nil,
			trainL2WithContext(slowCtx))
		slowDone <- err
	}()
	f.H.WaitFor("train target registration GitHub request", func() bool {
		return wi6GitHubRequestCount(f, http.MethodGet, wi6SlowBranchPath) > beforeSlow
	})
	slowCancel()
	select {
	case <-slowDone:
	case <-time.After(2 * time.Second):
		t.Fatal("train.watch blocked in registration did not return after client cancellation")
	}

	subscriptionCursor := strconv.FormatInt(f.Status(f.Project, f.Target).Cursor, 10)
	streamCtx, streamCancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer streamCancel()
	stream, err := f.Session.OpenEventStream(streamCtx, testkit.EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": f.Project, "target": f.Target},
		Cursor:    &subscriptionCursor,
	})
	if err != nil {
		t.Fatalf("train l2: OpenEventStream: %v", err)
	}
	active, err := stream.Next(streamCtx)
	if err != nil {
		t.Fatalf("train l2: event stream Next active: %v", err)
	}
	if active.Kind != testkit.EventFrameActive || active.Active == nil || active.Active.Cursor != subscriptionCursor {
		t.Fatalf("train l2: event stream first frame = %+v, want active cursor %q", active, subscriptionCursor)
	}
	endedBefore := wi6SubscriptionEndedCount(f)
	if err := stream.Close(); err != nil {
		t.Fatalf("train l2: closing event stream: %v", err)
	}
	f.H.WaitTrainIdle()
	f.WaitForLog(mark, "event subscription ended log", func(record trainL2LogRecord) bool {
		return record.Level == "INFO" && record.Msg == "mcp: an event subscription has ended"
	})
	f.H.WaitFor("cancellation log records", func() bool {
		count := 0
		for _, record := range f.LogRecordsSince(mark) {
			if record.Level == "INFO" && record.Module == "train" && record.Msg == "train request canceled by caller" {
				count++
			}
		}
		return count >= 2
	})

	var warnOrError []string
	var canceledInfo []trainL2LogRecord
	var subscriptionEnded []trainL2LogRecord
	for _, record := range f.LogRecordsSince(mark) {
		switch {
		case record.Level == "WARN" || record.Level == "WARNING" || record.Level == "ERROR":
			if trainL2IsEnvironmentalSlowStatementWarn(record.Level, record.Module, record.Msg) {
				continue
			}
			warnOrError = append(warnOrError, record.Line)
		case record.Level == "INFO" && record.Module == "train" && record.Msg == "train request canceled by caller":
			canceledInfo = append(canceledInfo, record)
		case record.Level == "INFO" && record.Msg == "mcp: an event subscription has ended":
			subscriptionEnded = append(subscriptionEnded, record)
		}
	}
	if len(warnOrError) != 0 {
		t.Fatalf("train l2: canceled requests wrote %d WARN or ERROR log records:\n%s",
			len(warnOrError), strings.Join(warnOrError, "\n"))
	}
	if len(canceledInfo) == 0 {
		t.Fatalf("train l2: canceled requests did not log train request canceled by caller at INFO")
	}
	for _, record := range canceledInfo {
		if !strings.Contains(record.StringField("error"), "context canceled") {
			t.Errorf("train l2: canceled INFO record error = %q, want context canceled: %s",
				record.StringField("error"), record.Line)
		}
	}
	if len(subscriptionEnded) == 0 || len(subscriptionEnded) <= endedBefore {
		t.Fatalf("train l2: closed subscription did not log mcp: an event subscription has ended at INFO")
	}
	if reason := subscriptionEnded[len(subscriptionEnded)-1].StringField("reason"); reason != "disconnected" {
		t.Errorf("train l2: closed subscription ended reason = %q, want disconnected", reason)
	}
}

// TestWriteTimeoutLongPollWatchAndStream checks host-global write-timeout
// bounds raw watch and long-poll responses while the MCP event stream clears
// that deadline and keeps delivering events.
func TestWriteTimeoutLongPollWatchAndStream(t *testing.T) {
	const writeTimeout = 400 * time.Millisecond
	f := startTrainFixture(t)
	f.PrepareTarget(f.Project, f.Target)
	// Register the fixture under the normal harness timeout and only then
	// tighten the host write timeout for the watch and event-stream phase.
	f.H.Restart(testkit.WithConfig(func(c *host.Config) {
		c.WriteTimeout = writeTimeout
	}))
	f.HTTP.MustDo(t, http.MethodGet, "/api/v1/trains/config", nil,
		trainL2WithoutProject(), trainL2WithSessionKey(f.Session.Key())).RequireOK(t)
	mark := f.MarkLogs()

	cursor := f.Status(f.Project, f.Target).Cursor
	subscriptionCursor := strconv.FormatInt(cursor, 10)
	streamCtx, streamCancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer streamCancel()
	stream, err := f.Session.OpenEventStream(streamCtx, testkit.EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": f.Project, "target": f.Target},
		Cursor:    &subscriptionCursor,
	})
	if err != nil {
		t.Fatalf("train l2: OpenEventStream: %v", err)
	}
	active, err := stream.Next(streamCtx)
	if err != nil {
		t.Fatalf("train l2: event stream Next active: %v", err)
	}
	if active.Kind != testkit.EventFrameActive {
		t.Fatalf("train l2: event stream first frame = %+v, want active", active)
	}

	watch := f.OpenWatch(f.Project, f.Target)
	ready := watch.Next(t)
	readyDocument := trainL2DecodeMap(t, []byte(ready.Data), "watch ready")
	if readyDocument["type"] != "ready" {
		t.Fatalf("train l2: watch first frame payload = %v, want ready", readyDocument)
	}

	eventsCtx, eventsCancel := context.WithCancel(context.Background())
	defer eventsCancel()
	eventsDone := make(chan error, 1)
	go func() {
		_, err := f.HTTP.Do(http.MethodGet, trainL2TargetPath(f.Target, "/events"), nil,
			trainL2WithQueryValues(url.Values{
				"since": {strconv.FormatInt(cursor, 10)},
				"wait":  {"30"},
			}),
			trainL2WithContext(eventsCtx))
		eventsDone <- err
	}()

	time.Sleep(writeTimeout + 250*time.Millisecond)

	pauseResponse := f.HTTPFor(f.Project).Post(trainL2TargetPath(f.Target, "/pause"),
		map[string]any{"reason": "write-timeout-probe", "requested_by": "ops"})
	pauseResponse.RequireOK(t)

	var eventFrame testkit.EventFrame
	for {
		frame, err := stream.Next(streamCtx)
		if err != nil {
			t.Fatalf("train l2: event stream Next after pause: %v", err)
		}
		if frame.Kind == testkit.EventFrameHeartbeat {
			continue
		}
		if frame.Kind != testkit.EventFrameEvent || frame.Event == nil {
			t.Fatalf("train l2: event stream frame = %+v, want event", frame)
		}
		eventFrame = frame
		break
	}
	payload := trainL2DecodeMap(t, eventFrame.Event.Data, "MCP event payload")
	if payload["type"] != "target_paused" || payload["reason"] != "write-timeout-probe" {
		t.Fatalf("train l2: MCP event payload = %v, want target_paused with write-timeout-probe", payload)
	}

	select {
	case err := <-eventsDone:
		if err == nil {
			t.Fatal("train l2: waiting train.events succeeded after the host write timeout expired, want a write failure")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("train l2: waiting train.events did not finish after the event was published")
	}

	var watchRead trainL2WatchRead
	select {
	case watchRead = <-watch.reads:
	case <-time.After(5 * time.Second):
		t.Fatal("train l2: raw watch did not end after the host write timeout expired")
	}
	if watchRead.err == nil {
		t.Fatalf("train l2: raw watch delivered %+v after the host write timeout expired, want a write failure", watchRead.frame)
	}
	watch.Close()

	if err := stream.Close(); err != nil {
		t.Fatalf("train l2: closing event stream: %v", err)
	}
	f.H.WaitTrainIdle()
	f.RequireNoWarnOrErrorLogs(mark)
}
