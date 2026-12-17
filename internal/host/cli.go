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

type cliProjectAddParams struct {
	Path   string `config:"path"`
	Target string `config:"target"`
	Config string `config:"config"`
}

type cliVersionParams struct{}

func addCommands(root *config.Command, state *cliState, stdout io.Writer, args []string) {
	root.Describe("本机的 devflow 服务", "为 Claude Code 会话记账、通知和对账的本机服务。")
	addServeCommand(root, state)
	addProjectCommand(root, state, stdout, args)
	addVersionCommand(root, state, stdout)
}

func addServeCommand(root *config.Command, state *cliState) {
	serve := root.Sub("serve")
	serve.Client(config.ClientSpec{
		Short:  "读取并校验配置（还不会启动服务）",
		Long:   "读取并校验配置文件。这个版本通过校验后以退出码 1 结束，还不启动服务。",
		Params: &cliServeParams{Config: cliDefaultConfigPath},
		Items: map[string]config.Item{
			"config": {
				Origins:     config.OriginFlag,
				FlagName:    "config",
				Placeholder: "FILE",
				Description: "配置文件路径",
			},
		},
	}, func(_ context.Context, in config.Invocation) error {
		state.acted = true
		var opts cliServeParams
		if err := in.Decode(&opts); err != nil {
			return &cliError{code: cliExitUsage, message: "命令行参数不合法：" + err.Error()}
		}
		if opts.Config == "" {
			return &cliError{code: cliExitUsage, message: "参数 --config 不能为空"}
		}
		if _, err := LoadConfig(opts.Config); err != nil {
			return &cliError{code: cliExitUsage, message: err.Error()}
		}
		return &cliError{code: cliExitRuntime, message: "这个版本还不能启动服务"}
	})
}

func addProjectCommand(root *config.Command, state *cliState, stdout io.Writer, args []string) {
	project := root.Sub("project")
	project.Describe("管理登记的项目", "登记和管理 devflow 服务里的项目。")
	add := project.Sub("add")
	add.Client(config.ClientSpec{
		Short:  "登记或更新一个项目",
		Long:   "登记或更新一个项目，输出项目名和目标分支。",
		Params: &cliProjectAddParams{Config: cliDefaultConfigPath},
		Items: map[string]config.Item{
			"target": {
				Origins:     config.OriginFlag,
				FlagName:    "target",
				Placeholder: "BRANCH",
				Description: "目标分支",
			},
			"config": {
				Origins:     config.OriginFlag,
				FlagName:    "config",
				Placeholder: "FILE",
				Description: "配置文件路径",
			},
		},
		Args: []config.Arg{{Path: "path", Name: "PATH", Required: true}},
	}, func(ctx context.Context, in config.Invocation) error {
		state.acted = true
		var opts cliProjectAddParams
		if err := in.Decode(&opts); err != nil {
			if errors.Is(err, config.ErrMissingRequired) {
				return &cliError{code: cliExitUsage, message: "缺少项目路径：" + err.Error()}
			}
			return &cliError{code: cliExitUsage, message: "命令行参数不合法：" + err.Error()}
		}
		if opts.Path == "" {
			return &cliError{code: cliExitUsage, message: "项目路径不能为空"}
		}
		if flagGivenEmpty(args, "target") {
			return &cliError{code: cliExitUsage, message: "参数 --target 不能为空"}
		}
		if opts.Config == "" {
			return &cliError{code: cliExitUsage, message: "参数 --config 不能为空"}
		}
		absolute, err := filepath.Abs(opts.Path)
		if err != nil {
			return &cliError{code: cliExitRuntime, message: fmt.Sprintf("无法把项目路径 %q 变成绝对路径：%v", opts.Path, err)}
		}
		cfg, err := LoadConfig(opts.Config)
		if err != nil {
			return &cliError{code: cliExitUsage, message: err.Error()}
		}
		name, target, err := addProject(ctx, cfg.Address, absolute, opts.Target)
		if err != nil {
			return projectAddFailure(err)
		}
		if _, err := fmt.Fprintf(stdout, "已登记项目 %s，目标分支 %s\n", name, target); err != nil {
			return &cliError{code: cliExitRuntime, message: fmt.Sprintf("写出登记结果失败：%v", err)}
		}
		return nil
	})
}

func addVersionCommand(root *config.Command, state *cliState, stdout io.Writer) {
	command := root.Sub("version")
	command.Client(config.ClientSpec{
		Short:  "输出版本号",
		Long:   "输出版本号，恰好一行，不带别的文字。",
		Params: &cliVersionParams{},
	}, func(_ context.Context, _ config.Invocation) error {
		state.acted = true
		if _, err := fmt.Fprintln(stdout, versionString()); err != nil {
			return &cliError{code: cliExitRuntime, message: fmt.Sprintf("写出程序版本失败：%v", err)}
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
		return &cliError{code: cliExitUsage, message: fmt.Sprintf("命令行参数不合法：不认识的命令 %q", words[0])}
	}
	return nil
}

func cliFailure(err error) (int, string) {
	var cliErr *cliError
	if errors.As(err, &cliErr) {
		return cliErr.code, cliErr.message
	}
	return cliExitUsage, "命令行参数不合法：" + err.Error()
}

func projectAddFailure(err error) error {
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
			return "服务返回了错误：" + appErr.Detail
		}
		return fmt.Sprintf("服务返回了错误：%s", appErr.Code)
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
		case arg == "--config" || arg == "--target":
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
			words = append(words, args[i+1:]...)
			return words
		case arg == "--config" || arg == "--target":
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
	case "", "help", "serve", "project", "project add", "version":
		return "", false
	}
	return fmt.Sprintf("命令行参数不合法：help 后面是不认识的命令 %q", strings.Join(target, " ")), true
}
