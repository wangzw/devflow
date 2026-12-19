package host

import (
	"bytes"
	"context"
	"fmt"
	"io"

	"github.com/vislake/speed/pkg/config"
	"github.com/vislake/speed/pkg/core"
)

// Main runs one devflow command line and returns its exit code without exiting
// the process. args does not include the program name; command output goes to
// stdout and failure reasons go to stderr.
func Main(args []string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if err := cliHiddenCompletionError(args); err != nil {
		_, _ = fmt.Fprintln(stderr, err.message)
		return err.code
	}

	var speedOut, speedErr bytes.Buffer
	state := &cliState{}
	reg := core.New()
	reg.Register(config.Module())
	app := config.NewApp(reg).WithArgs(args...).WithStreams(&speedOut, &speedErr).WithoutCompletion()
	addCommands(app.Root(), state, stdout, stderr, args, cliStatsOriginsSelection(args))

	err := app.Execute(context.Background())
	if err != nil {
		if message, handled := cliStatsArgumentError(args, err); handled {
			_, _ = fmt.Fprintln(stderr, message)
			return cliExitUsage
		}
		code, message := cliFailure(err)
		if message != "" {
			_, _ = fmt.Fprintln(stderr, message)
		}
		return code
	}
	if state.acted {
		if speedOut.Len() > 0 {
			_, _ = stdout.Write(speedOut.Bytes())
		}
		return cliExitSuccess
	}
	if helpRequested(args) {
		if message, invalid := cliHelpTargetError(args); invalid {
			_, _ = fmt.Fprintln(stderr, message)
			return cliExitUsage
		}
		_, _ = stdout.Write(speedOut.Bytes())
		return cliExitSuccess
	}

	_, _ = fmt.Fprintln(stderr, "No subcommand was given. Usage:")
	_, _ = stderr.Write(speedOut.Bytes())
	return cliExitUsage
}
