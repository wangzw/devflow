package host

import (
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/vislake/speed/pkg/core"

	"github.com/wangzw/devflow/internal/clock"
)

func serve(configPath string, stderr io.Writer) error {
	dataDir, err := DataDirOf(configPath)
	if err != nil {
		writeFailure(stderr, err.Error())
		return &cliError{code: cliExitUsage}
	}
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(signals)

	clk := clock.Real()
	options := StartOptions{
		DataDir: dataDir,
		Load:    func() (Config, error) { return LoadConfig(configPath) },
		Clock:   clk,
		Modules: func(c Config) []core.Module { return DefaultModules(c, clk) },
		Stderr:  stderr,
	}
	code := serveUntilStopped(options, signals, os.Exit)
	if code == cliExitSuccess {
		return nil
	}
	return &cliError{code: code}
}
