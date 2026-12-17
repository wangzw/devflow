package host

import (
	"context"
	"fmt"
	"time"
)

// Kill interrupts the instance without running the ordered shutdown: it cancels
// the contexts given to the modules, cuts the HTTP listener and its requests,
// closes the database and log, and releases the data directory lock. Open
// database connections are waited for up to five seconds. Kill is safe for
// repeated and concurrent use; a Stop already in progress completes first, and
// Stop after Kill returns nil. A request in flight sees its connection cut or
// receives stopping.
func (i *Instance) Kill() {
	i.mu.Lock()
	if i.killed {
		killDone := i.killDone
		i.mu.Unlock()
		<-killDone
		return
	}
	if i.stopping {
		i.mu.Unlock()
		<-i.driveDone
		return
	}
	i.killed = true
	killDone := i.killDone
	i.mu.Unlock()
	// Canceling makes the drive action exit without stopping the modules, and
	// the drive goroutine closes driveDone while it unwinds.
	i.cancel()
	<-i.driveDone
	i.killRuntime()
	close(killDone)
}

func (i *Instance) killRuntime() {
	// An expired deadline makes speed's HTTP Stop cut active connections; a
	// canceled context would only fail the drain and leave them open.
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if i.killHTTP != nil {
		if err := i.killHTTP(expired); err != nil && !onlyDrainTimeout(err) {
			i.reportKillError("close listener", err)
		}
	}

	if i.closeDB != nil {
		if err := i.closeDB(context.Background()); err != nil {
			i.reportKillError("close database", err)
		}
	}
	if i.closeDB != nil && i.openConnections != nil {
		i.waitForOpenConnections(i.openConnections, i.connectionWait, killConnectionWaitMsg)
	}
	if i.closeLog != nil {
		if err := i.closeLog(context.Background()); err != nil {
			i.reportKillError("close log", err)
		}
	}
	if i.lock != nil {
		if err := i.lock.Release(); err != nil {
			i.reportKillError("release data directory lock", err)
		}
	}
}

func (i *Instance) reportKillError(action string, err error) {
	if i.stderr == nil {
		return
	}
	_, _ = fmt.Fprintf(i.stderr, "killing the service: cannot %s: %v\n", action, err)
}
