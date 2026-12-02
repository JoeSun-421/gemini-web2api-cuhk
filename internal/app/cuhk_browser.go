package app

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

const cuhkModelID = "cuhk-auto"

// CUHKConfig uses a dedicated Chrome profile. Portal credentials stay in Chrome;
// consumer Gemini cookies, account pools and anonymous fallback are never used.
type CUHKConfig struct {
	Enabled           bool   `json:"enabled"`
	PortalURL         string `json:"portal_url"`
	WorkforceProvider string `json:"workforce_provider,omitempty"`
	ProfileDir        string `json:"profile_dir"`
	ChromePath        string `json:"chrome_path,omitempty"`
	APIKeyFile        string `json:"api_key_file"`
	Headless          bool   `json:"headless"`
	TimeoutSec        int    `json:"timeout_sec,omitempty"`
	QuietPeriodMS     int    `json:"quiet_period_ms,omitempty"`
}

func validateCUHKConfig(c CUHKConfig) error {
	u, err := url.Parse(c.PortalURL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" {
		return errors.New("portal_url must be an HTTPS Enterprise portal URL without embedded credentials")
	}
	switch u.Hostname() {
	case "vertexaisearch.cloud.google", "vertexaisearch.cloud.google.com":
	default:
		return errors.New("portal_url must use the vertexaisearch.cloud.google[.com] Enterprise host")
	}
	path := strings.TrimPrefix(strings.TrimPrefix(u.Path, "/us"), "/eu")
	if !strings.HasPrefix(path, "/home/cid/") || strings.TrimPrefix(path, "/home/cid/") == "" {
		return errors.New("portal_url must identify an Enterprise /home/cid/ application")
	}
	if u.Port() != "" && u.Port() != "443" {
		return errors.New("portal_url must use HTTPS port 443")
	}
	if !filepath.IsAbs(c.ProfileDir) || !filepath.IsAbs(c.APIKeyFile) {
		return errors.New("profile_dir and api_key_file must be absolute local paths")
	}
	if c.TimeoutSec < 0 || c.TimeoutSec > 900 || c.QuietPeriodMS < 0 || c.QuietPeriodMS > 30000 {
		return errors.New("invalid CUHK timeout or quiet period")
	}
	provider := c.WorkforceProvider
	if provider != "" {
		parts := strings.Split(provider, "/")
		if len(parts) != 6 || parts[0] != "locations" || parts[1] != "global" || parts[2] != "workforcePools" || parts[3] == "" || parts[4] != "providers" || parts[5] == "" {
			return errors.New("workforce_provider must use locations/global/workforcePools/POOL/providers/PROVIDER")
		}
	}
	return nil
}

// CUHK publishes this provider in its official Education AI service entry link.
// A copied app URL only carries an ephemeral csesidx and cannot discover SSO in
// a fresh browser profile. Never ask the user to guess a workforce provider.
func cuhkCanonicalPortal(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	query := u.Query()
	query.Del("csesidx")
	u.RawQuery = query.Encode()
	return u.String()
}

func cuhkLoginURL(c CUHKConfig) string {
	provider := c.WorkforceProvider
	if provider == "" {
		provider = "locations/global/workforcePools/cuhklogin/providers/cuhksts"
	}
	u := url.URL{Scheme: "https", Host: "auth.cloud.google", Path: "/signin/" + provider}
	u.RawQuery = url.Values{"continueUrl": {cuhkCanonicalPortal(c.PortalURL)}, "hl": {"en_US"}}.Encode()
	return u.String()
}

type cuhkStatus struct {
	State         string `json:"state"`
	Ready         bool   `json:"ready"`
	SelectedModel string `json:"selected_model,omitempty"`
	ThinkingLevel string `json:"thinking_level,omitempty"`
	Error         string `json:"error,omitempty"`
}

type cuhkReply struct {
	Text            string
	Emitted         string
	ConversationURL string
}

type cuhkModel struct {
	ID             string   `json:"id"`
	Label          string   `json:"label"`
	Description    string   `json:"description,omitempty"`
	ThinkingLevels []string `json:"thinking_levels,omitempty"`
}

type cuhkBackend interface {
	Generate(context.Context, cuhkTurn, func(string)) (cuhkReply, error)
	Status() cuhkStatus
	Models() []cuhkModel
}

var errCUHKLogin = errors.New("CUHK login is required in the dedicated Chrome window")

//go:embed cuhk_dom.js
var cuhkExtractor string

