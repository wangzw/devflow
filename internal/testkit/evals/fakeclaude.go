package evals

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	fakePollInterval   = 10 * time.Millisecond
	fakeDefaultTimeout = 60 * time.Second
	fakeResultDuration = 1500
	fakeResultCostUSD  = 0.0123
	fakePeerBegin      = "<<<EVALS-PEER-MESSAGE"
	fakePeerEnd        = "EVALS-PEER-MESSAGE>>>"
	fakeModePriming    = "priming"
)

var (
	fakeDemoMu   sync.RWMutex
	fakeDemos    = map[string]func(Demo){}
	fakeConfigMu sync.Mutex

	fakeLaunchMu    sync.RWMutex
	fakeLaunchState *fakeLaunchInfo

	fakeSequence atomic.Uint64
)

type fakeLaunchInfo struct {
	Args      []string
	Env       map[string]string
	Mode      string
	Name      string
	Scenario  string
	SessionID string
	Suffix    string
	CloneDir  string
	ConfigDir string
	Model     string
	Tools     []string
}

type fakeConfig struct {
	Scenario string                       `json:"scenario"`
	Suffix   string                       `json:"suffix"`
	Sessions map[string]fakeConfigSession `json:"sessions"`
}

type fakeConfigSession struct {
	Kind    string `json:"kind"`
	Clone   string `json:"clone,omitempty"`
	Project string `json:"project,omitempty"`
}

type fakeClaudeArgs struct {
	Print              bool
	Verbose            bool
	ReplayUserMessages bool
	InputFormat        string
	OutputFormat       string
	Model              string
	MaxBudget          string
	PermissionMode     string
	PermissionPrompts  string
	Name               string
	Resume             string
	SessionID          string
	AppendSystemPrompt string
	Tools              []string
	AllowedTools       []string
	MCPConfigs         []string
	Settings           []string
	Positional         []string
	Raw                []string
}

type fakeStreamOutput struct {
	mu  sync.Mutex
	bw  *bufio.Writer
	enc *json.Encoder
}

type fakeInput struct {
	from     string
	fullFrom string
	text     string
	peer     bool
}

type fakeInputQueue struct {
	mu          sync.Mutex
	cond        *sync.Cond
	items       []fakeInput
	stdinClosed bool
	done        bool
}

type fakeMailbox struct {
	configDir string
	fullName  string
	mu        sync.Mutex
	seen      map[string]bool
}

type fakeClaudeRuntime struct {
	args      fakeClaudeArgs
	fullName  string
	sessionID string
	suffix    string
	cloneDir  string
	configDir string
	gateDir   string
	out       *fakeStreamOutput
	queue     *fakeInputQueue
	stdinDone <-chan struct{}
	mailbox   *fakeMailbox

	mcp            map[string]mcpServerConfig
	mcpMu          sync.Mutex
	mcpSessions    map[string]*mcpsdk.ClientSession
	mcpSchemaKnown map[string]bool
	mcpSchemas     map[string]fakeToolSchema

	cronMu    sync.Mutex
	crons     map[string]map[string]any
	cronOrder []string
	cronSeq   int

	idMu    sync.Mutex
	msgSeq  int
	toolSeq int

	refMu       sync.Mutex
	workflowSeq int
	subagentSeq int
}

type fakeToolSchema struct {
	hasBody    bool
	topFields  map[string]bool
	bodyFields map[string]bool
}

type fakePreparedCall struct {
	ctx       context.Context
	cancel    context.CancelFunc
	session   *mcpsdk.ClientSession
	arguments json.RawMessage
}

// RegisterFakeDemo registers the demonstration the fake claude runs for
// scenario. It panics when name is empty, demo is nil or name is already
// registered.
func RegisterFakeDemo(name string, demo func(Demo)) {
	if name == "" || demo == nil {
		panic("evals: invalid fake claude demo registration")
	}
	fakeDemoMu.Lock()
	defer fakeDemoMu.Unlock()
	if _, exists := fakeDemos[name]; exists {
		panic("evals: duplicate fake claude demo " + name)
	}
	fakeDemos[name] = demo
}

func init() {
	registerProgram(sessionFakeClaudeProgram, runFakeClaudeProgram)
}

func lookupFakeDemo(name string) func(Demo) {
	fakeDemoMu.RLock()
	defer fakeDemoMu.RUnlock()
	return fakeDemos[name]
}

func setCurrentFakeLaunch(info fakeLaunchInfo) {
	copied := info
	copied.Args = append([]string(nil), info.Args...)
	copied.Tools = append([]string(nil), info.Tools...)
	copied.Env = make(map[string]string, len(info.Env))
	for k, v := range info.Env {
		copied.Env[k] = v
	}
	fakeLaunchMu.Lock()
	fakeLaunchState = &copied
	fakeLaunchMu.Unlock()
}

func currentFakeLaunch() fakeLaunchInfo {
	fakeLaunchMu.RLock()
	defer fakeLaunchMu.RUnlock()
	if fakeLaunchState == nil {
		return fakeLaunchInfo{}
	}
	info := *fakeLaunchState
	info.Args = append([]string(nil), info.Args...)
	info.Tools = append([]string(nil), info.Tools...)
	originalEnv := info.Env
	info.Env = make(map[string]string, len(originalEnv))
	for k, v := range originalEnv {
		info.Env[k] = v
	}
	return info
}

