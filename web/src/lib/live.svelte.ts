// Live updates: the server pushes a "changed" event (debounced) whenever a
// Kuratio object changes. Pages refetch when live.cluster changes; the
// Fetcher keeps the old data while it does, so nothing blinks.
//
// Only a page that can be seen has the stream. Over HTTP/1.1 a browser opens
// six connections to a host, for all tabs together, and pages that it keeps to
// go back to count too: with six streams open nothing else would load.

class Live {
	cluster = $state(0);
	connected = $state(false);
	#es: EventSource | null = null;
	/** The server's state that the pages know of. */
	#seen: string | undefined;

	start() {
		if (typeof EventSource === 'undefined') return;
		const follow = () => (document.visibilityState === 'visible' ? this.#open() : this.#close());
		document.addEventListener('visibilitychange', follow);
		addEventListener('pagehide', () => this.#close());
		addEventListener('pageshow', follow);
		// Opened in the background: what it loads now can be old when it is seen.
		if (document.visibilityState !== 'visible') this.#seen = '';
		follow();
	}

	#open() {
		if (this.#es) return;
		const es = new EventSource('/api/v1/stream');
		this.#es = es;
		es.addEventListener('hello', (e) => {
			this.connected = true;
			// Something changed while there was no stream.
			if (this.#seen !== undefined && this.#seen !== e.data) this.cluster++;
			this.#seen = e.data;
		});
		es.addEventListener('changed', (e) => {
			this.#seen = e.data;
			this.cluster++;
		});
		es.onerror = () => (this.connected = false);
		es.onopen = () => (this.connected = true);
	}

	#close() {
		this.#es?.close();
		this.#es = null;
		this.connected = false;
	}
}

export const live = new Live();