//go:embed cuhk_thinking.js
var cuhkThinkingJS string

// Deep queries deliberately visit each element once, including open shadow roots.
const cuhkDeepQuery = `function deep(selector, root=document) {
 const out=[];
 function walk(n) {
  if (!n) return;
  if (n.matches && n.matches(selector)) out.push(n);
  if (n.shadowRoot) walk(n.shadowRoot);
  for (const child of n.children || []) walk(child);
 }
 walk(root); return out;
}`

type cuhkSnapshot struct {
	Editor          bool   `json:"editor"`
	Turns           int    `json:"turns"`
	Text            string `json:"text"`
	Generating      bool   `json:"generating"`
	Busy            bool   `json:"busy"`
	SelectedModel   string `json:"selected_model"`
	ThinkingWire    string `json:"thinking_wire"`
	ThinkingError   string `json:"thinking_error"`
	PortalError     string `json:"portal_error"`
	TurnKey         string `json:"turn_key"`
	RequestComplete bool   `json:"request_complete"`
}

func cuhkSnapshotJS() string {
	return `(() => {` + cuhkDeepQuery + `
 const turns=deep('.turn');
 const last=turns[turns.length-1];
 const result=last ? (` + cuhkExtractor + `)(last) : {};
 window.__cuhkTurns=window.__cuhkTurns||new WeakMap();window.__cuhkTurnCount=window.__cuhkTurnCount||0;
 if(last && !window.__cuhkTurns.has(last)) window.__cuhkTurns.set(last,++window.__cuhkTurnCount);
 const turnKey=last ? (last.id||last.getAttribute('data-turn-id')||String(window.__cuhkTurns.get(last))) : '';
 const text=(result.text||'').trim();
 const failed=/^(?:Gemini couldn.t respond|Something went wrong before Gemini started writing)/i.test(text);
 return {editor:deep('ucs-prosemirror-editor').length>0, turns:turns.length,
 text, turn_key:turnKey, generating:!!result.isGenerating,
 busy:!!result.hasActiveWork,
 selected_model:(deep('.model-selector-label')[0]?.textContent||'').trim(),
 thinking_wire:window.__cuhkThinking?.wire||'',thinking_error:window.__cuhkThinking?.error||'',request_complete:!!window.__cuhkThinking?.complete,
 portal_error:failed ? text.slice(0,400) : deep('[role="alert"],.error-message,.error-text').filter(e=>e.getClientRects().length).map(e=>(e.innerText||e.textContent||'').trim()).filter(Boolean).join(' ').slice(0,400)};
})()`
}

type cuhkBrowser struct {
	config      CUHKConfig
	mu          sync.RWMutex
	startMu     sync.Mutex
	status      cuhkStatus
	ctx         context.Context
	cancel      context.CancelFunc
	allocCancel context.CancelFunc
	turn        chan struct{}
	models      []cuhkModel
	pages       map[string]*cuhkPage
}

type cuhkPage struct {
	ctx    context.Context
	cancel context.CancelFunc
	used   time.Time
}

func cuhkStartPage(requestCtx context.Context, page context.Context) error {
	// CDP's event reader inherits the context of its first Run. Initialize it
	// under the tab lifetime, before any individual request's timeout context.
	started := make(chan error, 1)
	go func() { _, err := chromedp.Run(page, chromedp.Evaluate[bool](`true`)); started <- err }()
	select {
	case err := <-started:
		return err
	case <-requestCtx.Done():
		return requestCtx.Err()
	case <-time.After(20 * time.Second):
		return errors.New("Cannot initialize the session's browser tab")
	}
}

func (b *cuhkBrowser) conversationURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	base, _ := url.Parse(b.config.PortalURL)
	if err != nil || u.Scheme != "https" || u.User != nil || (u.Hostname() != "vertexaisearch.cloud.google" && u.Hostname() != "vertexaisearch.cloud.google.com") {
		return "", errors.New("Saved conversation URL is not a CUHK portal URL")
	}
	trim := func(p string) string { return strings.TrimPrefix(strings.TrimPrefix(p, "/us"), "/eu") }
	path, basePath := trim(u.Path), trim(base.Path)
	if path != basePath && !strings.HasPrefix(path, basePath+"/") {
		return "", errors.New("Saved conversation belongs to another application")
	}
	return cuhkCanonicalPortal(raw), nil
}