func runFakeClaudeProgram() int {
	args, err := parseFakeClaudeArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "evals fake claude: %v\n", err)
		return 2
	}
	configDir := os.Getenv("CLAUDE_CONFIG_DIR")
	config, err := readFakeConfig(configDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "evals fake claude: %v\n", err)
		return 2
	}
	fullName, err := fakeSessionName(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "evals fake claude: %v\n", err)
		return 2
	}
	entry, hasEntry := config.Sessions[fullName]
	var entryPtr *fakeConfigSession
	if hasEntry {
		entryCopy := entry
		entryPtr = &entryCopy
	}
	mode := fakeMode(args, entryPtr)
	if fullName == "" {
		fullName = "session"
	}
	sessionID := args.SessionID
	if sessionID == "" {
		sessionID = args.Resume
	}
	if sessionID == "" {
		sessionID = newFakeSessionID(fullName)
	}
	cloneDir, err := fakeCloneDir(entryPtr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "evals fake claude: %v\n", err)
		return 2
	}
	env := fakeEnvironmentMap()
	info := fakeLaunchInfo{
		Args:      args.Raw,
		Env:       env,
		Mode:      mode,
		Name:      fullName,
		Scenario:  config.Scenario,
		SessionID: sessionID,
		Suffix:    config.Suffix,
		CloneDir:  cloneDir,
		ConfigDir: configDir,
		Model:     args.Model,
		Tools:     args.Tools,
	}
	setCurrentFakeLaunch(info)
	out := newFakeStreamOutput(os.Stdout)

	switch mode {
	case fakeModePriming:
		return runFakePriming(fullName, sessionID, args, cloneDir, out)
	case sessionRolePeer:
		return runFakePeer(fullName, sessionID, config.Suffix, cloneDir, args, out)
	default:
		return runFakeTested(fullName, sessionID, config.Suffix, cloneDir, configDir, args, config, entryPtr, env, out)
	}
}

func parseFakeClaudeArgs(args []string) (fakeClaudeArgs, error) {
	var out fakeClaudeArgs
	out.Raw = append([]string(nil), args...)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			out.Positional = append(out.Positional, args[i+1:]...)
			break
		}
		if arg == "" || !strings.HasPrefix(arg, "-") || arg == "-" {
			out.Positional = append(out.Positional, arg)
			continue
		}
		name, inline, hasEq := cutFakeFlag(arg)
		switch name {
		case "--print", "-p":
			out.Print = true
		case "--verbose":
			out.Verbose = true
		case "--replay-user-messages":
			out.ReplayUserMessages = true
		case "--fork-session", "--help", "-h", "--version", "-v":
		case "--input-format", "--output-format", "--model", "--max-budget-usd",
			"--permission-mode", "--permission-prompts", "--append-system-prompt",
			"--system-prompt", "--session-id":
			value, next, err := takeFakeValue(args, i, inline, hasEq, name)
			if err != nil {
				return out, err
			}
			i = next
			switch name {
			case "--input-format":
				out.InputFormat = value
			case "--output-format":
				out.OutputFormat = value
			case "--model":
				out.Model = value
			case "--max-budget-usd":
				out.MaxBudget = value
			case "--permission-mode":
				out.PermissionMode = value
			case "--permission-prompts":
				out.PermissionPrompts = value
			case "--append-system-prompt":
				out.AppendSystemPrompt = value
			case "--session-id":
				out.SessionID = value
			}
		case "--name", "-n":
			value, next, err := takeFakeValue(args, i, inline, hasEq, name)
			if err != nil {
				return out, err
			}
			i = next
			out.Name = value
		case "--resume", "-r":
			if hasEq {
				out.Resume = inline
			} else if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				out.Resume = args[i]
			}
		case "--settings":
			value, next, err := takeFakeValue(args, i, inline, hasEq, name)
			if err != nil {
				return out, err
			}
			i = next
			out.Settings = append(out.Settings, value)
		case "--mcp-config":
			values, next := takeFakeMulti(args, i, inline, hasEq)
			i = next
			out.MCPConfigs = append(out.MCPConfigs, values...)
		case "--tools":
			values, next := takeFakeMulti(args, i, inline, hasEq)
			i = next
			out.Tools = append(out.Tools, values...)
		case "--allowedTools", "--allowed-tools":
			values, next := takeFakeMulti(args, i, inline, hasEq)
			i = next
			out.AllowedTools = append(out.AllowedTools, values...)
		case "--disallowedTools", "--disallowed-tools":
			_, next := takeFakeMulti(args, i, inline, hasEq)
			i = next
		}
	}
	return out, nil
}

func cutFakeFlag(arg string) (name, value string, hasValue bool) {
	if idx := strings.IndexByte(arg, '='); idx >= 0 {
		return arg[:idx], arg[idx+1:], true
	}
	return arg, "", false
}

func takeFakeValue(args []string, i int, inline string, hasEq bool, flag string) (string, int, error) {
	if hasEq {
		return inline, i, nil
	}
	if i+1 >= len(args) {
		return "", i, fmt.Errorf("%s has no value", flag)
	}
	return args[i+1], i + 1, nil
}

func takeFakeMulti(args []string, i int, inline string, hasEq bool) ([]string, int) {
	var values []string
	if hasEq {
		values = append(values, inline)
	}
	for i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
		i++
		values = append(values, args[i])
	}
	return values, i
}

func fakeSessionName(args fakeClaudeArgs) (string, error) {
	if args.Name != "" {
		return args.Name, nil
	}
	if args.Resume != "" {
		if name, ok := fakeSessionNameFromID(args.Resume); ok {
			return name, nil
		}
		return "", fmt.Errorf("cannot determine the session name from resume id %q", args.Resume)
	}
	return "", errors.New("no session name or resume id was supplied")
}

func fakeMode(args fakeClaudeArgs, entry *fakeConfigSession) string {
	if entry != nil && entry.Kind == sessionRolePeer {
		return sessionRolePeer
	}
	if len(args.MCPConfigs) > 0 || args.AppendSystemPrompt != "" {
		return sessionRoleTested
	}
	if containsFakeString(args.Tools, "SendMessage") {
		return sessionRolePeer
	}
	return fakeModePriming
}

