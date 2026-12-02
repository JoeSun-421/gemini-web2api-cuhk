package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestCUHKConfigPortalAndLoopback(t *testing.T) {
	c := CUHKConfig{PortalURL: "https://vertexaisearch.cloud.google/home/cid/example?csesidx=1", ProfileDir: filepath.Join(t.TempDir(), "chrome"), APIKeyFile: filepath.Join(t.TempDir(), "key")}
	if err := validateCUHKConfig(c); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"http://vertexaisearch.cloud.google/home/cid/x", "https://vertexaisearch.cloud.google.evil.test/home/cid/x", "https://user:pass@vertexaisearch.cloud.google/home/cid/x", "https://vertexaisearch.cloud.google/app", "https://gemini.google.com/home/cid/x"} {
		c.PortalURL = bad
		if validateCUHKConfig(c) == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if _, err := cuhkBindAddress("0.0.0.0", 8766); err == nil {
		t.Fatal("CUHK gateway must not bind publicly")
	}
	if _, err := cuhkBindAddress("127.0.0.1", 8766); err != nil {
		t.Fatal(err)
	}
}

func TestCUHKOfficialSSOEntry(t *testing.T) {
	c := CUHKConfig{PortalURL: "https://vertexaisearch.cloud.google/home/cid/example?csesidx=old-session"}
	u, err := url.Parse(cuhkLoginURL(c))
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "auth.cloud.google" || u.Path != "/signin/locations/global/workforcePools/cuhklogin/providers/cuhksts" {
		t.Fatal(u)
	}
	if got := u.Query().Get("continueUrl"); got != "https://vertexaisearch.cloud.google/home/cid/example" {
		t.Fatalf("ephemeral session index leaked into entry URL: %s", got)
	}
}

type fakeCUHK struct {
	ready             bool
	replies           []string
	prompts           []string
	models            []cuhkModel
	requestedModels   []string
	requestedThinking []string
	turns             []cuhkTurn
}

