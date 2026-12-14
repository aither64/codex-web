package codex

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
)

// Errors deliberately contain no remote diagnostics, configuration or input.
var (
	ErrEphemeralIsolation = errors.New("ephemeral utility isolation is unavailable")
	ErrEphemeralSettings  = errors.New("ephemeral utility settings are unavailable")
	ErrEphemeralProtocol  = errors.New("ephemeral utility protocol failed")
	ErrEphemeralServer    = errors.New("ephemeral utility server failed")
)

// CanRetryEphemeralTurn reports whether a failed utility call proved a transient
// failure, stopped execution and successful cleanup. It does not start a retry
// or supply a new deadline. Bare error categories do not carry this proof.
func CanRetryEphemeralTurn(err error) bool {
	var failure *ephemeralRetryError
	return errors.As(err, &failure) && failure != nil && failure.retryable &&
		!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

type ephemeralRetryError struct {
	category  error
	retryable bool
}

func (e *ephemeralRetryError) Error() string { return e.category.Error() }
func (e *ephemeralRetryError) Unwrap() error { return e.category }

// EphemeralInstructionFileContent is the exact private file content required by
// RunEphemeralTurn. The pinned server loads both instruction files even when
// explicit base instructions take precedence, and rejects empty files.
const EphemeralInstructionFileContent = "Preserve the current utility task and its explicit instructions.\n"

const (
	ephemeralLunaCatalogHash     = "049042aaadcf2f19722fa1e893f926d2bdbd4d0ff092d80704ff4256e2a45fb1"
	ephemeralLuna0172CatalogHash = "8e13505e9735049a6fd25579d30525bb8c3a1d016b00d9a0cdf98d804fa579b8"
	ephemeralLuna0177CatalogHash = "6ee3502083c2d11d597e370823db0ea850a77c56b621d9ea07fff7e87214814a"
	ephemeralCatalogHash         = "943ca7fe1d19ed019054158303f0dbbd80b3bef43b3aa425a71aa7cb3fb52c2b"
	ephemeralCatalogLimit        = 1024 * 1024
	ephemeralFrameLimit          = 256 * 1024
	ephemeralEventLimit          = 256
	ephemeralByteLimit           = 1024 * 1024
	ephemeralOutputLimit         = 16 * 1024
	ephemeralCleanup             = 250 * time.Millisecond
)

//go:embed ephemeral_policy.json
var ephemeralPolicyJSON []byte

// EphemeralTurnOptions contains trusted application inputs, never browser paths
// or arbitrary tool/config overrides. Directory must be empty, canonical,
// application-owned mode 0700 outside project trees. Its parent is private too.
// InstructionFile is a separate canonical regular mode-0600 file containing
// exactly EphemeralInstructionFileContent in private state outside Directory.
// The caller keeps that unique file unchanged through teardown. The helper
// creates no files.
// Global user instructions remain trusted serving-instance policy.
type EphemeralTurnOptions struct {
	Directory       string
	InstructionFile string
	// ModelCatalogFile is the immutable catalog for the selected profile,
	// used by a naming-only daemon through its startup CLI override.
	ModelCatalogFile string
	// ModelProvider selects the trusted caller's provider for this new utility
	// thread. Empty retains the native default. The lifecycle RPC validates the
	// effective provider before the helper can start inference.
	ModelProvider string
	Model         string
	Effort        string
	Instructions  string
	Input         string
	OutputSchema  json.RawMessage
}

type EphemeralTurnResult struct{ Text string }

// RunEphemeralTurn runs one strict utility turn on a private connection. Its
// tool-isolation contract supports Codex 0.163 with the fixed immutable catalog.
// The caller verifies the serving executable; catalog bytes do not identify a
// native release. It never adopts/reconnects a thread or records a submission.
func (c *Client) RunEphemeralTurn(ctx context.Context, opts EphemeralTurnOptions) (EphemeralTurnResult, error) {
	return c.runEphemeralTurn(ctx, opts, ephemeralStrict)
}

// RunPromptedEphemeralTurn runs one bounded naming turn on a private connection
// using gpt-6-luna with low or high effort and the matching immutable catalog.
// Catalog support includes raw Codex 0.164, 0.165, 0.172 and 0.174; each release still
// needs its own native acceptance. Tools may be advertised or attempted:
// prompt instructions are guidance,
// not an enforced tool-effect isolation boundary. The caller verifies the
// serving executable
// and supplies explicit naming instructions, including the prohibition on tools.
// Interactive requests are rejected; execution and cleanup retain the original
// finite deadline. Operators must pause calls before MCP reconfiguration.
func (c *Client) RunPromptedEphemeralTurn(ctx context.Context, opts EphemeralTurnOptions) (EphemeralTurnResult, error) {
	return c.runEphemeralTurn(ctx, opts, ephemeralPrompted)
}

type ephemeralContract uint8

const (
	ephemeralStrict ephemeralContract = iota
	ephemeralPrompted
)

func (c *Client) runEphemeralTurn(ctx context.Context, opts EphemeralTurnOptions, contract ephemeralContract) (result EphemeralTurnResult, err error) {
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	hardDeadline, hasDeadline := ctx.Deadline()
	if !hasDeadline || c.options.ObserverOnly {
		return result, ErrEphemeralIsolation
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if (opts.Model != "gpt-5.5" && opts.Model != "gpt-6-luna") ||
		(opts.Effort != "low" && !(contract == ephemeralPrompted && opts.Effort == "high")) ||
		(contract == ephemeralPrompted && opts.Model != "gpt-6-luna") {
		return result, ErrEphemeralSettings
	}
	if opts.ModelProvider != "" && (!ephemeralID(opts.ModelProvider) || strings.TrimSpace(opts.ModelProvider) != opts.ModelProvider || strings.ContainsAny(opts.ModelProvider, "\x00\r\n\t ")) {
		return result, ErrEphemeralSettings
	}
	valid := validEphemeralOptions(opts) && validEphemeralCatalogForContract(opts.ModelCatalogFile, opts.Model, contract)
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if !valid {
		return result, ErrEphemeralIsolation
	}
	remaining := time.Until(hardDeadline)
	reserve := ephemeralCleanup
	if remaining/10 < reserve {
		reserve = remaining / 10
	}
	inference, cancel := context.WithDeadline(ctx, hardDeadline.Add(-reserve))
	defer cancel()
	sink := &ephemeralSink{hardDeadline: hardDeadline, cancel: cancel, changed: make(chan struct{}, 1)}
	private := NewWithOptions(c.socket, ClientOptions{ClientInfo: c.options.ClientInfo})
	private.queueLedgerPath = ""
	private.ephemeral = sink
	var generation uint64
	var threadID, turnID string
	var threadIssued, dialTransient bool
	defer func() {
		// Cancellation cannot extend the original deadline. Cleanup does not run in
		// a detached goroutine and never reconnects a lost private connection.
		cleanupDeadline := time.Now().Add(ephemeralCleanup)
		if hardDeadline.Before(cleanupDeadline) {
			cleanupDeadline = hardDeadline
		}
		cleanup, stop := context.WithDeadline(context.WithoutCancel(ctx), cleanupDeadline)
		defer stop()
		cleanupOK := !threadIssued
		if generation != 0 && threadID != "" && cleanup.Err() == nil {
			if ownedTurn := sink.cleanupTurn(generation, threadID, turnID); err != nil && ownedTurn != "" {
				_ = private.requestConnectedGeneration(cleanup, generation, "turn/interrupt", map[string]any{"threadId": threadID, "turnId": ownedTurn}, nil)
			}
			var unsubscribe struct {
				Status string `json:"status"`
			}
			cleanupErr := private.requestConnectedGeneration(cleanup, generation, "thread/unsubscribe", map[string]any{"threadId": threadID}, &unsubscribe)
			cleanupOK = cleanupErr == nil && (unsubscribe.Status == "unsubscribed" || unsubscribe.Status == "notSubscribed" || unsubscribe.Status == "notLoaded")
			if err == nil && !cleanupOK {
				result, err = EphemeralTurnResult{}, ErrEphemeralServer
			}
		}
		joined := private.closeEphemeral(cleanup, generation)
		if err == nil && !joined {
			result, err = EphemeralTurnResult{}, ErrEphemeralServer
		}
		if err == nil {
			if failed := sink.failure(); failed != nil {
				result, err = EphemeralTurnResult{}, failed
			}
		}
		if ctx.Err() != nil {
			result, err = EphemeralTurnResult{}, ctx.Err()
		} else if joined && cleanupOK && errors.Is(err, ErrEphemeralServer) &&
			(dialTransient || sink.canRetry(generation, threadID, turnID)) {
			err = &ephemeralRetryError{category: err, retryable: true}
		}
	}()
	failure := func(category error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if failed := sink.failure(); failed != nil {
			return failed
		}
		if inference.Err() != nil {
			return context.DeadlineExceeded
		}
		return category
	}
	if connectErr := private.Ensure(inference); connectErr != nil {
		// Only a typed dial failure qualifies before any thread/start is issued.
		// Initialization refusals, missing sockets and arbitrary messages do not.
		var dial *net.OpError
		dialTransient = errors.As(connectErr, &dial) && dial.Op == "dial" &&
			(errors.Is(dial, syscall.ECONNREFUSED) || errors.Is(dial, syscall.ECONNRESET) || errors.Is(dial, syscall.ETIMEDOUT))
		return result, failure(ErrEphemeralServer)
	}
	private.connectionMu.Lock()
	generation = private.generation
	private.connectionMu.Unlock()
	var configRaw json.RawMessage
	if private.requestConnectedGeneration(inference, generation, "config/read", map[string]any{"cwd": opts.Directory, "includeLayers": false}, &configRaw) != nil {
		return result, failure(ErrEphemeralIsolation)
	}
	policy, policyErr := ephemeralRestrictions(configRaw, opts.InstructionFile, opts.ModelCatalogFile)
	if policyErr != nil {
		return result, policyErr
	}
	var requirements json.RawMessage
	if private.requestConnectedGeneration(inference, generation, "configRequirements/read", nil, &requirements) != nil {
		return result, failure(ErrEphemeralIsolation)
	}
	if !ephemeralRequirementsAllow(requirements, policy) {
		return result, ErrEphemeralIsolation
	}
	cursor := ""
	seen := map[string]bool{}
	available := false
	for page := 0; page < 8; page++ {
		params := map[string]any{"limit": 100, "includeHidden": true}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var raw json.RawMessage
		if private.requestConnectedGeneration(inference, generation, "model/list", params, &raw) != nil {
			return result, failure(ErrEphemeralSettings)
		}
		data, ok := ephemeralObject(raw)
		if !ok {
			return result, ErrEphemeralSettings
		}
		models, ok := data["data"].([]any)
		if !ok || len(models) > 100 {
			return result, ErrEphemeralSettings
		}
		for _, entry := range models {
			model, ok := entry.(map[string]any)
			if !ok {
				return result, ErrEphemeralSettings
			}
			name, ok := model["model"].(string)
			if !ok || name == "" {
				return result, ErrEphemeralSettings
			}
			if name != opts.Model {
				continue
			}
			efforts, ok := model["supportedReasoningEfforts"].([]any)
			if !ok {
				return result, ErrEphemeralSettings
			}
			for _, entry := range efforts {
				effort, ok := entry.(map[string]any)
				if !ok {
					return result, ErrEphemeralSettings
				}
				value, ok := effort["reasoningEffort"].(string)
				if !ok {
					return result, ErrEphemeralSettings
				}
				if value == opts.Effort {
					available = true
				}
			}
		}
		if available {
			break
		}
		next, present := data["nextCursor"]
		if !present || next == nil {
			break
		}
		var valid bool
		cursor, valid = next.(string)
		if !valid || cursor == "" || len(cursor) > 1024 || seen[cursor] {
			return result, ErrEphemeralSettings
		}
		seen[cursor] = true
	}
	if !available {
		return result, ErrEphemeralSettings
	}
	var started json.RawMessage
	startParams := map[string]any{
		"ephemeral": true, "model": opts.Model, "allowProviderModelFallback": false,
		"cwd": opts.Directory, "baseInstructions": opts.Instructions, "developerInstructions": "",
		"approvalPolicy": "never", "sandbox": "read-only", "environments": []any{},
		"runtimeWorkspaceRoots": []string{}, "selectedCapabilityRoots": []string{}, "dynamicTools": []any{}, "config": policy,
	}
	if opts.ModelProvider != "" {
		startParams["modelProvider"] = opts.ModelProvider
	}
	threadIssued = true
	if private.requestConnectedGeneration(inference, generation, "thread/start", startParams, &started) != nil {
		return result, failure(ErrEphemeralServer)
	}
	start, ok := ephemeralObject(started)
	if !ok {
		return result, ErrEphemeralProtocol
	}
	thread, ok := start["thread"].(map[string]any)
	if !ok {
		return result, ErrEphemeralProtocol
	}
	// A syntactically known ID permits unsubscribe, never adoption or resume.
	threadID, _ = thread["id"].(string)
	if !ephemeralID(threadID) {
		threadID = ""
		return result, ErrEphemeralProtocol
	}
	sandbox, sandboxOK := start["sandbox"].(map[string]any)
	if start["model"] != opts.Model || start["cwd"] != opts.Directory || thread["cwd"] != opts.Directory ||
		thread["ephemeral"] != true || thread["path"] != nil ||
		start["approvalPolicy"] != "never" || !sandboxOK || sandbox["type"] != "readOnly" || (sandbox["networkAccess"] != nil && sandbox["networkAccess"] != false) ||
		!ephemeralEmptyArrays(start, "runtimeWorkspaceRoots") || !ephemeralEmptyArrays(thread, "environments") {
		return result, ErrEphemeralIsolation
	}
	if model, present := thread["model"]; present && model != nil && model != opts.Model {
		return result, ErrEphemeralSettings
	}
	if !sink.bind(generation, threadID, "") {
		return result, failure(ErrEphemeralProtocol)
	}
	if !sink.beginTurn(generation, threadID) {
		return result, failure(ErrEphemeralProtocol)
	}
	var turnRaw json.RawMessage
	if private.requestConnectedGeneration(inference, generation, "turn/start", map[string]any{
		"threadId": threadID, "input": []any{map[string]any{"type": "text", "text": opts.Input}},
		"model": opts.Model, "effort": opts.Effort, "outputSchema": opts.OutputSchema, "cwd": opts.Directory,
		"approvalPolicy": "never", "sandboxPolicy": map[string]any{"type": "readOnly", "networkAccess": false},
		"environments": []any{}, "runtimeWorkspaceRoots": []string{},
	}, &turnRaw) != nil {
		return result, failure(ErrEphemeralServer)
	}
	response, ok := ephemeralObject(turnRaw)
	if !ok {
		return result, ErrEphemeralProtocol
	}
	turn, ok := response["turn"].(map[string]any)
	if !ok {
		return result, ErrEphemeralProtocol
	}
	turnID, _ = turn["id"].(string)
	if !ephemeralID(turnID) {
		turnID = ""
		return result, ErrEphemeralProtocol
	}
	status, _ := turn["status"].(string)
	if status != "inProgress" && status != "completed" {
		return result, ErrEphemeralServer
	}
	if _, ok := turn["items"].([]any); !ok {
		return result, ErrEphemeralProtocol
	}
	if !sink.bind(generation, threadID, turnID) {
		return result, failure(ErrEphemeralProtocol)
	}
	for {
		result, done, failed := sink.result()
		if failed != nil {
			return EphemeralTurnResult{}, failed
		}
		if done {
			return result, nil
		}
		select {
		case <-sink.changed:
		case <-inference.Done():
			return EphemeralTurnResult{}, failure(ErrEphemeralProtocol)
		}
	}
}

type ephemeralReader struct {
	connection *websocket.Conn
	generation uint64
	done       chan struct{}
}

// The exact local detach is the shutdown cutoff. Already-read frames still run
// through the sink, and the final proof is sampled only after this reader exits.
func (c *Client) closeEphemeral(ctx context.Context, generation uint64) bool {
	c.connectionMu.Lock()
	reader := c.ephemeralReader
	noReader := c.ephemeral != nil && reader == nil && c.connection == nil && c.generation == 0 && generation == 0
	expected := c.ephemeral != nil && !c.closed && reader != nil && reader.generation == generation &&
		c.generation == generation && c.connection == reader.connection && c.ready == generation
	if expected {
		c.closed = true
		c.detachConnectionLocked(generation, errors.New("client closed"))
	}
	c.connectionMu.Unlock()
	var closeErr error
	if reader != nil {
		closeErr = reader.connection.CloseNow()
	}
	// The public close keeps its ordinary behavior. After the exact detach it
	// sees no active connection and cannot synthesize a sink disconnect failure.
	c.Close()
	if expected {
		c.broadcast("")
	}
	if noReader {
		return ctx.Err() == nil
	}
	if reader == nil {
		return false
	}
	select {
	case <-reader.done:
		return expected && closeErr == nil && ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

func ephemeralID(id string) bool { return id != "" && len(id) <= 256 && utf8.ValidString(id) }

func validEphemeralOptions(opts EphemeralTurnOptions) bool {
	if strings.TrimSpace(opts.Model) == "" || strings.TrimSpace(opts.Effort) == "" || !ephemeralID(opts.Model) || !ephemeralID(opts.Effort) || strings.TrimSpace(opts.Instructions) == "" ||
		len(opts.Instructions) > 16*1024 || len(opts.Input) > 64*1024 || !utf8.ValidString(opts.Instructions) || !utf8.ValidString(opts.Input) ||
		len(opts.OutputSchema) == 0 || len(opts.OutputSchema) > 16*1024 {
		return false
	}
	if _, ok := ephemeralObject(opts.OutputSchema); !ok {
		return false
	}
	if !privateEphemeralPath(opts.Directory, true) || !privateEphemeralPath(filepath.Dir(opts.Directory), true) {
		return false
	}
	entries, err := os.ReadDir(opts.Directory)
	if err != nil || len(entries) != 0 {
		return false
	}
	if !privateEphemeralPath(filepath.Dir(opts.InstructionFile), true) {
		return false
	}
	relative, err := filepath.Rel(opts.Directory, opts.InstructionFile)
	if err != nil || (relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator))) {
		return false
	}
	return privateEphemeralPath(opts.InstructionFile, false)
}

// The catalog is public package metadata, not a private instruction file. The
// trusted caller keeps this exact read-only resource for the daemon lifetime.
func validEphemeralCatalog(path, model string) bool {
	return validEphemeralCatalogForContract(path, model, ephemeralStrict)
}

func validEphemeralCatalogForContract(path, model string, contract ephemeralContract) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0222 != 0 || info.Size() <= 0 || info.Size() > ephemeralCatalogLimit {
		return false
	}
	content, err := io.ReadAll(io.LimitReader(file, ephemeralCatalogLimit+1))
	if err != nil || len(content) > ephemeralCatalogLimit {
		return false
	}
	digest := sha256.Sum256(content)
	hash := hex.EncodeToString(digest[:])
	switch model {
	case "gpt-5.5":
		return contract == ephemeralStrict && hash == ephemeralCatalogHash
	case "gpt-6-luna":
		return (contract == ephemeralStrict || contract == ephemeralPrompted) &&
			(hash == ephemeralLunaCatalogHash || (contract == ephemeralPrompted &&
				(hash == ephemeralLuna0172CatalogHash || hash == ephemeralLuna0177CatalogHash)))
	default:
		return false
	}
}

func privateEphemeralPath(path string, directory bool) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != uint32(os.Geteuid()) {
		return false
	}
	if directory {
		return info.IsDir() && info.Mode().Perm() == 0700
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() != int64(len(EphemeralInstructionFileContent)) || owner.Nlink != 1 {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	content, err := io.ReadAll(io.LimitReader(file, int64(len(EphemeralInstructionFileContent)+1)))
	return err == nil && string(content) == EphemeralInstructionFileContent
}

func ephemeralEmptyArrays(object map[string]any, keys ...string) bool {
	for _, key := range keys {
		value, present := object[key]
		if !present {
			continue
		} // optional protocol property; explicit request is required
		list, ok := value.([]any)
		if !ok || len(list) != 0 {
			return false
		}
	}
	return true
}

func ephemeralRestrictions(raw json.RawMessage, instructionFile, catalogFile string) (map[string]any, error) {
	response, ok := ephemeralObject(raw)
	if !ok {
		return nil, ErrEphemeralIsolation
	}
	config, ok := response["config"].(map[string]any)
	if !ok {
		return nil, ErrEphemeralIsolation
	}
	origins, ok := response["origins"].(map[string]any)
	if !ok || config["model_catalog_json"] != catalogFile {
		return nil, ErrEphemeralIsolation
	}
	origin, ok := origins["model_catalog_json"].(map[string]any)
	if !ok {
		return nil, ErrEphemeralIsolation
	}
	name, ok := origin["name"].(map[string]any)
	if !ok || name["type"] != "sessionFlags" {
		return nil, ErrEphemeralIsolation
	}
	policy, _ := ephemeralObject(ephemeralPolicyJSON)
	policy["model_instructions_file"] = instructionFile
	policy["experimental_compact_prompt_file"] = instructionFile
	servers := map[string]any{}
	if value, present := config["mcp_servers"]; present {
		inventory, ok := value.(map[string]any)
		if !ok || len(inventory) > 128 {
			return nil, ErrEphemeralIsolation
		}
		for name, settings := range inventory {
			if !ephemeralID(name) {
				return nil, ErrEphemeralIsolation
			}
			if _, ok := settings.(map[string]any); !ok {
				return nil, ErrEphemeralIsolation
			}
			servers[name] = map[string]any{"enabled": false}
		}
	}
	policy["mcp_servers"] = servers
	return policy, nil
}

func ephemeralRequirementsAllow(raw json.RawMessage, policy map[string]any) bool {
	response, ok := ephemeralObject(raw)
	if !ok {
		return false
	}
	value, present := response["requirements"]
	if !present {
		return false
	}
	if value == nil {
		return true
	}
	requirements, ok := value.(map[string]any)
	if !ok {
		return false
	}
	for key, wanted := range map[string]string{"allowedApprovalPolicies": "never", "allowedSandboxModes": "read-only", "allowedWebSearchModes": "disabled"} {
		value, present := requirements[key]
		if !present || value == nil {
			continue
		}
		choices, ok := value.([]any)
		if !ok {
			return false
		}
		found := false
		for _, choice := range choices {
			if _, ok := choice.(string); !ok {
				return false
			}
			if choice == wanted {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	if value := requirements["additionalDeveloperInstructions"]; value != nil && value != "" {
		return false
	}
	if value := requirements["hooks"]; value != nil {
		return false
	}
	if value := requirements["featureRequirements"]; value != nil {
		features, ok := value.(map[string]any)
		if !ok {
			return false
		}
		for name, value := range features {
			enabled, ok := value.(bool)
			if !ok {
				return false
			}
			if enforced, present := policy["features."+name]; present && enabled != enforced {
				return false
			}
			// Unknown required enabled capabilities cannot be silently accepted.
			if enabled {
				return false
			}
		}
	}
	return true
}

// Decode JSON with bounded depth/node count and no duplicate properties. The
// transport frame limit bounds bytes; this also protects schemas and config.
func ephemeralObject(raw []byte) (map[string]any, bool) {
	if len(raw) > ephemeralFrameLimit || !utf8.Valid(raw) {
		return nil, false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	nodes := 0
	var walk func(int) (any, error)
	walk = func(depth int) (any, error) {
		nodes++
		if depth > 32 || nodes > 8192 {
			return nil, ErrEphemeralProtocol
		}
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		delim, container := token.(json.Delim)
		if !container {
			return token, nil
		}
		switch delim {
		case '{':
			object := map[string]any{}
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return nil, err
				}
				key, ok := keyToken.(string)
				if !ok {
					return nil, ErrEphemeralProtocol
				}
				if _, exists := object[key]; exists {
					return nil, ErrEphemeralProtocol
				}
				value, err := walk(depth + 1)
				if err != nil {
					return nil, err
				}
				object[key] = value
			}
			closing, err := decoder.Token()
			if err != nil || closing != json.Delim('}') {
				return nil, ErrEphemeralProtocol
			}
			return object, nil
		case '[':
			list := []any{}
			for decoder.More() {
				value, err := walk(depth + 1)
				if err != nil {
					return nil, err
				}
				list = append(list, value)
			}
			closing, err := decoder.Token()
			if err != nil || closing != json.Delim(']') {
				return nil, ErrEphemeralProtocol
			}
			return list, nil
		}
		return nil, ErrEphemeralProtocol
	}
	value, err := walk(0)
	if err != nil {
		return nil, false
	}
	if _, err = decoder.Token(); err != io.EOF {
		return nil, false
	}
	object, ok := value.(map[string]any)
	return object, ok
}

type ephemeralSink struct {
	mu                 sync.Mutex
	hardDeadline       time.Time
	cancel             context.CancelFunc
	changed            chan struct{}
	err                error
	generation         uint64
	threadID, turnID   string
	cleanupTurnID      string
	turnIssued         bool
	cleanupAmbiguous   bool
	events             []rpcMessage
	eventCount, bytes  int
	finalID, finalText string
	completed          bool
	terminalFailure    bool
	terminalEvidence   [sha256.Size]byte
	transient          bool
	retryRevoked       bool
	settled            bool
}

func (s *ephemeralSink) fail(err error) {
	s.mu.Lock()
	s.transient = false
	s.retryRevoked = true
	if s.err == nil {
		s.err = err
		s.cancel()
	}
	s.mu.Unlock()
	s.signal()
}
func (s *ephemeralSink) failure() error { s.mu.Lock(); defer s.mu.Unlock(); return s.err }
func (s *ephemeralSink) signal() {
	select {
	case s.changed <- struct{}{}:
	default:
	}
}
func (s *ephemeralSink) decode(raw []byte, message *rpcMessage) bool {
	object, ok := ephemeralObject(raw)
	s.mu.Lock()
	s.bytes += len(raw)
	s.eventCount++
	bounded := s.bytes <= ephemeralByteLimit && s.eventCount <= ephemeralEventLimit
	s.mu.Unlock()
	if !ok || !bounded || json.Unmarshal(raw, message) != nil {
		s.fail(ErrEphemeralProtocol)
		return false
	}
	if message.Method != "" {
		if _, ok := ephemeralObject(message.Params); !ok {
			s.fail(ErrEphemeralProtocol)
			return false
		}
		if _, ok := object["method"].(string); !ok || len(message.Result) != 0 || message.Error != nil || len(message.Params) == 0 {
			s.fail(ErrEphemeralProtocol)
			return false
		}
	} else if len(message.ID) == 0 || ((len(message.Result) == 0) == (message.Error == nil)) {
		s.fail(ErrEphemeralProtocol)
		return false
	}
	if len(message.ID) > 0 {
		switch value := object["id"].(type) {
		case string:
			if value == "" || len(value) > 256 {
				s.fail(ErrEphemeralProtocol)
				return false
			}
		case json.Number:
			if _, err := value.Int64(); err != nil {
				s.fail(ErrEphemeralProtocol)
				return false
			}
		default:
			s.fail(ErrEphemeralProtocol)
			return false
		}
	}
	return true
}

// This hook precedes all ordinary request admission, activity and UI handling.
func (s *ephemeralSink) handle(c *Client, connection *websocket.Conn, generation uint64, message rpcMessage) bool {
	s.mu.Lock()
	if s.generation == 0 {
		s.generation = generation
	}
	valid := s.generation == generation
	if !valid {
		s.cleanupAmbiguous = true
	}
	s.mu.Unlock()
	if !valid {
		s.fail(ErrEphemeralProtocol)
		return true
	}
	if message.Method == "" {
		return false
	} // generation-bound low-level response delivery
	if len(message.ID) > 0 {
		text := "Server requests are unavailable for ephemeral utility turns"
		if message.Method == "item/tool/requestUserInput" {
			text = "Questions are unavailable for ephemeral utility turns"
		}
		deadline := time.Now().Add(ephemeralCleanup)
		if s.hardDeadline.Before(deadline) {
			deadline = s.hardDeadline
		}
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		raw, _ := json.Marshal(map[string]any{"id": message.ID, "error": map[string]any{"code": -32601, "message": text}})
		_ = c.writeOn(ctx, connection, generation, raw)
		cancel()
		s.fail(ErrEphemeralIsolation)
		return true
	}
	if message.Method != "item/started" && message.Method != "item/completed" &&
		message.Method != "turn/started" && message.Method != "turn/completed" && message.Method != "error" {
		return true
	}
	s.mu.Lock()
	if !s.rejectEvidenceLocked(message) && s.err == nil {
		if s.threadID == "" || s.turnID == "" {
			if len(s.events) >= 32 {
				s.err = ErrEphemeralProtocol
				s.cancel()
			} else {
				s.events = append(s.events, message)
			}
		} else {
			s.consumeLocked(message)
		}
	}
	s.mu.Unlock()
	s.signal()
	return true
}

func (s *ephemeralSink) bind(generation uint64, threadID, turnID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generation != generation || (s.threadID != "" && s.threadID != threadID) || (s.turnID != "" && s.turnID != turnID) {
		s.cleanupAmbiguous = true
		s.err = ErrEphemeralProtocol
		s.cancel()
		return false
	}
	if turnID != "" && s.cleanupTurnID != "" && s.cleanupTurnID != turnID {
		s.cleanupAmbiguous = true
		s.err = ErrEphemeralProtocol
		s.cancel()
		return false
	}
	s.threadID, s.turnID = threadID, turnID
	if turnID != "" {
		for _, message := range s.events {
			s.consumeLocked(message)
		}
		s.events = nil
	}
	return s.err == nil
}

func (s *ephemeralSink) beginTurn(generation uint64, threadID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil || s.generation != generation || s.threadID != threadID || s.turnIssued {
		return false
	}
	s.turnIssued = true
	return true
}

func (s *ephemeralSink) cleanupTurn(generation uint64, threadID, responseTurnID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cleanupAmbiguous || !s.turnIssued || s.generation != generation || s.threadID != threadID {
		return ""
	}
	if s.settled && s.turnID != "" {
		return ""
	}
	if responseTurnID != "" {
		if s.cleanupTurnID != "" && s.cleanupTurnID != responseTurnID {
			return ""
		}
		return responseTurnID
	}
	return s.cleanupTurnID
}

func (s *ephemeralSink) canRetry(generation uint64, threadID, turnID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.retryRevoked && s.transient && s.terminalFailure && s.settled && !s.cleanupAmbiguous &&
		s.generation == generation && s.threadID == threadID && s.turnID == turnID && turnID != ""
}

// Validate relevant evidence before prior-error shortcuts in both live delivery
// and buffered replay. An earlier failure cannot conceal contradictory evidence.
func (s *ephemeralSink) rejectEvidenceLocked(message rpcMessage) bool {
	if s.rejectErrorLocked(message) {
		return true
	}
	if message.Method == "error" {
		return false
	}
	s.noteCleanupIdentityLocked(message)
	bad := func(category error) bool {
		s.retryRevoked, s.transient = true, false
		if s.err == nil {
			s.err = category
			s.cancel()
		}
		return true
	}
	if s.cleanupAmbiguous {
		return bad(ErrEphemeralProtocol)
	}
	params, ok := ephemeralObject(message.Params)
	if !ok {
		return bad(ErrEphemeralProtocol)
	}
	if message.Method == "item/started" || message.Method == "item/completed" {
		item, ok := params["item"].(map[string]any)
		if !ok {
			return bad(ErrEphemeralProtocol)
		}
		if err := s.validateItemLocked(item, message.Method == "item/completed"); err != nil {
			return bad(err)
		}
		return false
	}
	turn, ok := params["turn"].(map[string]any)
	if !ok {
		return bad(ErrEphemeralProtocol)
	}
	if message.Method == "turn/started" {
		if s.settled {
			return bad(ErrEphemeralProtocol)
		}
		return false
	}
	if s.completed {
		return bad(ErrEphemeralProtocol)
	}
	if turn["status"] != "completed" && turn["status"] != "failed" && turn["status"] != "interrupted" {
		return bad(ErrEphemeralProtocol)
	}
	if failure := turn["error"]; failure != nil {
		if _, valid := ephemeralTurnError(failure); !valid {
			return bad(ErrEphemeralProtocol)
		}
	}
	items, ok := turn["items"].([]any)
	if !ok {
		return bad(ErrEphemeralProtocol)
	}
	for _, value := range items {
		item, ok := value.(map[string]any)
		if !ok {
			return bad(ErrEphemeralProtocol)
		}
		if err := s.validateItemLocked(item, true); err != nil {
			return bad(err)
		}
	}
	if s.settled && s.terminalFailure && ephemeralCompletionEvidence(turn) != s.terminalEvidence {
		return bad(ErrEphemeralProtocol)
	}
	return false
}

// Only consumed semantic fields identify a duplicate completion. JSON ordering,
// optional null fields and unrelated timestamps do not change that evidence.
func ephemeralCompletionEvidence(turn map[string]any) [sha256.Size]byte {
	evidence := map[string]any{"status": turn["status"]}
	if failure, ok := turn["error"].(map[string]any); ok {
		fields := map[string]any{}
		for _, key := range []string{"message", "codexErrorInfo", "additionalDetails", "misalignment"} {
			if value := failure[key]; value != nil {
				fields[key] = value
			}
		}
		if info, ok := failure["codexErrorInfo"].(map[string]any); ok {
			typed := map[string]any{}
			for key, value := range info {
				if detail, ok := value.(map[string]any); ok {
					status := map[string]any{}
					if code := detail["httpStatusCode"]; code != nil {
						status["httpStatusCode"] = code
					}
					typed[key] = status
				}
			}
			fields["codexErrorInfo"] = typed
		}
		if alignment, ok := failure["misalignment"].(map[string]any); ok {
			details := map[string]any{}
			for _, key := range []string{"detailedExplanation", "errorType", "reviewTarget"} {
				if value := alignment[key]; value != nil {
					details[key] = value
				}
			}
			if steer, ok := alignment["steer"].(map[string]any); ok {
				details["steer"] = map[string]any{"message": steer["message"]}
			}
			delete(fields, "misalignment")
			if len(details) != 0 {
				fields["misalignment"] = details
			}
		}
		evidence["error"] = fields
	}
	items := []any{}
	for _, value := range turn["items"].([]any) {
		item := value.(map[string]any)
		fields := map[string]any{"id": item["id"], "type": item["type"]}
		if item["type"] == "agentMessage" {
			fields["phase"] = item["phase"]
			if item["phase"] != "commentary" {
				fields["text"] = item["text"]
			}
		}
		items = append(items, fields)
	}
	evidence["items"] = items
	encoded, _ := json.Marshal(evidence) // Validated bounded JSON values only.
	return sha256.Sum256(encoded)
}

func (s *ephemeralSink) rejectErrorLocked(message rpcMessage) bool {
	if message.Method != "error" || (!s.settled && s.validErrorLocked(message)) {
		return false
	}
	// Apply this before the error short circuit in both delivery and replay:
	// terminal failure cannot hide later contradictory or malformed evidence.
	s.transient = false
	s.retryRevoked = true
	s.err = ErrEphemeralProtocol
	s.cancel()
	return true
}

// Error notifications never establish turn ownership. Validate early messages
// now, then consume them only after the exact start response binds the turn.
func (s *ephemeralSink) validErrorLocked(message rpcMessage) bool {
	params, ok := ephemeralObject(message.Params)
	threadID, threadOK := params["threadId"].(string)
	turnID, turnOK := params["turnId"].(string)
	_, retryOK := params["willRetry"].(bool)
	_, errorOK := ephemeralTurnError(params["error"])
	identityOK := threadOK && turnOK && ephemeralID(threadID) && ephemeralID(turnID) && s.turnIssued &&
		threadID == s.threadID && (s.turnID == "" || turnID == s.turnID) &&
		(s.cleanupTurnID == "" || turnID == s.cleanupTurnID)
	if !identityOK {
		s.cleanupAmbiguous = true
	}
	return ok && identityOK && retryOK && errorOK
}

func (s *ephemeralSink) noteCleanupIdentityLocked(message rpcMessage) {
	if !s.turnIssued {
		return
	}
	params, ok := ephemeralObject(message.Params)
	var turnID string
	valid := ok && params["threadId"] == s.threadID
	if message.Method == "turn/started" || message.Method == "turn/completed" {
		turn, ok := params["turn"].(map[string]any)
		turnID, _ = turn["id"].(string)
		_, itemsOK := turn["items"].([]any)
		valid = valid && ok && itemsOK
		if message.Method == "turn/started" {
			valid = valid && turn["status"] == "inProgress"
		}
	} else {
		turnID, _ = params["turnId"].(string)
		item, ok := params["item"].(map[string]any)
		itemID, _ := item["id"].(string)
		kind, _ := item["type"].(string)
		valid = valid && ok && ephemeralID(itemID) && ephemeralID(kind)
	}
	if !valid || !ephemeralID(turnID) || (s.cleanupTurnID != "" && s.cleanupTurnID != turnID) || (s.turnID != "" && s.turnID != turnID) {
		s.cleanupAmbiguous = true
		if s.err == nil {
			s.err = ErrEphemeralProtocol
			s.cancel()
		}
		return
	}
	s.cleanupTurnID = turnID
}

func (s *ephemeralSink) consumeLocked(message rpcMessage) {
	if s.rejectEvidenceLocked(message) || s.err != nil {
		return
	}
	if message.Method == "turn/started" || message.Method == "item/started" {
		return
	}
	params, ok := ephemeralObject(message.Params)
	bad := func(category error) { s.err = category; s.cancel() }
	if !ok || params["threadId"] != s.threadID {
		bad(ErrEphemeralProtocol)
		return
	}
	if message.Method == "error" {
		if params["willRetry"] == true {
			return
		}
		transient, _ := ephemeralTurnError(params["error"])
		if s.terminalFailure {
			transient = transient && s.transient
		}
		s.terminalFailure, s.transient = true, transient
		if !transient {
			bad(ErrEphemeralServer)
		}
		return
	}
	if message.Method == "item/completed" {
		if params["turnId"] != s.turnID {
			bad(ErrEphemeralProtocol)
			return
		}
		item, ok := params["item"].(map[string]any)
		if !ok {
			bad(ErrEphemeralProtocol)
			return
		}
		s.itemLocked(item)
	} else {
		turn, ok := params["turn"].(map[string]any)
		if !ok || turn["id"] != s.turnID {
			bad(ErrEphemeralProtocol)
			return
		}
		items, ok := turn["items"].([]any)
		if !ok {
			bad(ErrEphemeralProtocol)
			return
		}
		for _, value := range items {
			item, ok := value.(map[string]any)
			if !ok {
				bad(ErrEphemeralProtocol)
				return
			}
			s.itemLocked(item)
			if s.err != nil {
				return
			}
		}
		switch turn["status"] {
		case "failed", "interrupted":
			transient := false
			if failure := turn["error"]; failure != nil {
				var valid bool
				transient, valid = ephemeralTurnError(failure)
				if !valid {
					bad(ErrEphemeralProtocol)
					return
				}
				if s.terminalFailure {
					transient = transient && s.transient
				}
			} else if s.terminalFailure {
				transient = s.transient
			}
			s.terminalFailure, s.transient, s.settled = true, transient, true
			s.terminalEvidence = ephemeralCompletionEvidence(turn)
			bad(ErrEphemeralServer)
			return
		case "completed":
			s.settled = true
			if s.terminalFailure {
				s.transient = false
				bad(ErrEphemeralServer)
				return
			}
		default:
			bad(ErrEphemeralProtocol)
			return
		}
		if s.completed {
			bad(ErrEphemeralProtocol)
			return
		}
		s.completed = true
	}
}

// Decode only the pinned public error shape. Unknown classifications remain
// conservative except the exact wrapped capacity compatibility case. Remote
// diagnostics never enter returned error metadata or messages.
func ephemeralTurnError(value any) (transient, valid bool) {
	failure, ok := value.(map[string]any)
	if !ok {
		return false, false
	}
	message, ok := failure["message"].(string)
	if !ok {
		return false, false
	}
	if details := failure["additionalDetails"]; details != nil {
		if _, ok := details.(string); !ok {
			return false, false
		}
	}
	if details := failure["misalignment"]; details != nil {
		misalignment, ok := details.(map[string]any)
		if !ok {
			return false, false
		}
		for _, key := range []string{"detailedExplanation", "errorType", "reviewTarget"} {
			if value := misalignment[key]; value != nil {
				if _, ok := value.(string); !ok {
					return false, false
				}
			}
		}
		if steer := misalignment["steer"]; steer != nil {
			object, ok := steer.(map[string]any)
			if !ok {
				return false, false
			}
			if _, ok := object["message"].(string); !ok {
				return false, false
			}
		}
	}
	switch info := failure["codexErrorInfo"].(type) {
	case nil:
		return false, true
	case string:
		return IsCapacityFailure(info, message) || info == "internalServerError", true
	case map[string]any:
		for _, key := range []string{"httpConnectionFailed", "responseStreamConnectionFailed", "responseStreamDisconnected", "responseTooManyFailedAttempts"} {
			value, exists := info[key]
			if !exists {
				continue
			}
			fields, ok := value.(map[string]any)
			if !ok || len(info) != 1 {
				return false, false
			}
			if status := fields["httpStatusCode"]; status != nil {
				number, ok := status.(json.Number)
				if !ok {
					return false, false
				}
				code, err := number.Int64()
				if err != nil || code < 0 || code > 65535 {
					return false, false
				}
				return code == 408 || code == 500 || code == 502 || code == 503 || code == 504, true
			}
			return key != "responseTooManyFailedAttempts", true
		}
		return false, true
	default:
		return false, false
	}
}
func (s *ephemeralSink) validateItemLocked(item map[string]any, completed bool) error {
	if item["delivery"] == "async" || item["questions"] != nil {
		return ErrEphemeralIsolation
	}
	id, idOK := item["id"].(string)
	kind, kindOK := item["type"].(string)
	if !idOK || !ephemeralID(id) || !kindOK || !ephemeralID(kind) {
		return ErrEphemeralProtocol
	}
	if kind != "agentMessage" || !completed || item["phase"] == "commentary" {
		return nil
	}
	text, textOK := item["text"].(string)
	if item["phase"] != "final_answer" || !textOK || text == "" || len(text) > ephemeralOutputLimit || !utf8.ValidString(text) ||
		(s.finalID != "" && (s.finalID != id || s.finalText != text)) || (s.settled && s.terminalFailure && s.finalID == "") {
		return ErrEphemeralProtocol
	}
	return nil
}

func (s *ephemeralSink) itemLocked(item map[string]any) {
	if err := s.validateItemLocked(item, true); err != nil {
		s.retryRevoked, s.transient = true, false
		s.err = err
		s.cancel()
		return
	}
	if s.err == nil && item["type"] == "agentMessage" && item["phase"] == "final_answer" {
		s.finalID, s.finalText = item["id"].(string), item["text"].(string)
	}
}
func (s *ephemeralSink) result() (EphemeralTurnResult, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return EphemeralTurnResult{Text: s.finalText}, s.completed && s.finalID != "", s.err
}
