// Live updates: the server pushes a "changed" event (debounced) whenever a
// Kuratio object changes. Pages refetch when live.cluster changes; the
// Fetcher keeps the old data while it does, so nothing blinks.

class Live {
	cluster = $state(0);
	connected = $state(false);
	#es: EventSource | null = null;

	start() {
		if (this.#es || typeof EventSource === 'undefined') return;
		const es = new EventSource('/api/v1/stream');
		this.#es = es;
		es.addEventListener('hello', () => (this.connected = true));
		es.addEventListener('changed', (e) => {
			this.cluster = Number((e as MessageEvent).data) || this.cluster + 1;
		});
		es.onerror = () => (this.connected = false);
		es.onopen = () => (this.connected = true);
	}
}

export const live = new Live();
