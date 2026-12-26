package train

import (
	"net/http"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/apperr"
)

func trainL2RequireToolCallLog(t *testing.T, f *trainL2Fixture, mark int, session, tool string, status int, code string) {
	t.Helper()
	record := f.WaitForLog(mark, "tool call log for "+tool, func(record trainL2LogRecord) bool {
		return record.Msg == "tool call" && record.StringField("tool") == tool
	})
	calls := 0
	for _, candidate := range f.LogRecordsSince(mark) {
		if candidate.Msg == "tool call" {
			calls++
		}
	}
	if calls != 1 {
		t.Fatalf("train l2: %d tool call log lines after mark %d, want 1", calls, mark)
	}
	if got := record.StringField("session"); got != session {
		t.Errorf("train l2: tool call log session = %q, want %q: %s", got, session, record.Line)
	}
	if got := record.StringField("tool"); got != tool {
		t.Errorf("train l2: tool call log tool = %q, want %q: %s", got, tool, record.Line)
	}
	if got := trainL2LogIntField(t, record, "status"); got != int64(status) {
		t.Errorf("train l2: tool call log status = %d, want %d: %s", got, status, record.Line)
	}
	if got := record.StringField("code"); got != code {
		t.Errorf("train l2: tool call log code = %q, want %q: %s", got, code, record.Line)
	}
}

// TestRejectedToolCallLogsCallerSessionName checks that tool calls rejected
// before the operation records a caller name still log the caller's session
// name looked up from the Devflow-Session identifier, while calls with no
// identifier, an unknown identifier or a taken-over identifier log "not registered".
func TestRejectedToolCallLogsCallerSessionName(t *testing.T) {
	f := startTrainFixture(t)
	f.PrepareTarget(f.Project, f.Target)

	const callerName = "engineer-rejected-call"
	const branch = "train/main/rejected-call-log"
	head, base := f.CreateSegmentBranch(f.Project, f.Target, branch, map[string]string{"rejected-call.txt": "segment\n"})
	staleBase := strings.Repeat("0", 40)
	if staleBase == base {
		staleBase = strings.Repeat("1", 40)
	}
	caller := f.RegisterSession(f.Project, callerName)
	badLedgerArgs := map[string]any{"item": "1", "title": 123}

	t.Run("registered session with stale submit base", func(t *testing.T) {
		mark := f.MarkLogs()
		result := caller.CallRaw("train.submit", map[string]any{"body": map[string]any{
			"target": f.Target, "branch": branch, "head": head, "base": staleBase,
			"tag": "rejected-call", "requested_by": callerName,
		}})
		trainL2ResultAppError(t, result, "train.submit", http.StatusConflict, apperr.Conflict)
		trainL2RequireToolCallLog(t, f, mark, callerName, "train.submit", http.StatusConflict, string(apperr.Conflict))
	})

	t.Run("registered session with invalid ledger.update argument", func(t *testing.T) {
		mark := f.MarkLogs()
		result := caller.Call("ledger.update", badLedgerArgs)
		trainL2ResultAppError(t, result, "ledger.update", http.StatusBadRequest, apperr.InvalidArgument)
		trainL2RequireToolCallLog(t, f, mark, callerName, "ledger.update", http.StatusBadRequest, string(apperr.InvalidArgument))
	})

	t.Run("no session identifier", func(t *testing.T) {
		anonymous := f.AnonymousSession()
		mark := f.MarkLogs()
		result := anonymous.Call("ledger.update", badLedgerArgs)
		trainL2ResultAppError(t, result, "ledger.update without identifier", http.StatusBadRequest, apperr.InvalidArgument)
		trainL2RequireToolCallLog(t, f, mark, "not registered", "ledger.update", http.StatusBadRequest, string(apperr.InvalidArgument))
	})

	t.Run("unknown session identifier", func(t *testing.T) {
		unknown := f.ConnectSession("rejected-call-unknown-key")
		mark := f.MarkLogs()
		result := unknown.Call("ledger.update", badLedgerArgs)
		trainL2ResultAppError(t, result, "ledger.update with unknown identifier", http.StatusBadRequest, apperr.InvalidArgument)
		trainL2RequireToolCallLog(t, f, mark, "not registered", "ledger.update", http.StatusBadRequest, string(apperr.InvalidArgument))
	})

	t.Run("taken-over session identifier", func(t *testing.T) {
		const takenName = "engineer-taken-over"
		taken := f.RegisterSession(f.Project, takenName)
		f.RegisterSession(f.Project, takenName)
		mark := f.MarkLogs()
		result := taken.Call("ledger.update", badLedgerArgs)
		trainL2ResultAppError(t, result, "ledger.update with taken-over identifier", http.StatusBadRequest, apperr.InvalidArgument)
		trainL2RequireToolCallLog(t, f, mark, "not registered", "ledger.update", http.StatusBadRequest, string(apperr.InvalidArgument))
	})
}