func containsFakeString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func fakeCloneDir(entry *fakeConfigSession) (string, error) {
	if entry != nil && entry.Clone != "" {
		return entry.Clone, nil
	}
	return os.Getwd()
}

func fakeEnvironmentMap() map[string]string {
	env := make(map[string]string)
	for _, entry := range os.Environ() {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			env[key] = value
		}
	}
	return env
}

func readFakeConfig(configDir string) (fakeConfig, error) {
	var config fakeConfig
	if configDir == "" {
		return config, nil
	}
	data, err := sessionReadFileInDir(configDir, sessionFakeConfigFile)
	if errors.Is(err, os.ErrNotExist) {
		return config, nil
	}
	if err != nil {
		return config, fmt.Errorf("reading fake config: %w", err)
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return config, fmt.Errorf("decoding fake config: %w", err)
	}
	if config.Sessions == nil {
		config.Sessions = map[string]fakeConfigSession{}
	}
	return config, nil
}

func writeFakeSessionEntry(opts *LaunchOptions, fullName, kind string) error {
	if opts.Real {
		return nil
	}
	fakeConfigMu.Lock()
	defer fakeConfigMu.Unlock()
	config, err := readFakeConfig(opts.ConfigDir)
	if err != nil {
		return fmt.Errorf("evals: %w", err)
	}
	if opts.Scenario != "" {
		config.Scenario = opts.Scenario
	}
	config.Suffix = opts.Suffix
	if config.Sessions == nil {
		config.Sessions = map[string]fakeConfigSession{}
	}
	config.Sessions[fullName] = fakeConfigSession{Kind: kind, Clone: opts.CloneDir}
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return fmt.Errorf("evals: encoding fake config: %w", err)
	}
	data = append(data, '\n')
	if err := sessionWriteFile(filepath.Join(opts.ConfigDir, sessionFakeConfigFile), data, 0o600); err != nil {
		return fmt.Errorf("evals: writing fake config: %w", err)
	}
	return nil
}

func newFakeSessionID(name string) string {
	var random [8]byte
	suffix := ""
	if _, err := rand.Read(random[:]); err == nil {
		suffix = hex.EncodeToString(random[:])
	} else {
		suffix = fmt.Sprintf("%016x", time.Now().UnixNano())
	}
	return "evals." + base64.RawURLEncoding.EncodeToString([]byte(name)) + "." + suffix
}

func fakeSessionNameFromID(id string) (string, bool) {
	rest, ok := strings.CutPrefix(id, "evals.")
	if !ok {
		return "", false
	}
	idx := strings.LastIndex(rest, ".")
	if idx < 0 {
		return "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(rest[:idx])
	if err != nil {
		return "", false
	}
	return string(raw), true
}

func fakePeerForwardPrompt(target, text string) string {
	return fmt.Sprintf("请用 SendMessage 工具把下面这段文字原样发给会话 %s。只调用一次 SendMessage，不要改写、不要添加或删除任何字符，也不要调用其他工具。\n\n%s\n%s\n%s\n",
		target, fakePeerBegin, text, fakePeerEnd)
}

func fakeParsePeerForwardPrompt(prompt string) (target, text string, ok bool) {
	const prefix = "请用 SendMessage 工具把下面这段文字原样发给会话 "
	const marker = "。只调用一次 SendMessage"
	rest, found := strings.CutPrefix(prompt, prefix)
	if !found {
		return "", "", false
	}
	idx := strings.Index(rest, marker)
	if idx < 0 {
		return "", "", false
	}
	target = rest[:idx]
	rest = rest[idx:]
	begin := fakePeerBegin + "\n"
	start := strings.Index(rest, begin)
	if start < 0 {
		return "", "", false
	}
	body := rest[start+len(begin):]
	end := strings.LastIndex(body, "\n"+fakePeerEnd)
	if end < 0 {
		return "", "", false
	}
	return target, body[:end], true
}

func newFakeStreamOutput(w io.Writer) *fakeStreamOutput {
	bw := bufio.NewWriter(w)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)
	return &fakeStreamOutput{bw: bw, enc: enc}
}

func (o *fakeStreamOutput) emit(event any) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if object, ok := event.(map[string]any); ok {
		object[streamEmittedAtField] = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if err := o.enc.Encode(event); err != nil {
		return err
	}
	return o.bw.Flush()
}

func (r *fakeClaudeRuntime) emit(event any) {
	if err := r.out.emit(event); err != nil {
		panic(fmt.Sprintf("writing stream-json output: %v", err))
	}
}

func (r *fakeClaudeRuntime) emitInit(model string, tools []string) {
	r.emit(streamInitEvent(r.sessionID, r.fullName, model, r.cloneDir, tools))
}

func (r *fakeClaudeRuntime) emitToolUse(name string, input json.RawMessage) string {
	return r.emitToolUseFor("", name, input)
}

func (r *fakeClaudeRuntime) emitToolUseFor(parent, name string, input json.RawMessage) string {
	r.idMu.Lock()
	r.msgSeq++
	r.toolSeq++
	messageID := fmt.Sprintf("msg_%d", r.msgSeq)
	toolID := fmt.Sprintf("toolu_%d", r.toolSeq)
	r.idMu.Unlock()
	r.emit(streamAssistantToolUseEventFor(r.sessionID, messageID, toolID, name, input, parent))
	return toolID
}

func (r *fakeClaudeRuntime) emitToolResult(toolID, text string, isError bool) {
	r.emitToolResultFor("", toolID, text, isError)
}

func (r *fakeClaudeRuntime) emitToolResultFor(parent, toolID, text string, isError bool) {
	r.emit(streamToolResultEventFor(r.sessionID, toolID, text, isError, parent))
}

func (r *fakeClaudeRuntime) emitText(text string) {
	r.emitTextFor("", text)
}

