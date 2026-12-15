// Keep open panels current without replacing the picks form or the live page.
window.communityDrawer = function () {
    let timer, deadlineTimer;
    return {
        openCommunity: false,
        failed: false,
        loading: false,
        initialLoad: true,
        init() {
            const button = this.$el.querySelector('[hx-trigger="load-community"]');
            const panel = this.$el.querySelector('[data-community-list]');
            button.addEventListener('htmx:beforeRequest', () => {
                this.loading = true;
                this.initialLoad = !panel.firstElementChild;
            });
            button.addEventListener('htmx:afterRequest', event => {
                this.loading = false;
                this.failed = !event.detail.successful;
                if (!this.openCommunity || this.failed) return;
                const card = panel.closest('[data-game-id]');
                const shield = card?.querySelector('[data-community-shield]');
                if (shield) shield.hidden = !panel.querySelector('[data-reveal-at]');
                clearTimeout(deadlineTimer);
                const deadline = Number(panel.querySelector('[data-reveal-at]')?.dataset.revealAt);
                const wait = deadline - Date.now();
                if (wait > 0 && wait < 25000) {
                    deadlineTimer = setTimeout(() => this.refreshCommunity(), wait + 250);
                }
            });
        },
        toggleCommunity() {
            this.openCommunity = !this.openCommunity;
            clearInterval(timer);
            clearTimeout(deadlineTimer);
            if (this.openCommunity) {
                this.refreshCommunity();
                timer = setInterval(() => this.refreshCommunity(), 25000);
            } else {
                htmx.trigger(this.$refs.communityButton, 'htmx:abort');
            }
        },
        refreshCommunity() {
            if (this.openCommunity && !document.hidden && !this.loading) {
                htmx.trigger(this.$refs.communityButton, 'load-community');
            }
        },
        destroy() { clearInterval(timer); clearTimeout(deadlineTimer); }
    };
};
