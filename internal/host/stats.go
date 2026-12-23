package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/vislake/speed/pkg/config"

	"github.com/wangzw/devflow/internal/stats"
)

const (
	cliStatsFormatTable   = "table"
	cliStatsFormatJSON    = "json"
	cliStatsFormatCSV     = "csv"
	cliStatsDefaultFormat = cliStatsFormatTable
	cliStatsDefaultTable  = "units"
)

var cliStatsTables = []string{"units", "summary", "sessions"}

type cliStatsParams struct {
	Project string `config:"project"`
	From    string `config:"from"`
	To      string `config:"to"`
	Format  string `config:"format"`
	Table   string `config:"table"`
	Config  string `config:"config"`
}

type cliStatsOriginsParams struct {
	Project string `config:"project"`
	From    string `config:"from"`
	To      string `config:"to"`
	Format  string `config:"format"`
	Config  string `config:"config"`
}

func cliStatsItems(withTable bool) map[string]config.Item {
	items := map[string]config.Item{
		"project": {
			Origins:     config.OriginFlag,
			FlagName:    "project",
			Placeholder: "NAME",
			Description: "Full name of the project",
			Required:    true,
		},
		"from": {
			Origins:     config.OriginFlag,
			FlagName:    "from",
			Placeholder: "DATE",
			Description: "First local date in YYYY-MM-DD",
		},
		"to": {
			Origins:     config.OriginFlag,
			FlagName:    "to",
			Placeholder: "DATE",
			Description: "Last local date in YYYY-MM-DD",
		},
		"format": {
			Origins:     config.OriginFlag,
			FlagName:    "format",
			Placeholder: "FORMAT",
			Description: "Output format: table, json or csv",
		},
		"config": {
			Origins:     config.OriginFlag,
			FlagName:    "config",
			Placeholder: "FILE",
			Description: "Path of the configuration file",
		},
	}
	if withTable {
		items["table"] = config.Item{
			Origins:     config.OriginFlag,
			FlagName:    "table",
			Placeholder: "TABLE",
			Description: "CSV table to print: units, summary or sessions",
		}
	}
	return items
}

func addStatsCommands(root *config.Command, state *cliState, stdout io.Writer, args []string, originsTree bool) {
	if originsTree {
		addStatsOriginsCommands(root, state, stdout, args)
		return
	}
	addStatsClientCommand(root, state, stdout, args)
}

func addStatsClientCommand(root *config.Command, state *cliState, stdout io.Writer, args []string) {
	command := root.Sub("stats")
	command.Client(config.ClientSpec{
		Short:  "Show statistics for a project and date range",
		Long:   "Fetch and print the statistics of a project for a date range from the running devflow service.",
		Params: &cliStatsParams{Format: cliStatsDefaultFormat, Table: cliStatsDefaultTable, Config: cliDefaultConfigPath},
		Items:  cliStatsItems(true),
	}, func(ctx context.Context, in config.Invocation) error {
		state.acted = true
		return runStats(ctx, in, args, stdout)
	})
}

func addStatsOriginsCommands(root *config.Command, state *cliState, stdout io.Writer, args []string) {
	statsCommand := root.Sub("stats")
	statsCommand.Describe("Show statistics for a project and date range",
		"Show statistics for a project and date range, including defect origins for landed bug-fix units.")
	origins := statsCommand.Sub("origins")
	origins.Client(config.ClientSpec{
		Short:  "Show defect origins for landed bug-fix units",
		Long:   "Fetch and print the defect origins of landed bug-fix units of a project for a date range from the running devflow service.",
		Params: &cliStatsOriginsParams{Format: cliStatsDefaultFormat, Config: cliDefaultConfigPath},
		Items:  cliStatsItems(false),
	}, func(ctx context.Context, in config.Invocation) error {
		state.acted = true
		return runStatsOrigins(ctx, in, args, stdout)
	})
}

func cliStatsOriginsSelection(args []string) bool {
	words := cliCommandWords(args)
	switch {
	case len(words) >= 2 && words[0] == "stats" && words[1] == "origins":
		return true
	case len(words) >= 3 && words[0] == "help" && words[1] == "stats" && words[2] == "origins":
		return true
	}
	return false
}