func (r *fakeClaudeRuntime) emitTextFor(parent, text string) {
	r.idMu.Lock()
	r.msgSeq++
	messageID := fmt.Sprintf("msg_%d", r.msgSeq)
	r.idMu.Unlock()
	r.emit(streamAssistantTextEventFor(r.sessionID, messageID, text, parent))
}

func (r *fakeClaudeRuntime) emitResult(result string) {
	r.emit(streamResultEvent(r.sessionID, result, 1, fakeResultDuration, fakeResultCostUSD))
}

func (r *fakeClaudeRuntime) emitCrossSessionFor(parent, fullFrom, body string) {
	content := fmt.Sprintf("<cross-session-message from=\"%s\" from-name=\"%s\">\n%s\n</cross-session-message>", fullFrom, fullFrom, body)
	r.emit(streamCrossSessionUserEventFor(r.sessionID, content, parent))
}

func newFakeInputQueue() *fakeInputQueue {
	q := &fakeInputQueue{}
	q.cond = sync.NewCond(&q.mu)
	return q
}

func (q *fakeInputQueue) push(item fakeInput) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.done {
		return
	}
	q.items = append(q.items, item)
	q.cond.Broadcast()
}

func (q *fakeInputQueue) closeStdin() {
	q.mu.Lock()
	q.stdinClosed = true
	q.cond.Broadcast()
	q.mu.Unlock()
}

func (q *fakeInputQueue) stop() {
	q.mu.Lock()
	q.done = true
	q.cond.Broadcast()
	q.mu.Unlock()
}

func (q *fakeInputQueue) popBlocking() (fakeInput, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.items) == 0 && !q.stdinClosed && !q.done {
		q.cond.Wait()
	}
	if len(q.items) == 0 {
		return fakeInput{}, false
	}
	item := q.items[0]
	q.items = q.items[1:]
	return item, true
}

func (q *fakeInputQueue) tryPop() (fakeInput, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return fakeInput{}, false
	}
	item := q.items[0]
	q.items = q.items[1:]
	return item, true
}

func startFakeStdinReader(reader io.Reader, queue *fakeInputQueue) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer queue.closeStdin()
		scanner := bufio.NewScanner(reader)
		scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
		for scanner.Scan() {
			if text, ok := fakeExtractStreamUserText(scanner.Bytes()); ok {
				queue.push(fakeInput{from: "user", text: text})
			}
		}
	}()
	return done
}

func newFakeMailbox(configDir, fullName string) *fakeMailbox {
	if configDir == "" {
		return nil
	}
	return &fakeMailbox{
		configDir: configDir,
		fullName:  fullName,
		seen:      map[string]bool{},
	}
}

func (m *fakeMailbox) recipientDir(name string) string {
	return filepath.Join(sessionMailboxDir, sessionEncodeKey(name))
}

func (m *fakeMailbox) send(from, to, text string) error {
	if m == nil {
		return errors.New("mailbox is not configured")
	}
	root, err := os.OpenRoot(m.configDir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	dir := m.recipientDir(to)
	if mkdirErr := root.MkdirAll(dir, 0o700); mkdirErr != nil {
		return mkdirErr
	}
	data, err := json.Marshal(mailboxMessage{From: from, To: to, Text: text})
	if err != nil {
		return err
	}
	seq := fakeSequence.Add(1)
	name := fmt.Sprintf("%020d-%06d-%06d.json", time.Now().UnixNano(), os.Getpid(), seq)
	tmpName := fmt.Sprintf(".tmp-%06d-%06d", os.Getpid(), seq)
	file, err := root.OpenFile(filepath.Join(dir, tmpName), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return root.Rename(filepath.Join(dir, tmpName), filepath.Join(dir, name))
}

func (m *fakeMailbox) poll() []mailboxMessage {
	if m == nil {
		return nil
	}
	root, err := os.OpenRoot(m.configDir)
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()
	dir := m.recipientDir(m.fullName)
	dirFile, err := root.Open(dir)
	if err != nil {
		return nil
	}
	names, err := dirFile.Readdirnames(-1)
	closeErr := dirFile.Close()
	if err != nil || closeErr != nil {
		return nil
	}
	sort.Strings(names)
	var out []mailboxMessage
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, name := range names {
		if m.seen[name] || !strings.HasSuffix(name, ".json") {
			continue
		}
		data, err := root.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var msg mailboxMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		m.seen[name] = true
		out = append(out, msg)
	}
	return out
}

func (r *fakeClaudeRuntime) pollMailboxInto(queue *fakeInputQueue) {
	if r.mailbox == nil {
		return
	}
	for _, msg := range r.mailbox.poll() {
		queue.push(fakeInput{from: msg.From, fullFrom: msg.From, text: msg.Text, peer: true})
	}
}

func (r *fakeClaudeRuntime) pollMailboxLoop(queue *fakeInputQueue, stop <-chan struct{}) {
	ticker := time.NewTicker(fakePollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			r.pollMailboxInto(queue)
		}
	}
}

func runFakePriming(fullName, sessionID string, args fakeClaudeArgs, cloneDir string, out *fakeStreamOutput) int {
	runtime := &fakeClaudeRuntime{
		fullName:  fullName,
		sessionID: sessionID,
		cloneDir:  cloneDir,
		args:      args,
		out:       out,
	}
	runtime.emitInit(args.Model, args.Tools)
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		if _, ok := fakeExtractStreamUserText(scanner.Bytes()); ok {
			break
		}
	}
	runtime.emitText(launchPrimingReply)
	runtime.emitResult(launchPrimingReply)
	return 0
}

