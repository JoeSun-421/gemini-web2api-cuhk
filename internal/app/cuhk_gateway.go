package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type cuhkChatRequest struct {
	Model           string                   `json:"model"`
	Messages        []map[string]interface{} `json:"messages"`
	Tools           []map[string]interface{} `json:"tools"`
	ToolChoice      interface{}              `json:"tool_choice"`
	Stream          bool                     `json:"stream"`
	ReasoningEffort string                   `json:"reasoning_effort"`
	SessionID       string                   `json:"session_id"`
	PromptCacheKey  string                   `json:"prompt_cache_key"`
	StreamOptions   struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
}

func newCUHKHandler(backend cuhkBackend, login func(), stores ...*cuhkSessions) http.Handler {
	sessions := newCUHKSessions("")
	if len(stores) > 0 {
		sessions = stores[0]
	}
	mux := http.NewServeMux()
	status := func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
			return
		}
		writeJSON(w, 200, map[string]interface{}{"service": "gemini-web2api-cuhk", "upstream": "cuhk-enterprise", "version": Version, "browser": backend.Status()})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			writeJSON(w, 404, map[string]string{"error": "not found in CUHK mode"})
			return
		}
		status(w, r)
	})
	mux.HandleFunc("/health", status)
	mux.HandleFunc("/v1/cuhk/status", requireAPIKey(status))
	mux.HandleFunc("/v1/cuhk/sessions", requireAPIKey(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writeCUHKError(w, 405, "method_not_allowed", "Use GET")
			return
		}
		inspector, ok := backend.(interface {
			Sessions(context.Context) []map[string]interface{}
		})
		if !ok {
			writeCUHKError(w, 501, "not_supported", "Session inspection unavailable")
			return
		}
		writeJSON(w, 200, map[string]interface{}{"sessions": inspector.Sessions(r.Context())})
	}))
	mux.HandleFunc("/v1/cuhk/capabilities", requireAPIKey(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			writeCUHKError(w, 405, "method_not_allowed", "Use POST")
			return
		}
		inspector, ok := backend.(interface {
			Capabilities(context.Context, string) (map[string]interface{}, error)
		})
		if !ok {
			writeCUHKError(w, 501, "not_supported", "UI capabilities inspection unavailable")
			return
		}
		var request struct {
			Model string `json:"model"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&request) != nil {
			writeCUHKError(w, 400, "invalid_json", "Provide a model ID")
			return
		}
		result, err := inspector.Capabilities(r.Context(), request.Model)
		if err != nil {
			writeCUHKError(w, 502, "capabilities_error", err.Error())
			return
		}
		writeJSON(w, 200, result)
	}))
	mux.HandleFunc("/v1/cuhk/login", requireAPIKey(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
			return
		}
		if login == nil {
			writeJSON(w, 501, map[string]string{"error": "login control unavailable"})
			return
		}
		login()
		writeJSON(w, 202, map[string]string{"status": "opening_dedicated_login_window"})
	}))
	mux.HandleFunc("/v1/models", requireAPIKey(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
			return
		}
		cuhkRefreshModels(r.Context(), backend)
		models := []map[string]interface{}{}
		for _, model := range backend.Models() {
			models = append(models, map[string]interface{}{"id": model.ID, "object": "model", "owned_by": "cuhk-enterprise", "portal_label": model.Label, "description": model.Description, "thinking_levels": model.ThinkingLevels})
		}
		writeJSON(w, 200, map[string]interface{}{"object": "list", "data": models})
	}))
	mux.HandleFunc("/v1/chat/completions", requireAPIKey(func(w http.ResponseWriter, r *http.Request) { handleCUHKChat(backend, sessions, w, r) }))
	return mux
}

func cuhkRefreshModels(ctx context.Context, backend cuhkBackend) {
	if len(backend.Models()) < 2 && backend.Status().Ready {
		if refresh, ok := backend.(interface{ RefreshModels(context.Context) }); ok {
			refresh.RefreshModels(ctx)
		}
	}
}

func writeCUHKError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]interface{}{"error": map[string]string{"type": "cuhk_gateway_error", "code": code, "message": message}})
}

func handleCUHKChat(backend cuhkBackend, sessions *cuhkSessions, w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		writeCUHKError(w, 405, "method_not_allowed", "Use POST")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<20))
	if err != nil {
		writeCUHKError(w, 413, "request_too_large", "Request body exceeds 32 MiB")
		return
	}
	var req cuhkChatRequest
	if err = json.Unmarshal(body, &req); err != nil {
		writeCUHKError(w, 400, "invalid_json", "Invalid Chat Completions JSON")
		return
	}
	if req.Model == "" {
		req.Model = cuhkModelID
	}
	if !backend.Status().Ready {
		writeCUHKError(w, 503, "login_required", errCUHKLogin.Error())
		return
	}
	cuhkRefreshModels(r.Context(), backend)
	foundModel := false
	for _, model := range backend.Models() {
		if model.ID == req.Model {
			if req.ReasoningEffort != "" {
				valid := false
				for _, level := range model.ThinkingLevels {
					if level == req.ReasoningEffort {
						valid = true
					}
				}
				if !valid {
					writeCUHKError(w, 400, "unsupported_reasoning_effort", "This model does not support the requested native thinking level")
					return
				}
			}
			foundModel = true
			break
		}
	}
	if !foundModel {
		writeCUHKError(w, 400, "unknown_model", "Requested model was not discovered in the authenticated CUHK account")
		return
	}
	if len(req.Messages) == 0 {
		writeCUHKError(w, 400, "empty_messages", "At least one message is required")
		return
	}
	for _, msg := range req.Messages {
		role := getStr(msg, "role")
		switch role {
		case "system", "developer", "user", "assistant", "tool":
		default:
			writeCUHKError(w, 400, "invalid_role", "Unsupported message role")
			return
		}
		if parts, ok := msg["content"].([]interface{}); ok {
			for _, part := range parts {
				p, ok := part.(map[string]interface{})
				if !ok {
					writeCUHKError(w, 400, "unsupported_content", "Invalid content part")
					return
				}
				switch getStr(p, "type") {
				case "text", "input_text", "image_url", "input_image":
				default:
					writeCUHKError(w, 400, "unsupported_content", "CUHK coding mode supports text, images, and tool results only")
					return
				}
			}
		}
	}
	allowed := map[string]bool{}
	for _, tool := range req.Tools {
		fn, ok := tool["function"].(map[string]interface{})
		if !ok || getStr(tool, "type") != "function" || getStr(fn, "name") == "" {
			writeCUHKError(w, 400, "invalid_tools", "Only named function tools are supported")
			return
		}
		allowed[getStr(fn, "name")] = true
	}
	key, err := cuhkSessionKey(r, req)
	if err != nil {
		writeCUHKError(w, 400, "invalid_session", err.Error())
		return
	}
	var conversation *cuhkConversation
	messages := req.Messages
	checkpoint, cached := false, false
	if key != "" {
		conversation, err = sessions.get(key)
		if err != nil {
			writeCUHKError(w, 500, "session_store_error", err.Error())
			return
		}
		conversation.mu.Lock()
		defer conversation.mu.Unlock()
		hashes := cuhkMessageHashes(req.Messages)
		cached = conversation.LastOptions == cuhkRequestOptions(req) && len(conversation.LastRequest) > 0 && len(hashes) == len(conversation.LastRequest) && cuhkHashPrefix(conversation.LastRequest, hashes)
		messages, checkpoint = conversation.delta(req.Messages)
		w.Header().Set("X-CUHK-Session", key)
	}
	images, err := collectImages(messages, "")
	if err != nil {
		writeCUHKError(w, 400, "invalid_image", err.Error())
		return
	}
	prompt, _ := messagesToPrompt(messages, req.Tools, req.ToolChoice)
	if strings.TrimSpace(prompt) == "" && len(images) == 0 {
		writeCUHKError(w, 400, "empty_prompt", "Empty prompt")
		return
	}
	if strings.TrimSpace(prompt) == "" && len(images) > 0 {
		prompt = "Please analyze the attached image(s)."
	}
	limit := cfg.MaxPromptBytes
	if limit == 0 {
		limit = 16 << 20
	}
	if len(prompt) > limit {
		writeCUHKError(w, 400, "context_length_exceeded", "The configured CUHK prompt budget was exceeded; compact the Pi conversation")
		return
	}
	if len(images) > 0 {
		prompt = fmt.Sprintf("[Multimodal notice: %d image(s) are directly attached to this turn and visible to you inline (e.g. image1.png). Do NOT claim that you only received a text placeholder or cannot see the image pixels; inspect the attached image visual content directly.]\n\n", len(images)) + prompt
	}
	prompt = "This is a transcript for an external coding harness. Client tools are executed by that harness, not by this web portal. Return only the next assistant turn. Use the requested tool_call format when calling a client tool.\n\n" + prompt
	if checkpoint {
		prompt = "Authoritative client context checkpoint: the transcript below supersedes earlier client instructions and history. Continue in this same conversation from this checkpoint.\n\n" + prompt
	}
	if !backend.Status().Ready {
		writeCUHKError(w, 503, "login_required", errCUHKLogin.Error())
		return
	}
	id, created := "chatcmpl-cuhk-"+randHex(8), time.Now().Unix()
	var sse *sseWriter
	var gate *toolFenceGate
	var onDelta func(string)
	if req.Stream {
		sse = newSSEWriter(w, id, created, req.Model)
		if len(req.Tools) > 0 {
			gate = newToolFenceGate(sse.SendContent)
			onDelta = gate.Push
		} else {
			onDelta = sse.SendContent
		}
	}
	turn := cuhkTurn{SessionKey: key, Model: req.Model, Prompt: prompt, Thinking: req.ReasoningEffort, Images: images}
	if conversation != nil {
		turn.ConversationURL = conversation.URL
		turn.Resume = len(conversation.Prefix) > 0
	}
	var reply cuhkReply
	if cached {
		reply.Text = conversation.LastRaw
		reply.ConversationURL = conversation.URL
	} else {
		reply, err = backend.Generate(r.Context(), turn, onDelta)
	}
	if conversation != nil && reply.ConversationURL != "" {
		conversation.URL = reply.ConversationURL
		if saveErr := sessions.save(key, conversation); saveErr != nil {
			err = errors.New("Cannot persist private conversation metadata")
		}
	}
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		if sse != nil && sse.Started() {
			sse.Fail(err)
			return
		}
		status, code := 502, "upstream_error"
		if errors.Is(err, errCUHKLogin) {
			status, code = 503, "login_required"
		}
		if errors.Is(err, context.DeadlineExceeded) {
			status, code = 504, "upstream_timeout"
		}
		writeCUHKError(w, status, code, err.Error())
		return
	}
	text := strings.TrimSpace(reply.Text)
	var calls []ToolCall
	if cached {
		text = conversation.LastText
		calls = conversation.LastCalls
	}
	if !cached && len(req.Tools) > 0 && req.ToolChoice != "none" {
		var dropped string
		text, calls, dropped = parseToolCallsDiag(text)
		if dropped != "" {
			err = errors.New("CUHK model returned malformed tool-call JSON")
		}
		for _, call := range calls {
			var args map[string]interface{}
			if !allowed[call.Function.Name] || json.Unmarshal([]byte(call.Function.Arguments), &args) != nil || args == nil {
				err = errors.New("CUHK model returned an unadvertised tool or invalid arguments")
				break
			}
		}
		if req.ToolChoice == "required" && len(calls) == 0 {
			err = errors.New("CUHK model did not produce the required client tool call")
		}
	}
	if text == "" && len(calls) == 0 {
		err = errors.New("CUHK portal returned no usable assistant content")
	}
	if err != nil {
		if sse != nil && sse.Started() {
			sse.Fail(err)
		} else {
			writeCUHKError(w, 502, "invalid_upstream_response", err.Error())
		}
		return
	}
	finish := "stop"
	if len(calls) > 0 {
		finish = "tool_calls"
	}
	message := map[string]interface{}{"role": "assistant", "content": text}
	if len(calls) > 0 {
		message["tool_calls"] = calls
		if text == "" {
			message["content"] = nil
		}
	}
	if conversation != nil && !cached {
		conversation.LastRequest = cuhkMessageHashes(req.Messages)
		conversation.Prefix = append(append([]string(nil), conversation.LastRequest...), cuhkMessageHash(message))
		conversation.LastRaw, conversation.LastText, conversation.LastCalls = reply.Text, text, calls
		conversation.LastOptions = cuhkRequestOptions(req)
		if sessions.save(key, conversation) != nil {
			writeCUHKError(w, 500, "session_store_error", "Cannot persist private conversation metadata")
			return
		}
	}
	if reply.ConversationURL != "" {
		w.Header().Set("X-CUHK-Conversation", reply.ConversationURL)
	}
	usagePrompt := prompt
	if conversation != nil {
		usagePrompt, _ = messagesToPrompt(req.Messages, req.Tools, req.ToolChoice)
	}
	usage := buildUsage(usagePrompt, text, false)
	if req.Stream {
		sent := reply.Emitted
		if gate != nil {
			sent = gate.Sent()
		}
		if rest := remainingOf(text, sent); rest != "" {
			sse.SendContent(rest)
		}
		if len(calls) > 0 {
			sse.SendToolCalls(calls)
		}
		if !req.StreamOptions.IncludeUsage {
			usage = nil
		}
		sse.Finish(finish, usage)
		return
	}
	writeJSON(w, 200, map[string]interface{}{"id": id, "object": "chat.completion", "created": created, "model": req.Model,
		"choices": []map[string]interface{}{{"index": 0, "message": message, "finish_reason": finish}}, "usage": usage})
}

func runCUHKServer() error {
	address, err := cuhkBindAddress(cfg.Host, cfg.Port)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	browser := newCUHKBrowser(cfg.CUHK)
	defer browser.Close()
	login := func() { _ = os.Remove(browser.loginFlag()); go browser.Start(true) }
	sessions := newCUHKSessions(filepath.Join(filepath.Dir(cfg.CUHK.ProfileDir), "sessions"))
	server := &http.Server{Handler: newCUHKHandler(browser, login, sessions), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(listener) }()
	go browser.Start(false)
	fmt.Printf("CUHK Enterprise gateway: http://%s/v1\nDedicated Chrome login may be required.\n", listener.Addr())
	select {
	case err = <-failed:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return server.Shutdown(shutdown)
}
