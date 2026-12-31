import { beforeEach, expect, test, vi } from 'vitest';

class FakeStream extends EventTarget {
	static open: FakeStream[] = [];
	constructor(public url: string) {
		super();
		FakeStream.open.push(this);
	}
	close() {
		FakeStream.open = FakeStream.open.filter((s) => s !== this);
	}
	send(type: string, data: string) {
		this.dispatchEvent(Object.assign(new Event(type), { data }));
	}
}

const newDocument = () => Object.assign(new EventTarget(), { visibilityState: 'visible' });
let doc = newDocument();
let win = new EventTarget();
function show(state: 'visible' | 'hidden') {
	doc.visibilityState = state;
	doc.dispatchEvent(new Event('visibilitychange'));
}

beforeEach(() => {
	vi.resetModules();
	FakeStream.open = [];
	doc = newDocument();
	win = new EventTarget();
	vi.stubGlobal('EventSource', FakeStream);
	vi.stubGlobal('document', doc);
	vi.stubGlobal('addEventListener', win.addEventListener.bind(win));
});

async function started() {
	const { live } = await import('./live.svelte');
	live.start();
	return live;
}

test('a page that nobody sees has no stream, and one that is seen has one', async () => {
	const live = await started();
	win.dispatchEvent(new Event('pageshow')); // comes with every load
	expect(FakeStream.open).toHaveLength(1);
	FakeStream.open[0].send('hello', '1');
	expect(live.connected).toBe(true);

	show('hidden');
	expect(FakeStream.open).toHaveLength(0);
	expect(live.connected).toBe(false);
	show('visible');
	expect(FakeStream.open).toHaveLength(1);

	win.dispatchEvent(new Event('pagehide'));
	expect(FakeStream.open).toHaveLength(0);
	win.dispatchEvent(new Event('pageshow')); // back to a kept page
	expect(FakeStream.open).toHaveLength(1);
});

test('a tab that is opened in the background waits, and loads again when it is seen', async () => {
	doc.visibilityState = 'hidden';
	const live = await started();
	expect(FakeStream.open).toHaveLength(0);
	show('visible');
	expect(FakeStream.open).toHaveLength(1);
	FakeStream.open[0].send('hello', '5');
	expect(live.cluster).toBe(1);
});

test('pages load again after a change, also one that was missed', async () => {
	const live = await started();
	FakeStream.open[0].send('hello', '5');
	expect(live.cluster).toBe(0); // the page has just loaded
	FakeStream.open[0].send('changed', '6');
	expect(live.cluster).toBe(1);

	show('hidden');
	show('visible');
	FakeStream.open[0].send('hello', '6');
	expect(live.cluster).toBe(1); // nothing new
	show('hidden');
	show('visible');
	FakeStream.open[0].send('hello', '2'); // the server started again
	expect(live.cluster).toBe(2);
});