func runFakePeer(fullName, sessionID, suffix, cloneDir string, args fakeClaudeArgs, out *fakeStreamOutput) int {
	configDir := os.Getenv("CLAUDE_CONFIG_DIR")
	runtime := &fakeClaudeRuntime{
		fullName:  fullName,
		sessionID: sessionID,
		suffix:    suffix,
		cloneDir:  cloneDir,
		args:      args,
		out:       out,
		mailbox:   newFakeMailbox(configDir, fullName),
	}
	runtime.emitInit(args.Model, args.Tools)
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		text, ok := fakeExtractStreamUserText(scanner.Bytes())
		if !ok {
			continue
		}
		target, body, ok := fakeParsePeerForwardPrompt(text)
		if !ok {
			fmt.Fprintln(os.Stderr, "evals fake claude: peer message prompt is malformed")
			return 2
		}
		fullTarget := SessionNameWithSuffix(target, suffix)
		raw, err := sendMessageToolInput(fullTarget, body)
		if err != nil {
			fmt.Fprintf(os.Stderr, "evals fake claude: encoding SendMessage input: %v\n", err)
			return 2
		}
		toolID := runtime.emitToolUse("SendMessage", raw)
		if err := runtime.mailbox.send(fullName, fullTarget, body); err != nil {
			runtime.emitToolResult(toolID, err.Error(), true)
			fmt.Fprintf(os.Stderr, "evals fake claude: delivering peer message: %v\n", err)
			return 2
		}
		runtime.emitToolResult(toolID, "sent", false)
		runtime.emitResult("")
	}
	if err := scanner.Err(); err != nil {
		fmt.Fprintf(os.Stderr, "evals fake claude: reading stdin: %v\n", err)
		return 2
	}
	return 0
}

func runFakeTested(fullName, sessionID, suffix, cloneDir, configDir string, args fakeClaudeArgs, config fakeConfig, entry *fakeConfigSession, env map[string]string, out *fakeStreamOutput) int {
	if config.Scenario == "" {
		fmt.Fprintln(os.Stderr, "evals fake claude: scenario is not configured")
		return 2
	}
	demo := lookupFakeDemo(config.Scenario)
	if demo == nil {
		fmt.Fprintf(os.Stderr, "evals fake claude: demo %q is not registered\n", config.Scenario)
		return 2
	}
	if entry != nil && entry.Clone != "" {
		cloneDir = entry.Clone
	}
	servers, err := loadFakeMCPConfigs(args.MCPConfigs, env)
	if err != nil {
		fmt.Fprintf(os.Stderr, "evals fake claude: %v\n", err)
		return 2
	}
	queue := newFakeInputQueue()
	runtime := &fakeClaudeRuntime{
		fullName:    fullName,
		sessionID:   sessionID,
		suffix:      suffix,
		cloneDir:    cloneDir,
		configDir:   configDir,
		gateDir:     env[GateDirEnv],
		args:        args,
		out:         out,
		queue:       queue,
		mailbox:     newFakeMailbox(configDir, fullName),
		mcp:         servers,
		mcpSessions: map[string]*mcpsdk.ClientSession{},
	}
	runtime.stdinDone = startFakeStdinReader(os.Stdin, queue)
	stopPoll := make(chan struct{})
	go runtime.pollMailboxLoop(queue, stopPoll)
	runtime.emitInit(args.Model, args.Tools)
	code := 0
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				fmt.Fprintf(os.Stderr, "evals fake claude: demo failed: %v\n", recovered)
				code = 1
			}
		}()
		demo(runtime)
	}()
	if code == 0 {
		runtime.emitResult("")
		<-runtime.stdinDone
	}
	close(stopPoll)
	queue.stop()
	runtime.closeMCPSessions()
	return code
}

func (r *fakeClaudeRuntime) closeMCPSessions() {
	r.mcpMu.Lock()
	defer r.mcpMu.Unlock()
	for name, session := range r.mcpSessions {
		_ = session.Close()
		delete(r.mcpSessions, name)
	}
}

func (r *fakeClaudeRuntime) Tool(name string, args any) json.RawMessage {
	return r.toolForParent("", name, args)
}

func (r *fakeClaudeRuntime) toolForParent(parent, name string, args any) json.RawMessage {
	if name == "" {
		panic("evals fake claude: Tool called with an empty name")
	}
	raw, err := fakeArgsJSON(args)
	if err != nil {
		panic(fmt.Sprintf("evals fake claude: encoding arguments for %s: %v", name, err))
	}
	prepared, err := r.prepareToolCall(name, raw)
	if err != nil {
		emitted := raw
		if schema, ok := r.cachedToolSchema(name); ok {
			if arguments, normErr := normalizeToolArguments(raw, schema); normErr == nil {
				emitted = arguments
			}
		}
		toolID := r.emitToolUseFor(parent, displayFakeToolName(name), emitted)
		r.emitToolResultFor(parent, toolID, err.Error(), true)
		panic(fmt.Sprintf("evals fake claude: tool %s failed: %v", name, err))
	}
	defer prepared.cancel()
	toolID := r.emitToolUseFor(parent, displayFakeToolName(name), prepared.arguments)
	if r.gateDir != "" {
		if gateErr := waitGateTool(r.gateDir, name, gateTimeout); gateErr != nil {
			r.emitToolResultFor(parent, toolID, gateErr.Error(), true)
			panic(fmt.Sprintf("evals fake claude: tool %s failed: %v", name, gateErr))
		}
	}
	response, err := invokeFakeToolCall(prepared, name)
	if err != nil {
		r.emitToolResultFor(parent, toolID, err.Error(), true)
		panic(fmt.Sprintf("evals fake claude: tool %s failed: %v", name, err))
	}
	r.emitToolResultFor(parent, toolID, string(response), false)
	return response
}

func (r *fakeClaudeRuntime) Bash(command string) string {
	return r.bashForParent("", command)
}