func (f *fakeCUHK) Status() cuhkStatus { return cuhkStatus{State: "ready", Ready: f.ready} }
func (f *fakeCUHK) Models() []cuhkModel {
	if f.models != nil {
		return f.models
	}
	return []cuhkModel{{ID: cuhkModelID, Label: "Auto"}}
}
func (f *fakeCUHK) Generate(_ context.Context, turn cuhkTurn, emit func(string)) (cuhkReply, error) {
	model, prompt, thinking := turn.Model, turn.Prompt, turn.Thinking
	f.turns = append(f.turns, turn)
	f.prompts = append(f.prompts, prompt)
	f.requestedModels = append(f.requestedModels, model)
	f.requestedThinking = append(f.requestedThinking, thinking)
	text := f.replies[0]
	f.replies = f.replies[1:]
	reply := cuhkReply{Text: text}
	if turn.SessionKey != "" {
		reply.ConversationURL = "https://vertexaisearch.cloud.google/home/cid/example/session/" + turn.SessionKey
	}
	if emit != nil {
		reply.Emitted = cuhkStablePrefix(text)
		if reply.Emitted != "" {
			emit(reply.Emitted)
		}
	}
	return reply, nil
}
func cuhkTestHandler(t *testing.T, f *fakeCUHK) http.Handler {
	t.Helper()
	old := getAPIKey()
	apiKeyRuntime.Store("cuhk-test-key")
	t.Cleanup(func() { apiKeyRuntime.Store(old) })
	return newCUHKHandler(f, nil)
}
func cuhkTestRequest(h http.Handler, body string, auth bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	if auth {
		r.Header.Set("Authorization", "Bearer cuhk-test-key")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestCUHKAuthenticationAndNoConsumerFallback(t *testing.T) {
	f := &fakeCUHK{}
	h := cuhkTestHandler(t, f)
	body := `{"model":"cuhk-auto","messages":[{"role":"user","content":"test"}]}`
	if w := cuhkTestRequest(h, body, false); w.Code != 401 {
		t.Fatalf("unauthenticated status=%d", w.Code)
	}
	if w := cuhkTestRequest(h, body, true); w.Code != 503 || !strings.Contains(w.Body.String(), "login_required") {
		t.Fatalf("login status=%d %s", w.Code, w.Body)
	}
	if len(f.prompts) != 0 {
		t.Fatal("request reached upstream before login")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/admin/api/test", nil))
	if w.Code != 404 {
		t.Fatal("consumer admin endpoints must not exist in CUHK mode")
	}
}

func TestCUHKToolCallAndResultRoundTrip(t *testing.T) {
	f := &fakeCUHK{ready: true, replies: []string{"```tool_call\n{\"name\":\"read\",\"arguments\":{\"path\":\"fixture.txt\"}}\n```", "The fixture says hello."}}
	h := cuhkTestHandler(t, f)
	tools := []map[string]interface{}{{"type": "function", "function": map[string]interface{}{"name": "read", "parameters": map[string]interface{}{"type": "object"}}}}
	req := map[string]interface{}{"model": cuhkModelID, "messages": []map[string]interface{}{{"role": "user", "content": "Read fixture.txt"}}, "tools": tools, "tool_choice": "required"}
	body, _ := json.Marshal(req)
	w := cuhkTestRequest(h, string(body), true)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var response map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	choice := response["choices"].([]interface{})[0].(map[string]interface{})
	if choice["finish_reason"] != "tool_calls" {
		t.Fatal(choice)
	}
	message := choice["message"].(map[string]interface{})
	call := message["tool_calls"].([]interface{})[0].(map[string]interface{})
	req["tool_choice"] = "auto"
	req["messages"] = []map[string]interface{}{{"role": "user", "content": "Read fixture.txt"}, message, {"role": "tool", "tool_call_id": call["id"], "content": "hello from fixture"}}
	body, _ = json.Marshal(req)
	w = cuhkTestRequest(h, string(body), true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "The fixture says hello") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if !strings.Contains(f.prompts[1], "hello from fixture") || !strings.Contains(f.prompts[1], "read") {
		t.Fatal("tool result or tool identity disappeared from history")
	}
}

func TestCUHKExplicitModelAndUnsupportedReasoning(t *testing.T) {
	f := &fakeCUHK{ready: true, models: []cuhkModel{{ID: cuhkModelID, Label: "Auto"}, {ID: "cuhk-gemini-4-neon", Label: "Gemini 4 Neon", ThinkingLevels: cuhkThinkingLevels("cuhk-gemini-4-neon")}}, replies: []string{"Neon response", "Thinking response"}}
	h := cuhkTestHandler(t, f)
	body := `{"model":"cuhk-gemini-4-neon","messages":[{"role":"user","content":"test"}]}`
	w := cuhkTestRequest(h, body, true)
	if w.Code != 200 || len(f.requestedModels) != 1 || f.requestedModels[0] != "cuhk-gemini-4-neon" || !strings.Contains(w.Body.String(), `"model":"cuhk-gemini-4-neon"`) {
		t.Fatalf("explicit model was not preserved: %d %s", w.Code, w.Body)
	}
	w = cuhkTestRequest(h, strings.Replace(body, "cuhk-gemini-4-neon", "cuhk-undiscovered-model", 1), true)
	if w.Code != 400 || len(f.requestedModels) != 1 {
		t.Fatal("undiscovered model must fail without Auto fallback")
	}
	w = cuhkTestRequest(h, strings.Replace(body, `"messages"`, `"reasoning_effort":"off","messages"`, 1), true)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "unsupported_reasoning_effort") || len(f.requestedModels) != 1 {
		t.Fatal("unsupported effort must not be silently ignored")
	}
	w = cuhkTestRequest(h, strings.Replace(body, `"messages"`, `"reasoning_effort":"xhigh","messages"`, 1), true)
	if w.Code != 400 || len(f.requestedModels) != 1 {
		t.Fatal("portal rejected XHIGH must not be advertised")
	}
	w = cuhkTestRequest(h, strings.Replace(body, `"messages"`, `"reasoning_effort":"high","messages"`, 1), true)
	if w.Code != 200 || f.requestedThinking[len(f.requestedThinking)-1] != "high" {
		t.Fatal("native thinking selection did not reach the backend")
	}
}

func TestCUHKLongPromptIsNotTruncated(t *testing.T) {
	oldBudget := cfg.MaxPromptBytes
	cfg.MaxPromptBytes = 16 << 20
	t.Cleanup(func() { cfg.MaxPromptBytes = oldBudget })
	f := &fakeCUHK{ready: true, replies: []string{"OK"}}
	h := cuhkTestHandler(t, f)
	content := "BEGIN_MARKER\n" + strings.Repeat("context fixture ", 300000) + "\nEND_MARKER"
	body, _ := json.Marshal(map[string]interface{}{"model": cuhkModelID, "messages": []map[string]string{{"role": "user", "content": content}}})
	w := cuhkTestRequest(h, string(body), true)
	if w.Code != 200 || len(f.prompts) != 1 || !strings.Contains(f.prompts[0], content) {
		t.Fatalf("long transcript was truncated or rejected: %d", w.Code)
	}
}

func TestCUHKSessionDeltaReplayIsolationAndRestore(t *testing.T) {
	old := getAPIKey()
	apiKeyRuntime.Store("cuhk-test-key")
	t.Cleanup(func() { apiKeyRuntime.Store(old) })
	dir := t.TempDir()
	f := &fakeCUHK{ready: true, replies: []string{"first answer", "second answer", "isolated answer"}}
	h := newCUHKHandler(f, nil, newCUHKSessions(dir))
	request := func(h http.Handler, id string, messages []map[string]interface{}) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]interface{}{"model": cuhkModelID, "messages": messages})
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(string(body)))
		r.Header.Set("Authorization", "Bearer cuhk-test-key")
		r.Header.Set("Session_Id", id)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return w
	}
	first := []map[string]interface{}{{"role": "user", "content": "FIRST_UNIQUE_MESSAGE"}}
	w := request(h, "session-A", first)
	url := w.Header().Get("X-CUHK-Conversation")
	second := append(append([]map[string]interface{}{}, first...), map[string]interface{}{"role": "assistant", "content": "first answer"}, map[string]interface{}{"role": "user", "content": "SECOND_UNIQUE_MESSAGE"})
	request(h, "session-A", second)
	if len(f.turns) != 2 || f.turns[0].SessionKey != f.turns[1].SessionKey || f.turns[1].ConversationURL != url || strings.Contains(f.prompts[1], "FIRST_UNIQUE_MESSAGE") || !strings.Contains(f.prompts[1], "SECOND_UNIQUE_MESSAGE") {
		t.Fatal("follow-up did not reuse the session with only its delta")
	}
	request(h, "session-A", second)
	if len(f.turns) != 2 {
		t.Fatal("retry duplicated the portal turn")
	}
	request(h, "session-B", first)
	if f.turns[2].SessionKey == f.turns[0].SessionKey || f.turns[2].ConversationURL != "" {
		t.Fatal("distinct Pi sessions were merged")
	}
	restored := &fakeCUHK{ready: true, replies: []string{"third answer"}}
	h = newCUHKHandler(restored, nil, newCUHKSessions(dir))
	third := append(append([]map[string]interface{}{}, second...), map[string]interface{}{"role": "assistant", "content": "second answer"}, map[string]interface{}{"role": "user", "content": "THIRD_UNIQUE_MESSAGE"})
	request(h, "session-A", third)
	if restored.turns[0].ConversationURL != url || strings.Contains(restored.prompts[0], "FIRST_UNIQUE_MESSAGE") {
		t.Fatal("restart lost the conversation URL or transcript cursor")
	}
	files, _ := os.ReadDir(dir)
	for _, file := range files {
		info, _ := file.Info()
		if info.Mode().Perm() != 0600 {
			t.Fatal("session metadata must be private")
		}
	}
}

