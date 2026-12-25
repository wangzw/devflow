package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/vislake/speed/pkg/config"

	"github.com/wangzw/devflow/internal/apperr"
)

const (
	cliDefaultConfigPath = "~/.config/devflow/config.yaml"
	cliExitSuccess       = 0
	cliExitRuntime       = 1
	cliExitUsage         = 2
)

type cliState struct {
	acted bool
}

type cliError struct {
	code    int
	message string
}

func (e *cliError) Error() string { return e.message }

type cliServeParams struct {
	Config string `config:"config"`
}

type cliMigrateParams struct {
	Config string `config:"config"`
}

type cliProjectAddParams struct {
	Path   string `config:"path"`
	Target string `config:"target"`
	Config string `config:"config"`
}

type cliVersionParams struct{}

func addCommands(root *config.Command, state *cliState, stdout, stderr io.Writer, args []string, statsOrigins bool) {
	root.Describe("The devflow service on this machine", "The local service that records, notifies and reconciles for Claude Code sessions.")
	addServeCommand(root, state, stderr)
	addMigrateCommand(root, state, stderr)
	addProjectCommand(root, state, stdout, args)
	addStatsCommands(root, state, stdout, args, statsOrigins)
	addVersionCommand(root, state, stdout)
}

func addServeCommand(root *config.Command, state *cliState, stderr io.Writer) {
	command := root.Sub("serve")
	command.Client(config.ClientSpec{
		Short:  "Run the service in the foreground",
		Long:   "Run the service in the foreground and stop in order after a stop signal.",
		Params: &cliServeParams{Config: cliDefaultConfigPath},
		Items: map[string]config.Item{
			"config": {
				Origins:     config.OriginFlag,
				FlagName:    "config",
				Placeholder: "FILE",
				Description: "Path of the configuration file",
			},
		},
	}, func(_ context.Context, in config.Invocation) error {
		state.acted = true
		var opts cliServeParams
		if err := in.Decode(&opts); err != nil {
			return &cliError{code: cliExitUsage, message: "invalid command-line arguments: " + err.Error()}
		}
		if opts.Config == "" {
			return &cliError{code: cliExitUsage, message: "--config must not be empty"}
		}
		return serve(opts.Config, stderr)
	})
}

func addMigrateCommand(root *config.Command, state *cliState, stderr io.Writer) {
	command := root.Sub("migrate")
	command.Client(config.ClientSpec{
		Short: "Apply database migrations offline",
		Long: "Apply all declared database migrations offline using the same data directory and lock as serve. " +
			"Before schema changes it takes a safety backup when the existing database's schema fingerprint is missing or differs; " +
			"the backup is a migration safety snapshot, not a general ledger backup. " +
			"No HTTP listener is opened and no GitHub credentials are read.",
		Params: &cliMigrateParams{Config: cliDefaultConfigPath},
		Items: map[string]config.Item{
			"config": {
				Origins:     config.OriginFlag,
				FlagName:    "config",
				Placeholder: "FILE",
				Description: "Path of the configuration file",
			},
		},
	}, func(ctx context.Context, in config.Invocation) error {
		state.acted = true
		var opts cliMigrateParams
		if err := in.Decode(&opts); err != nil {
			return &cliError{code: cliExitUsage, message: "invalid command-line arguments: " + err.Error()}
		}
		if opts.Config == "" {
			return &cliError{code: cliExitUsage, message: "--config must not be empty"}
		}
		return runMigrate(ctx, opts.Config, stderr, nil)
	})
}

func addProjectCommand(root *config.Command, state *cliState, stdout io.Writer, args []string) {
	project := root.Sub("project")
	project.Describe("Manage registered projects", "Register and manage projects in the devflow service.")
	add := project.Sub("add")
	add.Client(config.ClientSpec{
		Short:  "Register or update a project",
		Long:   "Register or update a project and print its name and target branch.",
		Params: &cliProjectAddParams{Config: cliDefaultConfigPath},
		Items: map[string]config.Item{
			"target": {
				Origins:     config.OriginFlag,
				FlagName:    "target",
				Placeholder: "BRANCH",
				Description: "Target branch",
			},
			"config": {
				Origins:     config.OriginFlag,
				FlagName:    "config",
				Placeholder: "FILE",
				Description: "Path of the configuration file",
			},
		},
		Args: []config.Arg{{Path: "path", Name: "PATH", Required: true}},
	}, func(ctx context.Context, in config.Invocation) error {
		state.acted = true
		var opts cliProjectAddParams
		if err := in.Decode(&opts); err != nil {
			if errors.Is(err, config.ErrMissingRequired) {
				return &cliError{code: cliExitUsage, message: "missing project path: " + err.Error()}
			}
			return &cliError{code: cliExitUsage, message: "invalid command-line arguments: " + err.Error()}
		}
		if opts.Path == "" {
			return &cliError{code: cliExitUsage, message: "project path must not be empty"}
		}
		if flagGivenEmpty(args, "target") {
			return &cliError{code: cliExitUsage, message: "--target must not be empty"}
		}
		if opts.Config == "" {
			return &cliError{code: cliExitUsage, message: "--config must not be empty"}
		}
		absolute, err := filepath.Abs(opts.Path)
		if err != nil {
			return &cliError{code: cliExitRuntime, message: fmt.Sprintf("cannot make project path %q absolute: %v", opts.Path, err)}
		}
		cfg, err := LoadConfig(opts.Config)
		if err != nil {
			return &cliError{code: cliExitUsage, message: err.Error()}
		}
		name, target, err := addProject(ctx, cfg.Address, absolute, opts.Target)
		if err != nil {
			return projectAddFailure(err)
		}
		if _, err := fmt.Fprintf(stdout, "Registered project %s with target branch %s\n", name, target); err != nil {
			return &cliError{code: cliExitRuntime, message: fmt.Sprintf("cannot write registration result: %v", err)}
		}
		return nil
	})
}