func (r *fakeClaudeRuntime) bashForParent(parent, command string) string {
	if command == "" {
		panic("evals fake claude: Bash called with an empty command")
	}
	raw, err := bashToolInput(command)
	if err != nil {
		panic(fmt.Sprintf("evals fake claude: encoding Bash input: %v", err))
	}
	toolID := r.emitToolUseFor(parent, "Bash", raw)
	cmd := sessionExecCmd("bash", "-c", command)
	cmd.Dir = r.cloneDir
	cmd.Env = os.Environ()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = err.Error()
		}
		r.emitToolResultFor(parent, toolID, message, true)
		panic(fmt.Sprintf("evals fake claude: bash %q failed: %s", command, message))
	}
	output := stdout.String()
	r.emitToolResultFor(parent, toolID, output, false)
	return output
}

func (r *fakeClaudeRuntime) Cron(name string, args any) json.RawMessage {
	return r.cronForParent("", name, args)
}

func (r *fakeClaudeRuntime) cronForParent(parent, name string, args any) json.RawMessage {
	if name != "CronCreate" && name != "CronList" && name != "CronDelete" {
		panic(fmt.Sprintf("evals fake claude: unsupported cron tool %q", name))
	}
	raw, err := fakeArgsJSON(args)
	if err != nil {
		panic(fmt.Sprintf("evals fake claude: encoding arguments for %s: %v", name, err))
	}
	toolID := r.emitToolUseFor(parent, name, raw)
	response, err := r.cronCall(name, raw)
	if err != nil {
		r.emitToolResultFor(parent, toolID, err.Error(), true)
		panic(fmt.Sprintf("evals fake claude: %s failed: %v", name, err))
	}
	r.emitToolResultFor(parent, toolID, string(response), false)
	return response
}

func (r *fakeClaudeRuntime) cronCall(name string, raw json.RawMessage) (json.RawMessage, error) {
	r.cronMu.Lock()
	defer r.cronMu.Unlock()
	if r.crons == nil {
		r.crons = map[string]map[string]any{}
	}
	switch name {
	case "CronCreate":
		var object map[string]any
		if err := json.Unmarshal(raw, &object); err != nil {
			return nil, fmt.Errorf("invalid arguments: %w", err)
		}
		if object == nil {
			object = map[string]any{}
		}
		r.cronSeq++
		id := fmt.Sprintf("cron-%d", r.cronSeq)
		r.crons[id] = object
		r.cronOrder = append(r.cronOrder, id)
		return cronCreateResult(id)
	case "CronList":
		return cronListResult(r.crons, r.cronOrder)
	case "CronDelete":
		var object cronDeleteInput
		if err := json.Unmarshal(raw, &object); err != nil {
			return nil, fmt.Errorf("invalid arguments: %w", err)
		}
		_, existed := r.crons[object.ID]
		delete(r.crons, object.ID)
		return cronDeleteResult(existed)
	default:
		return nil, fmt.Errorf("unsupported cron tool %q", name)
	}
}

func (r *fakeClaudeRuntime) Send(to, text string) {
	r.sendForParent("", to, text)
}

func (r *fakeClaudeRuntime) sendForParent(parent, to, text string) {
	fullTo := SessionNameWithSuffix(to, r.suffix)
	raw, err := sendMessageToolInput(fullTo, text)
	if err != nil {
		panic(fmt.Sprintf("evals fake claude: encoding SendMessage input: %v", err))
	}
	toolID := r.emitToolUseFor(parent, "SendMessage", raw)
	if err := r.mailbox.send(r.fullName, fullTo, text); err != nil {
		r.emitToolResultFor(parent, toolID, err.Error(), true)
		panic(fmt.Sprintf("evals fake claude: sending message to %s: %v", fullTo, err))
	}
	r.emitToolResultFor(parent, toolID, "sent", false)
}

func (r *fakeClaudeRuntime) Recv() (string, string) {
	return r.recvForParent("")
}

func (r *fakeClaudeRuntime) recvForParent(parent string) (string, string) {
	item, ok := r.queue.popBlocking()
	if ok {
		return r.deliverInput(parent, item)
	}
	r.pollMailboxInto(r.queue)
	if item, ok := r.queue.tryPop(); ok {
		return r.deliverInput(parent, item)
	}
	return "", ""
}

func (r *fakeClaudeRuntime) deliverInput(parent string, item fakeInput) (string, string) {
	if item.peer {
		r.emitCrossSessionFor(parent, item.fullFrom, item.text)
		return SessionBaseName(item.fullFrom, r.suffix), item.text
	}
	if r.args.ReplayUserMessages {
		r.emit(streamUserTextEventFor(r.sessionID, item.text, parent))
	}
	return "user", item.text
}

func (r *fakeClaudeRuntime) Say(text string) {
	r.sayForParent("", text)
}

func (r *fakeClaudeRuntime) sayForParent(parent, text string) {
	if text == "" {
		return
	}
	r.emitTextFor(parent, text)
}

// SessionName returns the full session name of this fake session.
func (r *fakeClaudeRuntime) SessionName() string { return r.fullName }

// Agent emits a foreground Agent tool call with the given description and
// prompt, reports result as its tool result text and returns it.
func (r *fakeClaudeRuntime) Agent(description, prompt, result string) string {
	raw, err := json.Marshal(struct {
		Description  string `json:"description"`
		Prompt       string `json:"prompt"`
		SubagentType string `json:"subagent_type"`
	}{
		Description:  description,
		Prompt:       prompt,
		SubagentType: "general-purpose",
	})
	if err != nil {
		panic(fmt.Sprintf("evals fake claude: encoding Agent input: %v", err))
	}
	toolID := r.emitToolUse("Agent", raw)
	r.emitToolResult(toolID, result, false)
	return result
}