func TestCUHKToolHistoryCanonicalization(t *testing.T) {
	a := map[string]interface{}{"role": "assistant", "content": nil, "tool_calls": []ToolCall{{ID: "call_1", Type: "function", Function: ToolCallFunction{Name: "read", Arguments: `{"path":"a"}`}}}}
	b := map[string]interface{}{"role": "assistant", "content": "", "tool_calls": []map[string]interface{}{{"id": "call_1", "type": "function", "function": map[string]interface{}{"name": "read", "arguments": `{ "path": "a" }`}}}}
	if cuhkMessageHash(a) != cuhkMessageHash(b) {
		t.Fatal("re-serialized tool calls lost transcript affinity")
	}
}

func TestCUHKStreamingToolFenceAndUnknownTool(t *testing.T) {
	f := &fakeCUHK{ready: true, replies: []string{"I will read it.\n\n```tool_call\n{\"name\":\"read\",\"arguments\":{\"path\":\"a_b.txt\"}}\n```\n\n", "```tool_call\n{\"name\":\"not_a_client_tool\",\"arguments\":{}}\n```"}}
	h := cuhkTestHandler(t, f)
	body := `{"model":"cuhk-auto","stream":true,"messages":[{"role":"user","content":"read"}],"tools":[{"type":"function","function":{"name":"read"}}]}`
	w := cuhkTestRequest(h, body, true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"finish_reason":"tool_calls"`) || !strings.Contains(w.Body.String(), "data: [DONE]") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "```tool_call") {
		t.Fatal("raw tool-call fence leaked into SSE content")
	}
	w = cuhkTestRequest(h, strings.Replace(body, `"stream":true`, `"stream":false`, 1), true)
	if w.Code != 502 {
		t.Fatalf("unadvertised tool returned success: %d %s", w.Code, w.Body)
	}
}

func TestCUHKStableCodePrefix(t *testing.T) {
	for _, text := range []string{"intro\n\n```go\nx()\n\n```", "intro\n\n````markdown\n```\n\n````"} {
		if got := cuhkStablePrefix(text); got != "intro\n\n" {
			t.Fatalf("premature code streaming: %q", got)
		}
	}
}