func runStats(ctx context.Context, in config.Invocation, args []string, stdout io.Writer) error {
	var opts cliStatsParams
	if err := in.Decode(&opts); err != nil {
		return statsDecodeError(err)
	}
	if err := validateStatsQuery(args, opts.Project, opts.From, opts.To, opts.Format); err != nil {
		return err
	}
	if cliFlagPresent(args, "table") {
		if opts.Format != cliStatsFormatCSV {
			return &cliError{code: cliExitUsage, message: statsTableMisuseMessage(opts.Table)}
		}
		if !validStatsTable(opts.Table) {
			return &cliError{code: cliExitUsage, message: fmt.Sprintf("--table must be units, summary or sessions (current value %q)", opts.Table)}
		}
	}
	if err := validateStatsConfigPath(opts.Config); err != nil {
		return err
	}
	cfg, err := loadStatsConfig(opts.Config)
	if err != nil {
		return err
	}
	body, err := getStats(ctx, cfg.Address, opts.Project, opts.From, opts.To)
	if err != nil {
		return serviceFailure(err)
	}
	switch opts.Format {
	case cliStatsFormatJSON:
		return writeStatsOutput(stdout, "stats", func(w io.Writer) error {
			return writeStatsBytes(w, body)
		})
	case cliStatsFormatTable:
		report, err := decodeStatsReport(body)
		if err != nil {
			return &cliError{code: cliExitRuntime, message: fmt.Sprintf("cannot decode stats response: %v", err)}
		}
		return writeStatsOutput(stdout, "stats", func(w io.Writer) error {
			return stats.RenderTable(w, report)
		})
	case cliStatsFormatCSV:
		report, err := decodeStatsReport(body)
		if err != nil {
			return &cliError{code: cliExitRuntime, message: fmt.Sprintf("cannot decode stats response: %v", err)}
		}
		return writeStatsOutput(stdout, "stats", func(w io.Writer) error {
			return stats.RenderCSV(w, report, opts.Table)
		})
	}
	return &cliError{code: cliExitUsage, message: fmt.Sprintf("--format must be table, json or csv (current value %q)", opts.Format)}
}

func runStatsOrigins(ctx context.Context, in config.Invocation, args []string, stdout io.Writer) error {
	var opts cliStatsOriginsParams
	if err := in.Decode(&opts); err != nil {
		return statsDecodeError(err)
	}
	if err := validateStatsQuery(args, opts.Project, opts.From, opts.To, opts.Format); err != nil {
		return err
	}
	if cliFlagPresent(args, "table") {
		return &cliError{code: cliExitUsage, message: statsTableMisuseMessage(cliFlagLastValue(args, "table"))}
	}
	if err := validateStatsConfigPath(opts.Config); err != nil {
		return err
	}
	cfg, err := loadStatsConfig(opts.Config)
	if err != nil {
		return err
	}
	body, err := getStatsOrigins(ctx, cfg.Address, opts.Project, opts.From, opts.To)
	if err != nil {
		return serviceFailure(err)
	}
	switch opts.Format {
	case cliStatsFormatJSON:
		return writeStatsOutput(stdout, "defect origins", func(w io.Writer) error {
			return writeStatsBytes(w, body)
		})
	case cliStatsFormatTable:
		report, err := decodeOriginsReport(body)
		if err != nil {
			return &cliError{code: cliExitRuntime, message: fmt.Sprintf("cannot decode defect origins response: %v", err)}
		}
		return writeStatsOutput(stdout, "defect origins", func(w io.Writer) error {
			return stats.RenderOriginsTable(w, report)
		})
	case cliStatsFormatCSV:
		report, err := decodeOriginsReport(body)
		if err != nil {
			return &cliError{code: cliExitRuntime, message: fmt.Sprintf("cannot decode defect origins response: %v", err)}
		}
		return writeStatsOutput(stdout, "defect origins", func(w io.Writer) error {
			return stats.RenderOriginsCSV(w, report)
		})
	}
	return &cliError{code: cliExitUsage, message: fmt.Sprintf("--format must be table, json or csv (current value %q)", opts.Format)}
}

func statsDecodeError(err error) error {
	if errors.Is(err, config.ErrMissingRequired) {
		return &cliError{code: cliExitUsage, message: `--project is required (current value "")`}
	}
	return &cliError{code: cliExitUsage, message: "invalid command-line arguments: " + err.Error()}
}

func validateStatsQuery(args []string, project, from, to, format string) error {
	if project == "" {
		return &cliError{code: cliExitUsage, message: `--project must not be empty (current value "")`}
	}
	if cliFlagPresent(args, "from") && !validStatsDate(from) {
		return &cliError{code: cliExitUsage, message: fmt.Sprintf("--from must be a valid YYYY-MM-DD date (current value %q)", from)}
	}
	if cliFlagPresent(args, "to") && !validStatsDate(to) {
		return &cliError{code: cliExitUsage, message: fmt.Sprintf("--to must be a valid YYYY-MM-DD date (current value %q)", to)}
	}
	switch format {
	case cliStatsFormatTable, cliStatsFormatJSON, cliStatsFormatCSV:
		return nil
	default:
		return &cliError{code: cliExitUsage, message: fmt.Sprintf("--format must be table, json or csv (current value %q)", format)}
	}
}

func validStatsDate(value string) bool {
	if len(value) != 10 {
		return false
	}
	for i, r := range value {
		if i == 4 || i == 7 {
			if r != '-' {
				return false
			}
			continue
		}
		if r < '0' || r > '9' {
			return false
		}
	}
	_, err := time.Parse("2006-01-02", value)
	return err == nil
}

