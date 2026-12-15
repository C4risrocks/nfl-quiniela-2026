// Handle background updates only. Explicit navigation and game selection keep
// their normal HTMX behavior. The server remains authoritative for visibility.
(() => {
    const lastResponse = new WeakMap();

    document.addEventListener('htmx:beforeRequest', event => {
        const {elt, requestConfig} = event.detail;
        if (!elt.hasAttribute('data-live-update')) return;
        const week = requestConfig.triggeringEvent?.detail?.week_num;
        if (document.hidden || (week && elt.dataset.week && Number(elt.dataset.week) !== week)) {
            event.preventDefault();
        }
    });

    document.addEventListener('htmx:beforeSwap', event => {
        const {requestConfig, serverResponse, shouldSwap} = event.detail;
        const source = requestConfig?.elt;
        const isCommunity = event.detail.target?.hasAttribute('data-community-list');
        const root = isCommunity ? event.detail.target : source;
        if (!shouldSwap || (!isCommunity && !root?.hasAttribute('data-live-update'))) return;
        if (isCommunity && !window.Alpine?.morph) return;
        // Never replace the page on a late response, session redirect or error.
        event.detail.shouldSwap = false;
        if (!root.isConnected || !window.Alpine?.morph || !serverResponse ||
            lastResponse.get(root) === serverResponse) return;

        const fragment = document.createElement('template');
        fragment.innerHTML = serverResponse;
        let current = root;
        let next;
        if (isCommunity) {
            if (fragment.content.querySelector('main')) return;
            next = root.cloneNode(false);
            next.append(fragment.content);
        } else if (root.id === 'matrix-table-container' || root.id === 'leaderboard-container') {
            // Match the partial itself, ignoring whitespace around the first table.
            current = root.firstElementChild;
            next = fragment.content.firstElementChild;
            if (!next?.matches('div') || fragment.content.querySelector('main')) return;
        } else {
            next = fragment.content.querySelector(root.id ? '#' + root.id : '[data-live-update]');
        }
        if (!current || !next) return;

        const simulator = root.querySelector('#whatif-banner');
        const priorData = root.querySelector('#whatif-payload-data')?.textContent;
        Alpine.morph(current, next, {
            key: el => el.id || el.dataset?.liveKey,
            updating(from, to, childrenOnly, skip) {
                if (from.nodeType !== 1) return;
                // The drawer fetches its own up-to-date list. Keep its request,
                // scroll position and loading state independent of the scoreboard.
                if (from !== root && from.matches('[data-community-list], script:not([type="application/json"]), #whatif-banner, input, select, textarea')) {
                    skip();
                    return;
                }
                if (from.hasAttribute('data-chart-points') && from.dataset.chartPoints !== to.dataset.chartPoints) {
                    from.dataset.chartPoints = to.dataset.chartPoints;
                }
                if (from === root || from.hasAttribute('x-data')) childrenOnly();
                if (!from.hasAttribute('x-cloak')) to.removeAttribute('x-cloak');
            },
            added(node) {
                if (node.nodeType === 1) htmx.process(node);
            }
        });
        if (simulator && priorData !== root.querySelector('#whatif-payload-data')?.textContent) {
            Alpine.$data(simulator).loadScores(true);
        }
        lastResponse.set(root, serverResponse);
    });
})();