func TestCUHKMultimodalImageInput(t *testing.T) {
	f := &fakeCUHK{ready: true, replies: []string{"I see a red pixel."}}
	h := cuhkTestHandler(t, f)
	tinyPNG := "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	body := `{"model":"cuhk-auto","messages":[{"role":"user","content":[{"type":"text","text":"What is in this image?"},{"type":"image_url","image_url":{"url":"` + tinyPNG + `"}}]}]}`
	w := cuhkTestRequest(h, body, true)
	if w.Code != 200 || len(f.turns) != 1 || len(f.turns[0].Images) != 1 || f.turns[0].Images[0].Mime != "image/png" {
		t.Fatalf("multimodal image was not forwarded to backend: status=%d turns=%+v body=%s", w.Code, f.turns, w.Body.String())
	}
}

func TestCUHKShadowDOMInChrome(t *testing.T) {
	chrome := os.Getenv("CUHK_TEST_CHROME")
	if chrome == "" {
		t.Skip("set CUHK_TEST_CHROME to run the real Chrome DOM contract test")
	}
	fixture := `<!doctype html><ucs-prosemirror-editor></ucs-prosemirror-editor><div class="turn"><div class="question-block">DO NOT COPY USER TEXT</div><ucs-summary></ucs-summary></div><script>document.querySelector('ucs-summary').attachShadow({mode:'open'}).innerHTML='<p>Ready.</p><pre><code class="language-tool_call">{&quot;name&quot;:&quot;read&quot;,&quot;arguments&quot;:{&quot;path&quot;:&quot;a_b.txt&quot;}}</code></pre>';</script>`
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(fixture))
	}))
	defer site.Close()
	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	opts = append(opts, chromedp.ExecPath(chrome), chromedp.UserDataDir(t.TempDir()))
	alloc, cancelAlloc := chromedp.NewExecAllocator(context.Background(), opts...)
	defer cancelAlloc()
	ctx, cancel := chromedp.NewContext(alloc)
	defer cancel()
	ctx, timeout := context.WithTimeout(ctx, 30*time.Second)
	defer timeout()
	var snap cuhkSnapshot
	if _, err := chromedp.Run(ctx, chromedp.Navigate(site.URL)); err != nil {
		t.Fatal(err)
	}
	snap, err := chromedp.Run(ctx, chromedp.Evaluate[cuhkSnapshot](cuhkSnapshotJS()))
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Editor || snap.Turns != 1 || !strings.Contains(snap.Text, "```tool_call") || !strings.Contains(snap.Text, "a_b.txt") || strings.Contains(snap.Text, "DO NOT COPY") {
		t.Fatalf("bad shadow DOM extraction: %+v", snap)
	}
	// Exercise the real fetch wrapper: native level reaches the request body,
	// while ordinary fetches remain usable and unknown chat envelopes fail.
	fixtureResult, err := chromedp.Run(ctx, chromedp.Evaluate[map[string]interface{}](`(async () => {
 let captured;
 const original=window.fetch;
 window.fetch=async (url, options) => { captured=options?.body;return new Response('{}',{status:200}); };
 (`+cuhkThinkingJS+`)('XHIGH');
 await fetch('/widgetStreamAssist',{method:'POST',body:JSON.stringify({streamAssistRequest:{query:{text:'fixture'},generationSpec:{modelId:'neon'}}})});
 const data=JSON.parse(captured);
 const valid=data.streamAssistRequest.generationSpec.thinkingConfig.thinkingLevel==='XHIGH' && data.streamAssistRequest.generationSpec.modelId==='neon' && window.__cuhkThinking.wire==='XHIGH';
 (`+cuhkThinkingJS+`)('LOW');
 await fetch('/widgetStreamAssist',{method:'POST',body:JSON.stringify({streamAssistRequest:{query:{text:'second turn'}}})});
 const switched=JSON.parse(captured).streamAssistRequest.generationSpec.thinkingConfig.thinkingLevel==='LOW';
 let rejected=false;
 try { await fetch('/widgetStreamAssist',{method:'POST',body:'{}'}); } catch { rejected=true; }
 window.fetch=original;
 return {valid:valid&&switched,rejected};
})()`, chromedp.EvalAwaitPromise))
	if err != nil || fixtureResult["valid"] != true || fixtureResult["rejected"] != true {
		t.Fatalf("native thinking transport failed: %v %v", fixtureResult, err)
	}
	page, cancelPage := chromedp.NewContext(ctx)
	defer cancelPage()
	if err := cuhkStartPage(ctx, page); err != nil {
		t.Fatal(err)
	}
	first, cancelFirst := context.WithTimeout(page, 5*time.Second)
	if _, err := chromedp.Run(first, chromedp.Evaluate[int](`1`)); err != nil {
		t.Fatal(err)
	}
	cancelFirst()
	second, cancelSecond := context.WithTimeout(page, 5*time.Second)
	defer cancelSecond()
	if value, err := chromedp.Run(second, chromedp.Evaluate[int](`2`)); err != nil || value != 2 {
		t.Fatalf("tab did not survive request context cancellation: %v %v", value, err)
	}
}
