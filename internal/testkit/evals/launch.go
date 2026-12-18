package evals

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	launchPrimingPrompt = "请只回复一句话，不要调用任何工具。"
	launchPrimingReply  = "好的。"
	launchPrimeTimeout  = 2 * time.Minute
)

func init() {
	registerProgram(sessionWrapperProgram, launchRunWrapper)
}

func launchRunWrapper() int {
	args := os.Args[1:]
	forwarded, opening, err := launchStripWrapperArgs(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "evals claude wrapper: %v\n", err)
		return 2
	}
	configDir := os.Getenv("CLAUDE_CONFIG_DIR")
	if configDir == "" {
		fmt.Fprintln(os.Stderr, "evals claude wrapper: CLAUDE_CONFIG_DIR is not set")
		return 2
	}
	extraConfig := filepath.Join(configDir, sessionMergeTrainMCPFile)
	configRoot, err := os.OpenRoot(configDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "evals claude wrapper: opening CLAUDE_CONFIG_DIR: %v\n", err)
		return 2
	}
	info, err := configRoot.Stat(sessionMergeTrainMCPFile)
	_ = configRoot.Close()
	if err != nil || info.IsDir() {
		if err == nil {
			err = errors.New("is a directory")
		}
		fmt.Fprintf(os.Stderr, "evals claude wrapper: merge-train MCP config %s: %v\n", extraConfig, err)
		return 2
	}
	forwarded, err = launchAppendMCPConfig(forwarded, extraConfig)
	if err != nil {
		fmt.Fprintf(os.Stderr, "evals claude wrapper: %v\n", err)
		return 2
	}
	target, err := launchWrapperTarget(configDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "evals claude wrapper: %v\n", err)
		return 2
	}
	code, err := launchRunWrapped(target, forwarded, opening)
	if err != nil {
		fmt.Fprintf(os.Stderr, "evals claude wrapper: %v\n", err)
		return 1
	}
	return code
}

func launchStripWrapperArgs(args []string) ([]string, string, error) {
	if len(args) < 2 || args[len(args)-2] != "--" {
		return nil, "", errors.New("arguments do not end with -- and the opening prompt")
	}
	opening := args[len(args)-1]
	if opening == "" {
		return nil, "", errors.New("opening prompt is empty")
	}
	return append([]string(nil), args[:len(args)-2]...), opening, nil
}

func launchAppendMCPConfig(args []string, extra string) ([]string, error) {
	for i := 0; i < len(args); i++ {
		if args[i] != "--mcp-config" {
			continue
		}
		j := i + 1
		for j < len(args) && !strings.HasPrefix(args[j], "-") {
			j++
		}
		if j == i+1 {
			return nil, errors.New("--mcp-config has no value")
		}
		out := make([]string, 0, len(args)+1)
		out = append(out, args[:j]...)
		out = append(out, extra)
		out = append(out, args[j:]...)
		return out, nil
	}
	return nil, errors.New("--mcp-config is missing")
}

func launchWrapperTarget(configDir string) (string, error) {
	targetFile := filepath.Join(configDir, sessionClaudeTargetFile)
	root, err := os.OpenRoot(configDir)
	if err != nil {
		return "", fmt.Errorf("opening config directory for claude target: %w", err)
	}
	data, readErr := root.ReadFile(sessionClaudeTargetFile)
	_ = root.Close()
	if readErr != nil {
		return "", fmt.Errorf("reading claude target file %s: %w", targetFile, readErr)
	}
	target := strings.TrimSpace(string(data))
	if target == "" {
		return "", fmt.Errorf("claude target file %s is empty", targetFile)
	}
	return target, nil
}

func launchRunWrapped(target string, args []string, opening string) (int, error) {
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return 0, fmt.Errorf("creating stdin pipe: %w", err)
	}
	cmd := sessionExecCmd(target, args...)
	cmd.Stdin = stdinR
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if startErr := cmd.Start(); startErr != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		return 0, fmt.Errorf("starting claude: %w", startErr)
	}
	_ = stdinR.Close()
	line, err := sessionUserStreamLine(opening)
	if err == nil {
		_, err = stdinW.Write(line)
	}
	var forwardErr error
	var copyDone chan error
	if err == nil {
		copyDone = make(chan error, 1)
		go func() {
			_, copyErr := io.Copy(stdinW, os.Stdin)
			closeErr := stdinW.Close()
			if copyErr == nil {
				copyErr = closeErr
			}
			copyDone <- copyErr
		}()
	} else {
		_ = stdinW.Close()
	}
	waitErr := cmd.Wait()
	if copyDone != nil {
		select {
		case forwardErr = <-copyDone:
		default:
		}
	}
	if err != nil {
		return 0, fmt.Errorf("forwarding input: %w", err)
	}
	if forwardErr != nil {
		return 0, fmt.Errorf("forwarding input: %w", forwardErr)
	}
	if waitErr == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		if code := exitErr.ExitCode(); code >= 0 {
			return code, nil
		}
		return 1, nil
	}
	return 0, waitErr
}

func launchPrimeSession(opts *LaunchOptions, fullName string) (string, error) {
	exe, err := launchPrimeExecutable(opts)
	if err != nil {
		return "", err
	}
	env, err := sessionEnvironment(opts)
	if err != nil {
		return "", err
	}
	args := []string{
		"--print",
		"--verbose",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--name", fullName,
		"--model", opts.Model,
		"--max-budget-usd", sessionFormatBudget(sessionEffectiveBudget(opts)),
		"--permission-mode", "dontAsk",
		"--permission-prompts", "none",
		"--tools", "",
	}
	line, err := sessionUserStreamLine(launchPrimingPrompt)
	if err != nil {
		return "", err
	}
	var stdout, stderr bytes.Buffer
	cmd := sessionExecCmd(exe, args...)
	cmd.Dir = opts.CloneDir
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(line)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if startErr := cmd.Start(); startErr != nil {
		return "", fmt.Errorf("evals: starting session priming: %w", startErr)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-done:
	case <-time.After(launchPrimeTimeout):
		_ = sessionSignalGroup(cmd.Process, syscall.SIGTERM)
		select {
		case waitErr = <-done:
		case <-time.After(sessionKillGrace):
			_ = sessionSignalGroup(cmd.Process, syscall.SIGKILL)
			waitErr = <-done
		}
		if waitErr != nil {
			return "", fmt.Errorf("evals: priming session timed out after %s: %w", launchPrimeTimeout, waitErr)
		}
		return "", fmt.Errorf("evals: priming session timed out after %s", launchPrimeTimeout)
	}
	if waitErr != nil {
		return "", fmt.Errorf("evals: priming session failed: %w: %s", waitErr, strings.TrimSpace(stderr.String()))
	}
	sessionID, reply, err := launchParsePrimingOutput(stdout.Bytes())
	if err != nil {
		return "", err
	}
	if reply == "" {
		return "", errors.New("evals: priming session did not reply with a sentence")
	}
	return sessionID, nil
}

func launchPrimeExecutable(opts *LaunchOptions) (string, error) {
	if opts.Real {
		return sessionResolveClaudePath(opts)
	}
	fake, _, err := sessionEnsureHelpers(opts)
	if err != nil {
		return "", err
	}
	return fake, nil
}