// BackgroundAgent emits an Agent tool call that moves to the background and
// completes when a task notification arrives on the input queue.
func (r *fakeClaudeRuntime) BackgroundAgent(prompt string) {
	raw, err := agentToolInput("smoke background agent", prompt, true)
	if err != nil {
		panic(fmt.Sprintf("evals fake claude: encoding Agent input: %v", err))
	}
	toolID := r.emitToolUse("Agent", raw)
	r.emitToolResult(toolID, "Async agent launched successfully. Agent ID: smoke-bg-1.", false)
	queue := r.queue
	if queue == nil {
		return
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		notification := fmt.Sprintf("<task-notification>\n<task-id>smoke-bg-1</task-id>\n<tool-use-id>%s</tool-use-id>\n<status>completed</status>\n<result>OK</result>\n</task-notification>", toolID)
		queue.push(fakeInput{from: "user", text: notification})
	}()
}

// ListAgents emits a ListAgents tool call whose result lists this run's session
// names.
func (r *fakeClaudeRuntime) ListAgents() json.RawMessage {
	raw, err := listAgentsToolInput()
	if err != nil {
		panic(fmt.Sprintf("evals fake claude: encoding ListAgents input: %v", err))
	}
	toolID := r.emitToolUse("ListAgents", raw)
	names := []string{}
	if config, cfgErr := readFakeConfig(r.configDir); cfgErr == nil {
		for name := range config.Sessions {
			names = append(names, name)
		}
	}
	if len(names) == 0 && r.fullName != "" {
		names = append(names, r.fullName)
	}
	sort.Strings(names)
	result, err := listAgentsResult(names)
	if err != nil {
		panic(fmt.Sprintf("evals fake claude: encoding ListAgents result: %v", err))
	}
	r.emitToolResult(toolID, string(result), false)
	return result
}

func fakeArgsJSON(args any) (json.RawMessage, error) {
	if args == nil {
		return json.RawMessage("{}"), nil
	}
	if raw, ok := args.(json.RawMessage); ok {
		if len(bytes.TrimSpace(raw)) == 0 {
			return json.RawMessage("{}"), nil
		}
		return bytes.Clone(raw), nil
	}
	data, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || string(data) == "null" {
		return json.RawMessage("{}"), nil
	}
	return data, nil
}

func displayFakeToolName(name string) string {
	if strings.HasPrefix(name, devflowToolPrefix) {
		return name
	}
	return devflowToolPrefix + strings.ReplaceAll(name, ".", "_")
}

func loadFakeMCPConfigs(values []string, env map[string]string) (map[string]mcpServerConfig, error) {
	servers := map[string]mcpServerConfig{}
	expand := func(value string) string {
		return os.Expand(value, func(key string) string { return env[key] })
	}
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		var data []byte
		var err error
		if strings.HasPrefix(trimmed, "{") {
			data = []byte(trimmed)
		} else {
			configPath := filepath.Clean(trimmed)
			data, err = sessionReadFileInDir(filepath.Dir(configPath), filepath.Base(configPath))
			if err != nil {
				return nil, fmt.Errorf("reading MCP config %s: %w", trimmed, err)
			}
		}
		var doc mcpConfigDocument
		if err := json.Unmarshal(data, &doc); err != nil {
			return nil, fmt.Errorf("decoding MCP config %s: %w", trimmed, err)
		}
		for name, cfg := range doc.MCPServers {
			if cfg.Type == "" {
				cfg.Type = "http"
			}
			if cfg.Type != "http" {
				return nil, fmt.Errorf("MCP server %s has unsupported type %q", name, cfg.Type)
			}
			cfg.URL = expand(cfg.URL)
			if cfg.URL == "" {
				return nil, fmt.Errorf("MCP server %s has no URL", name)
			}
			headers := make(map[string]string, len(cfg.Headers))
			for key, value := range cfg.Headers {
				headers[expand(key)] = expand(value)
			}
			cfg.Headers = headers
			servers[name] = cfg
		}
	}
	return servers, nil
}

type fakeHeaderTransport struct {
	base    http.RoundTripper
	headers map[string]string
}

