// Uses generationSpec.thinkingConfig.thinkingLevel, the native field emitted
// by Google's UcsStandaloneUi composer. Only this tab's chat request is changed.
// No credentials are read/exported; unsupported request shapes fail closed.
(level) => {
    window.__cuhkThinking = {level, wire: '', error: '', complete: false, lastFileIds: (window.__cuhkThinking?.lastFileIds) || 0};
    if (window.__cuhkThinkingInstalled) return true;
    window.__cuhkThinkingInstalled = true;
    function prepare(url, body) {
        if (!String(url).includes('/widgetStreamAssist')) return body;
        const state = window.__cuhkThinking;
        try {
            if (body instanceof ArrayBuffer || ArrayBuffer.isView(body)) body = new TextDecoder().decode(body);
            const data = typeof body === 'string' ? JSON.parse(body) : body;
            const request = data?.streamAssistRequest;
            if (!request?.query) throw new Error('Unsupported portal request envelope');
            state.lastFileIds = Array.isArray(request.fileIds) ? request.fileIds.length : 0;
            if (!state.level) return typeof body === 'string' ? body : JSON.stringify(data);
            request.generationSpec = request.generationSpec || {};
            request.generationSpec.thinkingConfig = {thinkingLevel: state.level};
            const encoded = JSON.stringify(data);
            const actual = JSON.parse(encoded).streamAssistRequest.generationSpec.thinkingConfig.thinkingLevel;
            if (actual !== state.level) throw new Error('Native thinkingLevel mismatch');
            state.wire = actual;
            return encoded;
        } catch (_) {
            if (!state.level) return body;
            state.error = state.error || 'Native thinkingLevel was missing from the portal request';
            throw new Error(state.error);
        }
    }
    const originalFetch = window.fetch;
    window.fetch = function(resource, options) {
        const state = window.__cuhkThinking;
        const url = typeof resource === 'string' ? resource : resource?.url;
        const isUpload = /upload|addContextFile|registerContextFile|file/i.test(String(url)) && !String(url).includes('/widgetStreamAssist');
        if (isUpload) window.__cuhkPendingUploads = (window.__cuhkPendingUploads || 0) + 1;
        const body = prepare(url, options?.body);
        return originalFetch.call(this, resource, options ? {...options, body} : options).then(response => {
            if (isUpload) window.__cuhkPendingUploads = Math.max(0, (window.__cuhkPendingUploads || 1) - 1);
            if (String(url).includes('/widgetStreamAssist')) {
                if (!response.ok) state.error = 'Portal rejected the native thinking request (HTTP ' + response.status + ')';
                response.clone().json().then(payload => {
                    for (const item of Array.isArray(payload) ? payload : [payload]) {
                        if (item?.error) state.error = 'Portal rejected the native request: ' + String(item.error.message || item.error.code || 'upstream error').slice(0,300);
                    }
                }).catch(() => {}).finally(() => {state.complete = true;});
            }
            return response;
        }, err => {
            if (isUpload) window.__cuhkPendingUploads = Math.max(0, (window.__cuhkPendingUploads || 1) - 1);
            throw err;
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
        const u = String(urls.get(this));
        const isUpload = /upload|addContextFile|registerContextFile|file/i.test(u) && !u.includes('/widgetStreamAssist');
        if (isUpload) {
            window.__cuhkPendingUploads = (window.__cuhkPendingUploads || 0) + 1;
            this.addEventListener('loadend', () => {
                window.__cuhkPendingUploads = Math.max(0, (window.__cuhkPendingUploads || 1) - 1);
            }, {once:true});
        }
        if (u.includes('/widgetStreamAssist')) {
            const state = window.__cuhkThinking;
            this.addEventListener('loadend', () => {state.complete = true;}, {once:true});
        }
        return originalSend.call(this, prepare(urls.get(this), body));
    };
    return true;
}
