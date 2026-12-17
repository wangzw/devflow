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

	var speedOut, speedErr bytes.Buffer
	state := &cliState{}
	reg := core.New()
	reg.Register(config.Module())
	app := config.NewApp(reg).WithArgs(args...).WithStreams(&speedOut, &speedErr)
	addCommands(app.Root(), state, stdout, args)

	err := app.Execute(context.Background())
	if err != nil {
		code, message := cliFailure(err)
		_, _ = fmt.Fprintln(stderr, message)
		return code
	}
	if state.acted {
		if speedOut.Len() > 0 {
			_, _ = stdout.Write(speedOut.Bytes())
		}
		return cliExitSuccess
	}
	if words := cliCommandWords(args); len(words) > 0 && words[0] == "completion" {
		_, _ = fmt.Fprintln(stderr, `命令行参数不合法：不认识的命令 "completion"`)
		return cliExitUsage
	}
	if helpRequested(args) {
		if message, invalid := cliHelpTargetError(args); invalid {
			_, _ = fmt.Fprintln(stderr, message)
			return cliExitUsage
		}
		_, _ = stdout.Write(speedOut.Bytes())
		return cliExitSuccess
	}

	_, _ = fmt.Fprintln(stderr, "没有写出子命令，用法：")
	_, _ = stderr.Write(speedOut.Bytes())
	return cliExitUsage
}