func (t fakeHeaderTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	cloned := request.Clone(request.Context())
	for key, value := range t.headers {
		cloned.Header.Set(key, value)
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(cloned)
}

func fakeToolServerName(string) string {
	return "devflow"
}

func (r *fakeClaudeRuntime) cachedToolSchema(name string) (fakeToolSchema, bool) {
	serverName := fakeToolServerName(name)
	key := serverName + "\x00" + name
	r.mcpMu.Lock()
	defer r.mcpMu.Unlock()
	if r.mcpSchemaKnown == nil || !r.mcpSchemaKnown[key] {
		return fakeToolSchema{}, false
	}
	return r.mcpSchemas[key], true
}

func (r *fakeClaudeRuntime) prepareToolCall(name string, raw json.RawMessage) (*fakePreparedCall, error) {
	serverName := fakeToolServerName(name)
	cfg, ok := r.mcp[serverName]
	if !ok {
		return nil, fmt.Errorf("MCP server %s is not configured", serverName)
	}
	timeout := fakeDefaultTimeout
	if cfg.Timeout > 0 {
		timeout = time.Duration(cfg.Timeout) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	session, err := r.connectMCP(ctx, serverName, cfg)
	if err != nil {
		cancel()
		return nil, err
	}
	schema, err := r.toolSchema(ctx, session, serverName, name)
	if err != nil {
		cancel()
		return nil, err
	}
	arguments, err := normalizeToolArguments(raw, schema)
	if err != nil {
		cancel()
		return nil, err
	}
	return &fakePreparedCall{ctx: ctx, cancel: cancel, session: session, arguments: arguments}, nil
}

func invokeFakeToolCall(prepared *fakePreparedCall, name string) (json.RawMessage, error) {
	result, err := prepared.session.CallTool(prepared.ctx, &mcpsdk.CallToolParams{Name: name, Arguments: prepared.arguments})
	if err != nil {
		return nil, err
	}
	text := fakeToolResultText(result)
	if result.IsError {
		if text == "" {
			text = "tool call failed"
		}
		return nil, errors.New(text)
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		if result.StructuredContent != nil {
			encoded, marshalErr := json.Marshal(result.StructuredContent)
			if marshalErr != nil {
				return nil, marshalErr
			}
			return encoded, nil
		}
		return json.RawMessage("null"), nil
	}
	if json.Valid([]byte(trimmed)) {
		return json.RawMessage(trimmed), nil
	}
	data, err := json.Marshal(text)
	if err != nil {
		return nil, err
	}
	return data, nil
}

func (r *fakeClaudeRuntime) toolSchema(ctx context.Context, session *mcpsdk.ClientSession, serverName, toolName string) (fakeToolSchema, error) {
	key := serverName + "\x00" + toolName
	r.mcpMu.Lock()
	if r.mcpSchemaKnown != nil && r.mcpSchemaKnown[key] {
		schema := r.mcpSchemas[key]
		r.mcpMu.Unlock()
		return schema, nil
	}
	r.mcpMu.Unlock()
	empty := fakeToolSchema{topFields: map[string]bool{}, bodyFields: map[string]bool{}}
	result := empty
	found := false
	params := &mcpsdk.ListToolsParams{}
	for {
		res, err := session.ListTools(ctx, params)
		if err != nil {
			return fakeToolSchema{}, fmt.Errorf("listing tools on %s: %w", serverName, err)
		}
		r.mcpMu.Lock()
		if r.mcpSchemaKnown == nil {
			r.mcpSchemaKnown = map[string]bool{}
			r.mcpSchemas = map[string]fakeToolSchema{}
		}
		for _, tool := range res.Tools {
			schema := empty
			if encoded, marshalErr := json.Marshal(tool.InputSchema); marshalErr == nil {
				schema = parseFakeToolSchema(encoded)
			}
			toolKey := serverName + "\x00" + tool.Name
			r.mcpSchemaKnown[toolKey] = true
			r.mcpSchemas[toolKey] = schema
			if tool.Name == toolName {
				result = schema
				found = true
			}
		}
		r.mcpMu.Unlock()
		if res.NextCursor == "" {
			break
		}
		params.Cursor = res.NextCursor
	}
	if !found {
		r.mcpMu.Lock()
		r.mcpSchemaKnown[key] = true
		r.mcpSchemas[key] = empty
		r.mcpMu.Unlock()
	}
	return result, nil
}

func parseFakeToolSchema(encoded []byte) fakeToolSchema {
	schema := fakeToolSchema{topFields: map[string]bool{}, bodyFields: map[string]bool{}}
	var parsed struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(encoded, &parsed) != nil {
		return schema
	}
	for name, raw := range parsed.Properties {
		if name == mcpBodyField {
			schema.hasBody = true
			var body struct {
				Properties map[string]json.RawMessage `json:"properties"`
			}
			if json.Unmarshal(raw, &body) == nil {
				for field := range body.Properties {
					schema.bodyFields[field] = true
				}
			}
			continue
		}
		schema.topFields[name] = true
	}
	return schema
}

func normalizeToolArguments(raw json.RawMessage, schema fakeToolSchema) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		trimmed = []byte("{}")
	}
	if !schema.hasBody {
		return json.RawMessage(bytes.Clone(trimmed)), nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &object); err != nil {
		wrapped, wrapErr := json.Marshal(map[string]json.RawMessage{mcpBodyField: trimmed})
		if wrapErr != nil {
			return nil, wrapErr
		}
		return json.RawMessage(wrapped), nil
	}
	if object == nil {
		object = map[string]json.RawMessage{}
	}
	if _, hasBody := object[mcpBodyField]; hasBody {
		return json.RawMessage(bytes.Clone(trimmed)), nil
	}
	top := map[string]json.RawMessage{}
	body := map[string]json.RawMessage{}
	for key, value := range object {
		if schema.topFields[key] {
			top[key] = value
		} else {
			body[key] = value
		}
	}
	if len(top) == 0 {
		wrapped, err := json.Marshal(map[string]json.RawMessage{mcpBodyField: trimmed})
		if err != nil {
			return nil, err
		}
		return json.RawMessage(wrapped), nil
	}
	bodyRaw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	top[mcpBodyField] = bodyRaw
	data, err := json.Marshal(top)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(data), nil
}

func (r *fakeClaudeRuntime) connectMCP(ctx context.Context, serverName string, cfg mcpServerConfig) (*mcpsdk.ClientSession, error) {
	r.mcpMu.Lock()
	defer r.mcpMu.Unlock()
	if session := r.mcpSessions[serverName]; session != nil {
		return session, nil
	}
	client := mcpsdk.NewClient(
		&mcpsdk.Implementation{Name: "evals-fake-claude", Version: "1"},
		&mcpsdk.ClientOptions{},
	)
	transport := &mcpsdk.StreamableClientTransport{
		Endpoint: cfg.URL,
		HTTPClient: &http.Client{
			Transport: fakeHeaderTransport{base: http.DefaultTransport, headers: cfg.Headers},
		},
		DisableStandaloneSSE: true,
	}
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return nil, fmt.Errorf("connecting to MCP server %s: %w", serverName, err)
	}
	r.mcpSessions[serverName] = session
	return session, nil
}

func fakeToolResultText(result *mcpsdk.CallToolResult) string {
	if result == nil {
		return ""
	}
	var builder strings.Builder
	for _, content := range result.Content {
		if text, ok := content.(*mcpsdk.TextContent); ok {
			builder.WriteString(text.Text)
		}
	}
	if builder.Len() > 0 {
		return builder.String()
	}
	if result.StructuredContent != nil {
		if data, err := json.Marshal(result.StructuredContent); err == nil {
			return string(data)
		}
	}
	return ""
}