func validStatsTable(table string) bool {
	for _, allowed := range cliStatsTables {
		if table == allowed {
			return true
		}
	}
	return false
}

func statsTableMisuseMessage(value string) string {
	return fmt.Sprintf("--table is only allowed with --format csv on stats (current value %q)", value)
}

func validateStatsConfigPath(path string) error {
	if path == "" {
		return &cliError{code: cliExitUsage, message: `--config must not be empty (current value "")`}
	}
	return nil
}

func loadStatsConfig(path string) (Config, error) {
	cfg, err := LoadConfig(path)
	if err != nil {
		return Config{}, &cliError{code: cliExitUsage, message: fmt.Sprintf("--config %q: %v", path, err)}
	}
	return cfg, nil
}

func decodeStatsReport(body []byte) (stats.Report, error) {
	var report stats.Report
	err := json.Unmarshal(body, &report)
	return report, err
}

func decodeOriginsReport(body []byte) (stats.OriginsReport, error) {
	var report stats.OriginsReport
	err := json.Unmarshal(body, &report)
	return report, err
}

func writeStatsBytes(w io.Writer, body []byte) error {
	n, err := w.Write(body)
	if err != nil {
		return err
	}
	if n != len(body) {
		return io.ErrShortWrite
	}
	return nil
}

func writeStatsOutput(stdout io.Writer, label string, render func(io.Writer) error) error {
	if err := render(stdout); err != nil {
		return &cliError{code: cliExitRuntime, message: fmt.Sprintf("cannot write %s output: %v", label, err)}
	}
	return nil
}

func scanCLIFlag(args []string, name string) (value string, present bool) {
	flag := "--" + name
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		switch {
		case arg == flag:
			present = true
			if i+1 < len(args) {
				value = args[i+1]
				i++
			} else {
				value = ""
			}
		case strings.HasPrefix(arg, flag+"="):
			present = true
			value = strings.TrimPrefix(arg, flag+"=")
		case cliFlagTakesValue(arg):
			if i+1 < len(args) {
				i++
			}
		}
	}
	return value, present
}

func cliFlagPresent(args []string, name string) bool {
	_, present := scanCLIFlag(args, name)
	return present
}

func cliFlagLastValue(args []string, name string) string {
	value, _ := scanCLIFlag(args, name)
	return value
}

func cliStatsArgumentError(args []string, err error) (string, bool) {
	if cliStatsOriginsSelection(args) && cliFlagPresent(args, "table") &&
		errors.Is(err, config.ErrUnknownKey) && cliStatsOriginsUnknownFlag(args) == "table" {
		return statsTableMisuseMessage(cliFlagLastValue(args, "table")), true
	}
	if !errors.Is(err, config.ErrMalformedCommandLine) || cliStatsMalformedFlagSyntax(args) {
		return "", false
	}
	path, extras, ok := cliStatsPositionalExtras(args)
	if !ok {
		return "", false
	}
	quoted := make([]string, len(extras))
	for i, extra := range extras {
		quoted[i] = fmt.Sprintf("%q", extra)
	}
	return fmt.Sprintf("invalid command-line arguments: %s takes no positional arguments (current value %s)",
		path, strings.Join(quoted, ", ")), true
}

func cliStatsOriginsUnknownFlag(args []string) string {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return ""
		}
		name, _, hasValue := strings.Cut(arg, "=")
		if strings.HasPrefix(name, "--") && len(name) > 2 {
			flag := strings.TrimPrefix(name, "--")
			switch flag {
			case "project", "from", "to", "format", "config", "help":
				if !hasValue && cliFlagTakesValue(arg) && i+1 < len(args) {
					i++
				}
				continue
			}
			return flag
		}
		switch {
		case arg == "-h":
		case strings.HasPrefix(arg, "-") && arg != "-":
			return arg
		}
	}
	return ""
}

func cliStatsMalformedFlagSyntax(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return false
		}
		if strings.HasPrefix(arg, "---") || strings.HasPrefix(arg, "--=") {
			return true
		}
		if cliFlagTakesValue(arg) {
			if i+1 >= len(args) {
				return true
			}
			i++
		}
	}
	return false
}

func cliStatsPositionalExtras(args []string) (string, []string, bool) {
	words := make([]string, 0, len(args))
	var afterDash []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			afterDash = args[i+1:]
			break
		}
		switch {
		case cliFlagTakesValue(arg):
			i++
		case strings.HasPrefix(arg, "-"):
		default:
			words = append(words, arg)
		}
	}
	var path string
	var extras []string
	switch {
	case len(words) >= 2 && words[0] == "stats" && words[1] == "origins":
		path = "devflow stats origins"
		extras = words[2:]
	case len(words) >= 1 && words[0] == "stats":
		path = "devflow stats"
		extras = words[1:]
	default:
		return "", nil, false
	}
	extras = append(extras, afterDash...)
	if len(extras) == 0 {
		return "", nil, false
	}
	return path, extras, true
}