// Only one browser tab per live client session; evicted tabs are restored by URL.
func (b *cuhkBrowser) page(root context.Context, turn cuhkTurn) (*cuhkPage, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pages == nil {
		b.pages = map[string]*cuhkPage{}
	}
	if p := b.pages[turn.SessionKey]; turn.SessionKey != "" && p != nil && p.ctx.Err() == nil {
		p.used = time.Now()
		return p, false, nil
	}
	if turn.Resume && turn.ConversationURL == "" {
		return nil, false, errors.New("The previous Google conversation link is unavailable; refusing to create a replacement chat")
	}
	if turn.ConversationURL != "" {
		if _, err := b.conversationURL(turn.ConversationURL); err != nil {
			return nil, false, err
		}
	}
	if len(b.pages) >= 8 {
		oldKey := ""
		var oldest *cuhkPage
		for key, p := range b.pages {
			if oldest == nil || p.used.Before(oldest.used) {
				oldKey, oldest = key, p
			}
		}
		delete(b.pages, oldKey)
		oldest.cancel()
	}
	ctx, cancel := chromedp.NewContext(root)
	p := &cuhkPage{ctx: ctx, cancel: cancel, used: time.Now()}
	if turn.SessionKey != "" {
		b.pages[turn.SessionKey] = p
	}
	return p, true, nil
}

func newCUHKBrowser(c CUHKConfig) *cuhkBrowser {
	c.PortalURL = cuhkCanonicalPortal(c.PortalURL)
	return &cuhkBrowser{config: c, status: cuhkStatus{State: "starting"}, turn: make(chan struct{}, 1), models: []cuhkModel{{ID: cuhkModelID, Label: "Auto"}}}
}

func (b *cuhkBrowser) Models() []cuhkModel {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return append([]cuhkModel(nil), b.models...)
}

const cuhkMenuJS = `function itemText(root) {
 if(!root) return '';
 if(root.nodeType===Node.TEXT_NODE) return root.textContent||'';
 const tag=(root.tagName||'').toLowerCase();
 if(['md-icon','svg','style','script','md-tooltip'].includes(tag)) return '';
 let text=root.shadowRoot ? itemText(root.shadowRoot) : '';
 for(const child of root.childNodes||[]) text+=itemText(child);
 if(['div','p','span','slot'].includes(tag)) text+='\n';
 return text;
}
function visibleModels() {
 return deep('md-menu-item,[role="menuitem"],[role="menuitemradio"],[role="option"]')
 .filter(e=>e.getClientRects().length && !e.disabled && e.getAttribute('aria-disabled')!=='true')
 .map(e=>({element:e,text:itemText(e).trim()})).filter(x=>x.text);
}`

func cuhkOpenModelMenu(ctx context.Context) error {
	for start := time.Now(); time.Since(start) < 5*time.Second; {
		clicked, err := chromedp.Run(ctx, chromedp.Evaluate[bool](`(() => {`+cuhkDeepQuery+`
 const b=deep('#model-selector-menu-anchor,.action-model-selector')[0];
 if(!b || !b.getClientRects().length) return false;
 const menu=deep('.model-selector-menu')[0];
 if(!menu?.open) b.click();return true;
})()`))
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
		if clicked {
			return nil
		}
	}
	return errors.New("CUHK model selector was not found")
}

