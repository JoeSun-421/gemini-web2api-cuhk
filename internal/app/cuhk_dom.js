// Adapted from lalalalahu/gemini-ent-web-proxy (MIT).
// License: third_party/gemini-ent-web-proxy-LICENSE.
(turnEl) => {
    // Deep Shadow-DOM query helper so Stop buttons and busy indicators inside ucs-* shadow roots are never missed
    function querySelectorAllDeep(root, selector) {
        const results = [];
        function walk(node) {
            if (!node) return;
            if (node.matches && node.matches(selector)) results.push(node);
            if (node.shadowRoot) walk(node.shadowRoot);
            for (const child of node.children || []) walk(child);
        }
        walk(root);
        return results;
    }

    const stopButtons = querySelectorAllDeep(
        document,
        '.send-button.stop, md-icon-button.send-button.stop, [data-aria-label="Stop"], [aria-label="Stop"], button[aria-label*="Stop"]'
    );
    const hasStop = stopButtons.some(btn => btn.offsetParent !== null || btn.getClientRects().length > 0);

    let hasStopIcon = false;
    querySelectorAllDeep(document, '.send-button md-icon, md-icon-button md-icon, md-icon').forEach(icon => {
        if ((icon.textContent || '').trim().toLowerCase() === 'stop') {
            hasStopIcon = true;
        }
    });

    const nl = String.fromCharCode(10);
    const backtick = String.fromCharCode(96);
    const fence = backtick + backtick + backtick;

    function extractPlainText(node) {
        if (!node) return '';
        if (node.nodeType === Node.TEXT_NODE) {
            return node.textContent || '';
        }
        let out = '';
        if (node.shadowRoot) out += extractPlainText(node.shadowRoot);
        if (node.childNodes) {
            for (let c of node.childNodes) out += extractPlainText(c);
        }
        return out;
    }

    function detectCodeLanguage(node) {
        const cls = ((node.className && typeof node.className === 'string') ? node.className : '') + ' ' +
                    ((node.firstElementChild && typeof node.firstElementChild.className === 'string') ? node.firstElementChild.className : '');
        const match = cls.match(/language-([a-zA-Z0-9_+-]+)/i) || cls.match(/lang-([a-zA-Z0-9_+-]+)/i);
        if (match) return match[1];
        const dataLang = node.getAttribute('data-language') || node.getAttribute('lang') || '';
        return dataLang.trim();
    }

    function getDeepMarkdown(node, inPre = false, listType = null, listDepth = 0, olIndex = 1) {
        if (!node) return '';
        let tag = '';
        if (node.nodeType === Node.ELEMENT_NODE) {
            const cls = (typeof node.className === 'string') ? node.className.toLowerCase() : '';
            tag = (node.tagName || '').toLowerCase();
            const role = node.getAttribute('role') || '';

            // Skip controls, icons, and progress noise
            if (cls.includes('working-on-it-footer') || cls.includes('working-on-it-spark') || tag === 'ucs-lottie-animation') return '';
            if (['svg', 'button', 'menu', 'md-menu', 'md-icon', 'img', 'style', 'script'].includes(tag) || tag.includes('button') || tag.includes('chip')) return '';
            if (role === 'progressbar') return '';
            if (node.getAttribute('aria-hidden') === 'true' || cls.includes('sr-only')) return '';

            // Skip user query blocks, skill badges, and UI chrome, but DO NOT skip assistant content sections
            const isExcludedClass = [
                'question-block', 'question-wrapper', 'user-query', 'user-message',
                'suggested-question', 'suggestions', 'followup', 'follow-up',
                'diagnostic', 'thought-bubble', 'thinking', 'work-status', 'loading-spinner',
                'spark-icon', 'table-actions', 'citation-slot', 'code-header', 'copy-button',
                'skill-used', 'skill-chip', 'skill-badge', 'skill-card', 'skill-invocation', 'skill-header'
            ].some(c => cls.includes(c));
            if (
                isExcludedClass ||
                tag.includes('suggestion') ||
                tag.includes('followup') ||
                tag.includes('thinking') ||
                tag.includes('skill')
            ) return '';

            // Handle fenced code blocks (<pre> or custom code block elements)
            if (tag === 'pre' || cls.includes('code-block') || tag === 'ucs-code-block') {
                const codeEl = node.querySelector('code') || node;
                const lang = detectCodeLanguage(codeEl) || detectCodeLanguage(node);
                const rawCode = extractPlainText(codeEl).replace(/\r/g, '').replace(/^\n+|\n+$/g, '');
                if (!rawCode) return '';
                if (tag === 'pre' && !node.querySelector('code') && !cls.includes('code') && !rawCode.includes(nl)) {
                    return rawCode + nl;
                }
                // Use 4-backtick fence if the code itself contains triple backticks
                const activeFence = rawCode.includes(fence) ? (fence + backtick) : fence;
                return nl + activeFence + lang + nl + rawCode + nl + activeFence + nl;
            }

            // Handle inline <code>
            if (tag === 'code' && !inPre) {
                const inlineCode = extractPlainText(node).trim();
                if (!inlineCode) return '';
                if (inlineCode.includes(nl)) {
                    const lang = detectCodeLanguage(node);
                    const activeFence = inlineCode.includes(fence) ? (fence + backtick) : fence;
                    return nl + activeFence + lang + nl + inlineCode + nl + activeFence + nl;
                }
                if (inlineCode.includes(fence)) {
                    return fence + backtick + ' ' + inlineCode + ' ' + fence + backtick;
                }
                if (inlineCode.includes(backtick)) {
                    return backtick + backtick + ' ' + inlineCode + ' ' + backtick + backtick;
                }
                return backtick + inlineCode + backtick;
            }
        }

        if (node.nodeType === Node.TEXT_NODE) {
            const txt = node.textContent || '';
            const trimmedLower = txt.trim().toLowerCase();
			if (trimmedLower === 'opens in a new tab') return '';
            if (trimmedLower === 'spark') return '';
            if (/^working on the request\s*(\(\d+\s*s\))?$/i.test(txt.trim())) return '';
            if (/^skill used(?:\s*[a-z0-9_.:-]+)?$/i.test(txt.trim())) return '';
            // Ignore inter-element HTML indentation text nodes so they never trigger 4-space Markdown code blocks
            if (/^[ \t]*\r?\n[ \t\r\n]*$/.test(txt)) return '';
            return txt;
        }

        if (tag === 'br') return nl;
        if (tag === 'hr') return nl + '---' + nl;

        // Explicitly extract <table> so DOM indentation never splits headers or rows
        if (tag === 'table') {
            const rows = [];
            function collectRows(n) {
                if (!n) return;
                if (n.shadowRoot) collectRows(n.shadowRoot);
                if (n.childNodes) {
                    for (let c of n.childNodes) {
                        if (c.nodeType === Node.ELEMENT_NODE) {
                            const cTag = (c.tagName || '').toLowerCase();
                            if (cTag === 'tr') {
                                rows.push(c);
                            } else if (['thead', 'tbody', 'tfoot', 'slot'].includes(cTag)) {
                                collectRows(c);
                            }
                        }
                    }
                }
            }
            collectRows(node);
            if (rows.length === 0) return '';

            const tableLines = [];
            rows.forEach((tr, rowIdx) => {
                const cells = Array.from(tr.children || []).filter(
                    c => c.tagName && ['TD', 'TH'].includes(c.tagName.toUpperCase())
                );
                if (cells.length === 0) return;
                const cellStrings = cells.map(cell => {
                    let cellMd = '';
                    if (cell.shadowRoot) cellMd += getDeepMarkdown(cell.shadowRoot, inPre, listType, listDepth, 1);
                    if (cell.childNodes) {
                        for (let ch of cell.childNodes) {
                            cellMd += getDeepMarkdown(ch, inPre, listType, listDepth, 1);
                        }
                    }
                    return cellMd.trim().replace(/\s*\n+\s*/g, ' ');
                });
                tableLines.push('| ' + cellStrings.join(' | ') + ' |');
                if (rowIdx === 0) {
                    tableLines.push('| ' + cells.map(() => ':---').join(' | ') + ' |');
                }
            });
            return tableLines.length > 0 ? (nl + nl + tableLines.join(nl) + nl + nl) : '';
        }

        const isListContainer = (tag === 'ul' || tag === 'ol');
        const nextListType = (tag === 'ul') ? 'ul' : (tag === 'ol' ? 'ol' : listType);
        const nextListDepth = isListContainer ? listDepth + 1 : listDepth;

        let text = '';
        if (node.shadowRoot) {
            text += getDeepMarkdown(node.shadowRoot, inPre, nextListType, nextListDepth, 1);
        }
        if (node.childNodes) {
            let currentOlIdx = 1;
            for (let child of node.childNodes) {
                const childTag = (child.nodeType === Node.ELEMENT_NODE && child.tagName) ? child.tagName.toLowerCase() : '';
                text += getDeepMarkdown(child, inPre, nextListType, nextListDepth, currentOlIdx);
                if (childTag === 'li') currentOlIdx++;
            }
        }

        // Format Markdown structural tags
        if (tag === 'h1') return nl + '# ' + text.trim() + nl;
        if (tag === 'h2') return nl + '## ' + text.trim() + nl;
        if (tag === 'h3') return nl + '### ' + text.trim() + nl;
        if (tag === 'h4') return nl + '#### ' + text.trim() + nl;
        if (tag === 'h5') return nl + '##### ' + text.trim() + nl;
        if (tag === 'h6') return nl + '###### ' + text.trim() + nl;
        if (tag === 'strong' || tag === 'b') return text.trim() ? '**' + text.trim() + '**' : '';
        if (tag === 'em' || tag === 'i') return text.trim() ? '*' + text.trim() + '*' : '';
        if (tag === 'a') {
            const href = node.getAttribute('href');
            return (href && text.trim() && !href.startsWith('javascript:')) ? '[' + text.trim() + '](' + href + ')' : text;
        }
        if (tag === 'li') {
            const indent = '  '.repeat(Math.max(0, listDepth - 1));
            const prefix = (listType === 'ol') ? (olIndex + '. ') : '- ';
            return indent + prefix + text.trim() + nl;
        }
        if (tag === 'blockquote') {
            return nl + text.trim().split(nl).map(line => '> ' + line).join(nl) + nl;
        }
        if (['p', 'div', 'ul', 'ol'].includes(tag)) {
            return text + nl;
        }
        return text;
    }

    function filterTopLevelNodes(nodes) {
        return nodes.filter((node, i) => !nodes.some((other, j) => {
            if (i === j) return false;
            let cur = node.parentNode || node.host;
            while (cur) {
                if (cur === other) return true;
                cur = cur.parentNode || cur.host;
            }
            return false;
        }));
    }

    let rawText = "";
    // Collect top-level summary / streamer blocks across light and shadow DOM inside turnEl
    const summaries = filterTopLevelNodes(
        querySelectorAllDeep(turnEl, 'ucs-summary, .summary, [data-message-author-role="assistant"]')
    );
    if (summaries.length > 0) {
        summaries.forEach(s => {
            rawText += getDeepMarkdown(s) + nl;
        });
    } else {
        const streamers = filterTopLevelNodes(querySelectorAllDeep(turnEl, 'ucs-text-streamer'));
        if (streamers.length > 0) {
            streamers.forEach(s => {
                rawText += getDeepMarkdown(s) + nl;
            });
        } else {
            rawText = getDeepMarkdown(turnEl);
        }
    }

    const busyElements = querySelectorAllDeep(
        turnEl,
        '[aria-busy="true"], [role="progressbar"], ucs-lottie-animation, .working-on-it-spark'
    );
    const hasActiveWork = busyElements.length > 0;

    return {
        isGenerating: hasStop || hasStopIcon,
        hasActiveWork,
        text: rawText,
        length: rawText.length
    };
}
