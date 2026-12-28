// Text that is not saved yet. It stays in this browser tab, so that a new login
// or a look at another page does not lose it.

export interface Draft {
	text: string;
	/** Of the object that was edited. */
	version: string;
}

const key = (id: string) => 'kur8io-ui-draft:' + id;

export function readDraft(id: string): Draft | null {
	try {
		const d = JSON.parse(sessionStorage.getItem(key(id)) ?? 'null');
		return typeof d?.text === 'string' && typeof d.version === 'string' ? d : null;
	} catch {
		return null;
	}
}

export function saveDraft(id: string, d: Draft) {
	try {
		sessionStorage.setItem(key(id), JSON.stringify(d));
	} catch {
		/* storage blocked or full */
	}
}

export function dropDraft(id: string) {
	try {
		sessionStorage.removeItem(key(id));
	} catch {
		/* storage blocked */
	}
}