func (b *cuhkBrowser) discoverModels(ctx context.Context) {
	if cuhkOpenModelMenu(ctx) != nil {
		return
	}
	defer func() { _, _ = chromedp.Run(ctx, chromedp.KeyEvent(kb.Escape)) }()
	var labels []string
	for started := time.Now(); time.Since(started) < 10*time.Second; {
		var err error
		labels, err = chromedp.Run(ctx, chromedp.Evaluate[[]string](`(() => {`+cuhkDeepQuery+cuhkMenuJS+`
 return visibleModels().map(x=>x.text);
})()`))
		if err != nil {
			return
		}
		if len(labels) > 1 {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
		_ = cuhkOpenModelMenu(ctx)
	}
	models := []cuhkModel{{ID: cuhkModelID, Label: "Auto"}}
	seen := map[string]bool{cuhkModelID: true}
	slug := regexp.MustCompile(`[^a-z0-9]+`)
	for _, text := range labels {
		lines := strings.Split(text, "\n")
		label := ""
		for _, line := range lines {
			if line = strings.TrimSpace(line); line != "" {
				label = line
				break
			}
		}
		if label == "" || strings.EqualFold(label, "Auto") {
			continue
		}
		id := "cuhk-" + strings.Trim(slug.ReplaceAllString(strings.ToLower(label), "-"), "-")
		if id == "cuhk-" || seen[id] {
			continue
		}
		seen[id] = true
		models = append(models, cuhkModel{ID: id, Label: label, Description: text, ThinkingLevels: cuhkThinkingLevels(id)})
	}
	b.mu.Lock()
	b.models = models
	b.mu.Unlock()
}

func (b *cuhkBrowser) RefreshModels(requestCtx context.Context) {
	select {
	case b.turn <- struct{}{}:
		defer func() { <-b.turn }()
	case <-requestCtx.Done():
		return
	}
	b.mu.RLock()
	root, ready := b.ctx, b.status.Ready
	b.mu.RUnlock()
	if root == nil || !ready {
		return
	}
	ctx, cancel := context.WithTimeout(root, 15*time.Second)
	defer cancel()
	stop := context.AfterFunc(requestCtx, cancel)
	defer stop()
	b.discoverModels(ctx)
}

// Gemini 3+ uses discrete levels; Gemini 2.5 uses token budgets instead.
// These are native transport options, not prompt-based thinking instructions.
func cuhkThinkingLevels(id string) []string {
	switch id {
	// The university widget's enum rejects XHIGH even though the Neon model API
	// supports it. Do not advertise API-only levels as portal capabilities.
	case "cuhk-gemini-4-neon", "cuhk-gemini-4-hydrogen", "cuhk-gemini-4-carbon", "cuhk-gemini-4-argon", "cuhk-gemini-3-8-flash", "cuhk-gemini-3-7-flash", "cuhk-gemini-3-5-flash", "cuhk-gemini-3-1-pro":
		return []string{"low", "medium", "high"}
	default:
		return nil
	}
}

func cuhkSelectModel(ctx context.Context, label string) error {
	if err := cuhkOpenModelMenu(ctx); err != nil {
		return err
	}
	encoded, _ := json.Marshal(label)
	clicked, err := chromedp.Run(ctx, chromedp.Evaluate[bool](`(() => {`+cuhkDeepQuery+cuhkMenuJS+`
 const wanted=`+string(encoded)+`;
 const choice=visibleModels().find(x=>x.text.split('\n').map(s=>s.trim()).filter(Boolean)[0]===wanted);
 if(!choice) return false;choice.element.click();return true;
})()`))
	if err != nil || !clicked {
		return errors.New("The requested CUHK model is not selectable; no Auto fallback was attempted")
	}
	for start := time.Now(); time.Since(start) < 5*time.Second; {
		snap, err := chromedp.Run(ctx, chromedp.Evaluate[cuhkSnapshot](cuhkSnapshotJS()))
		if err != nil {
			return err
		}
		if strings.EqualFold(strings.Join(strings.Fields(snap.SelectedModel), " "), strings.Join(strings.Fields(label), " ")) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return errors.New("CUHK portal did not confirm the requested model; prompt was not sent")
}

// Capabilities inspects only visible model/thinking controls, never chat history
// or credentials. It lets a client distinguish UI-exposed knobs from API-only
// features instead of advertising unsupported reasoning levels.
func (b *cuhkBrowser) Capabilities(requestCtx context.Context, modelID string) (map[string]interface{}, error) {
	select {
	case b.turn <- struct{}{}:
		defer func() { <-b.turn }()
	case <-requestCtx.Done():
		return nil, requestCtx.Err()
	}
	b.mu.RLock()
	root, ready := b.ctx, b.status.Ready
	b.mu.RUnlock()
	if !ready || root == nil {
		return nil, errCUHKLogin
	}
	ctx, cancel := context.WithTimeout(root, 20*time.Second)
	defer cancel()
	stop := context.AfterFunc(requestCtx, cancel)
	defer stop()
	if modelID != "" && modelID != cuhkModelID {
		label := ""
		for _, model := range b.Models() {
			if model.ID == modelID {
				label = model.Label
				break
			}
		}
		if label == "" {
			return nil, errors.New("Requested model was not discovered in this account")
		}
		if err := cuhkSelectModel(ctx, label); err != nil {
			return nil, err
		}
	}
	result, err := chromedp.Run(ctx, chromedp.Evaluate[map[string]interface{}](`(() => {`+cuhkDeepQuery+`
 const visible=e=>e.getClientRects().length && getComputedStyle(e).visibility!=='hidden';
 const components=deep('*').filter(e=>visible(e) && /think|reason|model-selector/i.test(e.localName+' '+String(e.className||'')))
 .map(e=>({tag:e.localName,classes:String(e.className||''),text:(e.innerText||e.textContent||'').trim().slice(0,1200)}));
 const controls=deep('[aria-label="Choose thinking level"],ucs-model-thinking-selector')
 .filter(e=>visible(e))
 .map(e=>({tag:e.localName,label:e.getAttribute('aria-label')||'',text:(e.innerText||e.textContent||'').trim().slice(0,300)}));
 return {selected_model:(deep('.model-selector-label')[0]?.textContent||'').trim(),components,controls,
 thinking_transport:'generationSpec.thinkingConfig.thinkingLevel',
 thinking_selector_visible:controls.length>0};
})()`))
	if err == nil {
		label, _ := result["selected_model"].(string)
		b.setState(cuhkStatus{State: "ready", Ready: true, SelectedModel: label})
	}
	return result, err
}

func (b *cuhkBrowser) Status() cuhkStatus {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.status
}

func (b *cuhkBrowser) Sessions(ctx context.Context) []map[string]interface{} {
	b.mu.RLock()
	pages := map[string]context.Context{}
	for key, p := range b.pages {
		pages[key] = p.ctx
	}
	b.mu.RUnlock()
	out := []map[string]interface{}{}
	for key, page := range pages {
		read, cancel := context.WithTimeout(page, 2*time.Second)
		snap, err := chromedp.Run(read, chromedp.Evaluate[cuhkSnapshot](cuhkSnapshotJS()))
		cancel()
		item := map[string]interface{}{"session": key, "available": err == nil}
		if err == nil {
			item["turns"] = snap.Turns
			item["last_turn"] = snap.TurnKey
			item["response_chars"] = len(snap.Text)
			item["busy"] = snap.Busy
			item["generating"] = snap.Generating
			item["thinking"] = snap.ThinkingWire
			item["error"] = snap.PortalError + snap.ThinkingError
		}
		out = append(out, item)
	}
	return out
}

func (b *cuhkBrowser) setState(s cuhkStatus) {
	b.mu.Lock()
	b.status = s
	b.mu.Unlock()
}

func (b *cuhkBrowser) loginFlag() string {
	return filepath.Join(b.config.ProfileDir, ".cuhk-authenticated")
}

func (b *cuhkBrowser) Close() {
	b.startMu.Lock()
	defer b.startMu.Unlock()
	b.mu.Lock()
	root, cancel, alloc := b.ctx, b.cancel, b.allocCancel
	b.ctx = nil
	b.cancel = nil
	b.allocCancel = nil
	b.status = cuhkStatus{State: "stopped"}
	b.mu.Unlock()
	if root != nil {
		closing, cancelClose := context.WithTimeout(root, 10*time.Second)
		_ = chromedp.Cancel(closing)
		cancelClose()
	}
	if cancel != nil {
		cancel()
	}
	if alloc != nil {
		alloc()
	}
}

// Start never reads another browser's profile or asks the user to export cookies.
// A visible first login is followed by a restart using the same private profile.
func (b *cuhkBrowser) Start(visible bool) {
	b.startMu.Lock()
	defer b.startMu.Unlock()
	b.mu.Lock()
	oldCtx, cancel, alloc := b.ctx, b.cancel, b.allocCancel
	b.status = cuhkStatus{State: "starting"}
	b.ctx = nil
	b.mu.Unlock()
	if oldCtx != nil {
		closing, cancelClose := context.WithTimeout(oldCtx, 10*time.Second)
		_ = chromedp.Cancel(closing)
		cancelClose()
	}
	if cancel != nil {
		cancel()
	}
	if alloc != nil {
		alloc()
	}
	if err := os.MkdirAll(b.config.ProfileDir, 0700); err != nil {
		b.setState(cuhkStatus{State: "error", Error: "Cannot create the dedicated Chrome profile"})
		return
	}
	_, flagErr := os.Stat(b.loginFlag())
	headless := b.config.Headless && !visible && flagErr == nil
	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	opts = append(opts, chromedp.UserDataDir(b.config.ProfileDir), chromedp.Flag("headless", headless),
		chromedp.Flag("disable-background-timer-throttling", true), chromedp.WindowSize(1280, 900))
	if b.config.ChromePath != "" {
		opts = append(opts, chromedp.ExecPath(b.config.ChromePath))
	}
	allocator, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	ctx, tabCancel := chromedp.NewContext(allocator)
	b.mu.Lock()
	b.ctx = ctx
	b.cancel = tabCancel
	b.allocCancel = allocCancel
	b.mu.Unlock()
	entry := b.config.PortalURL
	if !headless {
		entry = cuhkLoginURL(b.config)
	}
	if _, err := chromedp.Run(ctx, chromedp.Navigate(entry)); err != nil {
		b.setState(cuhkStatus{State: "error", Error: "Cannot open the CUHK portal in dedicated Chrome"})
		return
	}
	b.setState(cuhkStatus{State: "waiting_for_login"})
	go b.watchLogin(ctx, headless)
}

func (b *cuhkBrowser) watchLogin(ctx context.Context, headless bool) {
	start := time.Now()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		var snap cuhkSnapshot
		poll, cancel := context.WithTimeout(ctx, 5*time.Second)
		snap, err := chromedp.Run(poll, chromedp.Evaluate[cuhkSnapshot](cuhkSnapshotJS()))
		cancel()
		if err == nil && snap.Editor {
			if err := os.WriteFile(b.loginFlag(), []byte("authenticated\n"), 0600); err != nil {
				b.setState(cuhkStatus{State: "error", Error: "Cannot persist the local login marker"})
				return
			}
			if !headless && b.config.Headless {
				go b.Start(false)
				return
			}
			b.discoverModels(ctx)
			b.setState(cuhkStatus{State: "ready", Ready: true, SelectedModel: snap.SelectedModel})
			return
		}
		if headless && time.Since(start) > 25*time.Second {
			_ = os.Remove(b.loginFlag())
			go b.Start(true)
			return
		}
	}
}

func (b *cuhkBrowser) Generate(requestCtx context.Context, turn cuhkTurn, onDelta func(string)) (reply cuhkReply, err error) {
	modelID, prompt, thinking := turn.Model, turn.Prompt, turn.Thinking
	select {
	case b.turn <- struct{}{}:
		defer func() { <-b.turn }()
	case <-requestCtx.Done():
		return reply, requestCtx.Err()
	}
	b.mu.RLock()
	root, ready := b.ctx, b.status.Ready
	b.mu.RUnlock()
	if !ready || root == nil {
		return reply, errCUHKLogin
	}
	page, fresh, err := b.page(root, turn)
	if err != nil {
		return reply, err
	}
	if turn.SessionKey == "" {
		defer page.cancel()
	}
	if fresh {
		if err = cuhkStartPage(requestCtx, page.ctx); err != nil {
			page.cancel()
			return reply, err
		}
	}
	defer func() {
		read, cancelRead := context.WithTimeout(page.ctx, 2*time.Second)
		defer cancelRead()
		if location, e := chromedp.Run(read, chromedp.Evaluate[string](`location.href`)); e == nil {
			reply.ConversationURL, _ = b.conversationURL(location)
		}
	}()
	timeout := b.config.TimeoutSec
	if timeout == 0 {
		timeout = 600
	}
	ctx, cancel := context.WithTimeout(page.ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	stop := context.AfterFunc(requestCtx, cancel)
	defer stop()
	if fresh {
		entry := turn.ConversationURL
		if entry == "" {
			entry = b.config.PortalURL
		}
		if _, err = chromedp.Run(ctx, chromedp.Navigate(entry)); err != nil {
			return reply, errors.New("CUHK portal navigation failed")
		}
	}
	var before cuhkSnapshot
	for started := time.Now(); ; {
		if before, err = chromedp.Run(ctx, chromedp.Evaluate[cuhkSnapshot](cuhkSnapshotJS())); err != nil {
			return reply, errors.New("Cannot inspect CUHK chat editor")
		}
		if before.Editor && (!fresh || !turn.Resume || before.Turns > 0) {
			break
		}
		if time.Since(started) > 25*time.Second {
			if before.Editor && turn.Resume {
				return reply, errors.New("The saved Google conversation has not loaded; refusing to create a replacement chat")
			}
			b.setState(cuhkStatus{State: "login_required"})
			return reply, errCUHKLogin
		}
		select {
		case <-ctx.Done():
			return reply, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
	if before.Generating || before.Busy {
		return reply, errors.New("The previous turn in this session is still generating; retry after it finishes")
	}
	requestedLabel := ""
	if modelID != cuhkModelID {
		for _, model := range b.Models() {
			if model.ID == modelID {
				requestedLabel = model.Label
				break
			}
		}
		if requestedLabel == "" {
			return reply, errors.New("Requested CUHK model was not discovered in this account")
		}
		if err = cuhkSelectModel(ctx, requestedLabel); err != nil {
			return reply, err
		}
	}
	{
		level, _ := json.Marshal(strings.ToUpper(thinking))
		if _, err = chromedp.Run(ctx, chromedp.Evaluate[bool](`(() => {`+cuhkDeepQuery+`return (`+cuhkThinkingJS+`)(`+string(level)+`);})()`)); err != nil {
			return reply, errors.New("Cannot apply native portal thinking control; prompt was not sent")
		}
	}
	encoded, _ := json.Marshal(prompt)
	insert := `(() => {` + cuhkDeepQuery + `
 const box=deep('ucs-prosemirror-editor')[0];
 const edit=deep('[contenteditable="true"]',box)[0] || box;
 if(!edit) throw new Error('No editor');
 edit.focus();document.execCommand('selectAll',false,null);document.execCommand('delete',false,null);
 const text=` + string(encoded) + `;
 const data=new DataTransfer();data.setData('text/plain',text);
 edit.dispatchEvent(new ClipboardEvent('paste',{clipboardData:data,bubbles:true,cancelable:true}));
 if(!(edit.textContent||'').trim()) document.execCommand('insertText',false,text);
 // ProseMirror encodes line breaks as block boundaries. Compare all other
 // characters so a UI paste cap cannot silently discard part of a transcript.
 const normalize=s=>s.replace(/[\r\n\u200b]/g,'').trim();
 return normalize(edit.textContent||'')===normalize(text);
})()`
	var inserted bool
	if inserted, err = chromedp.Run(ctx, chromedp.Evaluate[bool](insert)); err != nil || !inserted {
		return reply, errors.New("CUHK editor did not retain the complete prompt; request was not sent (possible portal input limit)")
	}
	if len(turn.Images) > 0 {
		type encodedImg struct {
			Name string `json:"name"`
			Mime string `json:"mime"`
			B64  string `json:"b64"`
		}
		var payload []encodedImg
		for i, img := range turn.Images {
			name := img.Name
			if name == "" {
				name = fmt.Sprintf("image%d.png", i+1)
			}
			mime := img.Mime
			if mime == "" {
				mime = "image/png"
			}
			payload = append(payload, encodedImg{
				Name: name,
				Mime: mime,
				B64:  base64.StdEncoding.EncodeToString(img.Data),
			})
		}
		imgsJSON, _ := json.Marshal(payload)
		attachJS := `(() => {` + cuhkDeepQuery + `
 const box=deep('ucs-prosemirror-editor')[0];
 const edit=deep('[contenteditable="true"]',box)[0] || box;
 if(!edit) throw new Error('No editor');
 edit.focus();
 const imgs=` + string(imgsJSON) + `;
 const files=imgs.map(img => {
  const bin=atob(img.b64);
  const bytes=new Uint8Array(bin.length);
  for(let i=0;i<bin.length;i++) bytes[i]=bin.charCodeAt(i);
  return new File([bytes], img.name, {type: img.mime});
 });
 const fileInput=deep('input[type="file"]')[0];
 if(fileInput) {
  const dt=new DataTransfer();
  files.forEach(f=>dt.items.add(f));
  fileInput.files=dt.files;
  fileInput.dispatchEvent(new Event('change',{bubbles:true}));
  return true;
 }
 const dt=new DataTransfer();
 files.forEach(f=>dt.items.add(f));
 edit.dispatchEvent(new ClipboardEvent('paste',{clipboardData:dt,bubbles:true,cancelable:true}));
 edit.dispatchEvent(new DragEvent('drop',{dataTransfer:dt,bubbles:true,cancelable:true}));
 return true;
})()`
		var attached bool
		if attached, err = chromedp.Run(ctx, chromedp.Evaluate[bool](attachJS)); err != nil || !attached {
			return reply, errors.New("Cannot attach image(s) to CUHK chat editor")
		}
		for waitStart := time.Now(); time.Since(waitStart) < 20*time.Second; {
			select {
			case <-ctx.Done():
				return reply, ctx.Err()
			case <-time.After(350 * time.Millisecond):
			}
			readyToSubmit, _ := chromedp.Run(ctx, chromedp.Evaluate[bool](`(() => {`+cuhkDeepQuery+`
 const spinners=deep('[role="progressbar"],md-circular-progress,md-linear-progress,.loading-spinner,.uploading').filter(e=>e.getClientRects().length);
 const btn=deep('.send-button.submit, button[aria-label="Submit"], button[aria-label="Send"]').find(e=>e.getClientRects().length && !e.disabled);
 const pending=window.__cuhkPendingUploads||0;
 return spinners.length===0 && pending===0 && !!btn;
})()`))
			if readyToSubmit && time.Since(waitStart) >= 1200*time.Millisecond {
				break
			}
		}
	}
	var clicked bool
	submit := `(() => {` + cuhkDeepQuery + `
 const button=deep('.send-button.submit, button[aria-label="Submit"], button[aria-label="Send"]')
 .find(e=>e.getClientRects().length && !e.disabled);
 if(!button) return false;button.click();return true;
})()`
	if clicked, err = chromedp.Run(ctx, chromedp.Evaluate[bool](submit)); err != nil {
		return reply, errors.New("Cannot submit the CUHK prompt")
	}
	if !clicked {
		if _, err = chromedp.Run(ctx, chromedp.KeyEvent(kb.Enter)); err != nil {
			return reply, errors.New("Cannot submit the CUHK prompt")
		}
	}
	quiet := time.Duration(b.config.QuietPeriodMS) * time.Millisecond
	if quiet == 0 {
		quiet = 3500 * time.Millisecond
	}
	started, lastChange := time.Now(), time.Now()
	previous := ""
	for {
		select {
		case <-ctx.Done():
			return reply, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
		var snap cuhkSnapshot
		if snap, err = chromedp.Run(ctx, chromedp.Evaluate[cuhkSnapshot](cuhkSnapshotJS())); err != nil {
			return reply, errors.New("CUHK response extraction failed")
		}
		if snap.ThinkingError != "" {
			return reply, errors.New("Portal thinking verification failed: " + snap.ThinkingError)
		}
		newTurn := snap.Turns > before.Turns || (snap.TurnKey != "" && snap.TurnKey != before.TurnKey) || snap.RequestComplete
		if snap.PortalError != "" && newTurn {
			return reply, errors.New("CUHK portal error: " + snap.PortalError)
		}
		if !newTurn {
			continue
		}
		if thinking != "" && snap.Text != "" && snap.ThinkingWire != strings.ToUpper(thinking) {
			return reply, errors.New("Portal did not send the requested native thinking level; refusing unverified output")
		}
		if snap.Text != previous {
			previous = snap.Text
			lastChange = time.Now()
		}
		if onDelta != nil {
			stable := cuhkStablePrefix(snap.Text)
			if len(stable) > len(reply.Emitted) && strings.HasPrefix(stable, reply.Emitted) {
				onDelta(stable[len(reply.Emitted):])
				reply.Emitted = stable
			}
		}
		if strings.TrimSpace(snap.Text) != "" && !snap.Generating && !snap.Busy && (turn.SessionKey == "" || snap.RequestComplete) && time.Since(lastChange) >= quiet && time.Since(started) >= 2*time.Second {
			if requestedLabel != "" && !strings.EqualFold(strings.Join(strings.Fields(snap.SelectedModel), " "), strings.Join(strings.Fields(requestedLabel), " ")) {
				return reply, errors.New("The CUHK model selection changed during generation; refusing a potential fallback")
			}
			reply.Text = strings.TrimSpace(snap.Text)
			b.setState(cuhkStatus{State: "ready", Ready: true, SelectedModel: snap.SelectedModel, ThinkingLevel: strings.ToLower(snap.ThinkingWire)})
			return reply, nil
		}
	}
}

// Only completed paragraphs outside an unfinished code block can be streamed.
// DOM Markdown is reconstructed each poll; emitting its temporary closing fence
// would corrupt code when more tokens are appended inside that block.
func cuhkStablePrefix(text string) string {
	cut := strings.LastIndex(text, "\n\n")
	if cut < 0 {
		return ""
	}
	cut += 2
	open := -1
	offset := 0
	fenceLength := 0
	for _, line := range strings.Split(text[:cut], "\n") {
		trimmed := strings.TrimSpace(line)
		count := len(trimmed) - len(strings.TrimLeft(trimmed, "`"))
		if count >= 3 {
			if open < 0 {
				open = offset
				fenceLength = count
			} else if count >= fenceLength && strings.TrimSpace(trimmed[count:]) == "" {
				open = -1
				fenceLength = 0
			}
		}
		offset += len(line) + 1
	}
	if open >= 0 {
		cut = open
	}
	return text[:cut]
}

func cuhkBindAddress(host string, port int) (string, error) {
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return "", errors.New("CUHK mode binds only to a loopback IP address")
	}
	return net.JoinHostPort(host, fmt.Sprint(port)), nil
}