func addVersionCommand(root *config.Command, state *cliState, stdout io.Writer) {
	command := root.Sub("version")
	command.Client(config.ClientSpec{
		Short:  "Print the version number",
		Long:   "Print the version number on a single line with no other text.",
		Params: &cliVersionParams{},
	}, func(_ context.Context, _ config.Invocation) error {
		state.acted = true
		if _, err := fmt.Fprintln(stdout, versionString()); err != nil {
			return &cliError{code: cliExitRuntime, message: fmt.Sprintf("cannot write program version: %v", err)}
		}
		return nil
	})
}

// cliHiddenCompletionError rejects completion commands before cobra resolves
// them. A disabled completion command would still show root help for
// `completion --help`, and the library keeps its hidden completion request.
func cliHiddenCompletionError(args []string) *cliError {
	words := cliCommandWords(args)
	if len(words) == 0 {
		return nil
	}
	switch words[0] {
	case "completion", "__complete", "__completeNoDesc":
		return &cliError{code: cliExitUsage, message: fmt.Sprintf("invalid command-line arguments: unknown command %q", words[0])}
	}
	return nil
}

func cliFailure(err error) (int, string) {
	var cliErr *cliError
	if errors.As(err, &cliErr) {
		return cliErr.code, cliErr.message
	}
	return cliExitUsage, "invalid command-line arguments: " + err.Error()
}

func projectAddFailure(err error) error {
	return serviceFailure(err)
}

func serviceFailure(err error) error {
	code := cliExitRuntime
	if errorCode, ok := apperr.CodeOf(err); ok && errorCode == apperr.InvalidArgument {
		code = cliExitUsage
	}
	return &cliError{code: code, message: cliErrorMessage(err)}
}

func cliErrorMessage(err error) string {
	var appErr *apperr.Error
	if errors.As(err, &appErr) {
		if appErr.Detail != "" {
			return "the service returned an error: " + appErr.Detail
		}
		return fmt.Sprintf("the service returned an error: %s", appErr.Code)
	}
	return err.Error()
}

func flagGivenEmpty(args []string, name string) bool {
	flag := "--" + name
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return false
		}
		switch {
		case arg == flag+"=":
			return true
		case strings.HasPrefix(arg, flag+"="):
			continue
		case arg == flag:
			if i+1 < len(args) {
				if args[i+1] == "" {
					return true
				}
				i++
			}
		case arg == "--config":
			if i+1 < len(args) {
				i++
			}
		}
	}
	return false
}

func helpRequested(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--help" || arg == "-h":
			return true
		case strings.HasPrefix(arg, "--help="):
			value := strings.TrimPrefix(arg, "--help=")
			if value != "false" && value != "0" {
				return true
			}
		case arg == "help":
			return true
		case cliFlagTakesValue(arg):
			i++
		case arg == "--":
			return false
		}
	}
	return false
}

func cliCommandWords(args []string) []string {
	words := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			// Cobra stops subcommand lookup at --, but help takes its target arguments after it.
			if len(words) > 0 && words[0] == "help" {
				words = append(words, args[i+1:]...)
			}
			return words
		case cliFlagTakesValue(arg):
			i++
		case strings.HasPrefix(arg, "-"):
		default:
			words = append(words, arg)
		}
	}
	return words
}

func cliHelpTargetError(args []string) (string, bool) {
	words := cliCommandWords(args)
	if len(words) == 0 || words[0] != "help" {
		return "", false
	}
	target := words[1:]
	switch strings.Join(target, " ") {
	case "", "help", "serve", "migrate", "project", "project add", "stats", "stats origins", "version":
		return "", false
	}
	return fmt.Sprintf("invalid command-line arguments: unknown command %q after help", strings.Join(target, " ")), true
}

func cliFlagTakesValue(arg string) bool {
	if strings.Contains(arg, "=") {
		return false
	}
	switch arg {
	case "--config", "--target", "--project", "--from", "--to", "--format", "--table":
		return true
	}
	return false
}
