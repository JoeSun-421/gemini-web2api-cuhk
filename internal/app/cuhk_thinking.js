// Uses generationSpec.thinkingConfig.thinkingLevel, the native field emitted
// by Google's UcsStandaloneUi composer. Only this tab's chat request is changed.
// No credentials are read/exported; unsupported request shapes fail closed.
(level) => {
    window.__cuhkThinking = {level, wire: '', error: '', complete: false};
    if (window.__cuhkThinkingInstalled) return true;
    window.__cuhkThinkingInstalled = true;
    function prepare(url, body) {
        if (!String(url).includes('/widgetStreamAssist')) return body;
        const state = window.__cuhkThinking;
        if (!state.level) return body;
        try {
            if (body instanceof ArrayBuffer || ArrayBuffer.isView(body)) body = new TextDecoder().decode(body);
            const data = typeof body === 'string' ? JSON.parse(body) : body;
            const request = data?.streamAssistRequest;
            if (!request?.query) throw new Error('Unsupported portal request envelope');
            request.generationSpec = request.generationSpec || {};
            request.generationSpec.thinkingConfig = {thinkingLevel: state.level};
            const encoded = JSON.stringify(data);
            const actual = JSON.parse(encoded).streamAssistRequest.generationSpec.thinkingConfig.thinkingLevel;
            if (actual !== state.level) throw new Error('Native thinkingLevel mismatch');
            state.wire = actual;
            return encoded;
        } catch (_) {
            state.error = state.error || 'Native thinkingLevel was missing from the portal request';
            throw new Error(state.error);
        }
    }
    const originalFetch = window.fetch;
    window.fetch = function(resource, options) {
        const state = window.__cuhkThinking;
        const url = typeof resource === 'string' ? resource : resource?.url;
        const body = prepare(url, options?.body);
        return originalFetch.call(this, resource, options ? {...options, body} : options).then(response => {
            if (String(url).includes('/widgetStreamAssist')) {
                if (!response.ok) state.error = 'Portal rejected the native thinking request (HTTP ' + response.status + ')';
                response.clone().json().then(payload => {
                    for (const item of Array.isArray(payload) ? payload : [payload]) {
                        if (item?.error) state.error = 'Portal rejected the native request: ' + String(item.error.message || item.error.code || 'upstream error').slice(0,300);
                    }
                }).catch(() => {}).finally(() => {state.complete = true;});
            }
            return response;
        });
    };
    const originalOpen = XMLHttpRequest.prototype.open;
    const originalSend = XMLHttpRequest.prototype.send;
    const urls = new WeakMap();
    XMLHttpRequest.prototype.open = function(method, url) {
        urls.set(this, url);
        return originalOpen.apply(this, arguments);
    };
    XMLHttpRequest.prototype.send = function(body) {
        if (String(urls.get(this)).includes('/widgetStreamAssist')) {
            const state = window.__cuhkThinking;
            this.addEventListener('loadend', () => {state.complete = true;}, {once:true});
        }
        return originalSend.call(this, prepare(urls.get(this), body));
    };
    return true;
}
