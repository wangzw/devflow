package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

type stopper interface {
	Stop(ctx context.Context) error
}

type startResult struct {
	instance stopper
	err      error
}

var serveStart = func(ctx context.Context, o StartOptions) (stopper, error) {
	instance, err := Start(ctx, o)
	if err != nil {
		return nil, err
	}
	return instance, nil
}

// serveUntilStopped starts the service, waits for a stop signal, stops it in
// order, and returns the process exit code. It calls exit only when a second
// stop signal arrives while stopping; production passes os.Exit.
func serveUntilStopped(o StartOptions, signals <-chan os.Signal, exit func(int)) int {
	return runUntilStopped(serveStart, o, signals, exit)
}

// runUntilStopped runs start, waits for the first SIGTERM or SIGINT, stops the
// service in order, and returns the exit code. Other signals are ignored, and
// a second stop signal while stopping invokes exit(130).
func runUntilStopped(start func(context.Context, StartOptions) (stopper, error), o StartOptions, signals <-chan os.Signal, exit func(int)) int {
	startCtx, cancelStart := context.WithCancel(context.Background())
	defer cancelStart()

	started := make(chan startResult, 1)
	go func() {
		instance, err := start(startCtx, o)
		started <- startResult{instance: instance, err: err}
	}()

	for {
		select {
		case res := <-started:
			if res.err != nil {
				writeFailure(o.Stderr, startFailureMessage(res.err))
				return startFailureExitCode(res.err)
			}
			if res.instance == nil {
				writeFailure(o.Stderr, "failed to start the service: the start function returned no instance")
				return 1
			}
			cancelStart()
			return waitAndStop(res.instance, o.Stderr, signals, exit)
		case sig, ok := <-signals:
			if !ok {
				signals = nil
				continue
			}
			if !isStopSignal(sig) {
				continue
			}
			cancelStart()
			return abandonStart(started, o.Stderr, signals, exit)
		}
	}
}

func abandonStart(started <-chan startResult, stderr io.Writer, signals <-chan os.Signal, exit func(int)) int {
	for {
		select {
		case res := <-started:
			if res.err != nil || res.instance == nil {
				return 0
			}
			return stopInstance(res.instance, stderr, signals, exit)
		case sig, ok := <-signals:
			if !ok {
				signals = nil
				continue
			}
			if isStopSignal(sig) {
				exit(130)
				return 130
			}
		}
	}
}

func waitAndStop(instance stopper, stderr io.Writer, signals <-chan os.Signal, exit func(int)) int {
	for sig := range signals {
		if isStopSignal(sig) {
			break
		}
	}
	return stopInstance(instance, stderr, signals, exit)
}

func stopInstance(instance stopper, stderr io.Writer, signals <-chan os.Signal, exit func(int)) int {
	stopDone := make(chan error, 1)
	go func() {
		stopDone <- instance.Stop(context.Background())
	}()

	for {
		select {
		case err := <-stopDone:
			return stopExitCode(err, stderr)
		case sig, ok := <-signals:
			if !ok {
				signals = nil
				continue
			}
			if isStopSignal(sig) {
				exit(130)
				return 130
			}
		}
	}
}

func isStopSignal(sig os.Signal) bool {
	return sig == syscall.SIGTERM || sig == syscall.SIGINT
}

func startFailureExitCode(err error) int {
	var startErr *StartError
	if errors.As(err, &startErr) && startErr.Kind == StartConfig {
		return 2
	}
	return 1
}

func startFailureMessage(err error) string {
	var startErr *StartError
	if errors.As(err, &startErr) {
		return startErr.Error()
	}
	return err.Error()
}

func stopExitCode(err error, stderr io.Writer) int {
	if onlyDrainTimeout(err) {
		return 0
	}
	writeFailure(stderr, "failed to stop the service: "+err.Error())
	return 1
}

func writeFailure(stderr io.Writer, message string) {
	if stderr == nil {
		return
	}
	_, _ = fmt.Fprintln(stderr, message)
}
