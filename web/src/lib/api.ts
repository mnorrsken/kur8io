// Thin fetch wrapper for the Go API.

import type { Detail, PolicyObject } from './types';

export class APIError extends Error {
	constructor(
		message: string,
		public status: number,
		/** Only a new login helps, and the user must start it. */
		public signin = false
	) {
		super(message);
	}
}

export async function api<T>(path: string, params?: Record<string, string | number | undefined>): Promise<T> {
	let url = '/api/v1/' + path;
	if (params) {
		const sp = new URLSearchParams();
		for (const [k, v] of Object.entries(params)) {
			if (v !== undefined && v !== '') sp.set(k, String(v));
		}
		const s = sp.toString();
		if (s) url += (url.includes('?') ? '&' : '?') + s;
	}
	return handle<T>(await fetch(url, { headers: { Accept: 'application/json' } }));
}

export async function post<T = void>(path: string, body: unknown): Promise<T> {
	return handle<T>(
		await fetch('/api/v1/' + path, {
			method: 'POST',
			headers: { Accept: 'application/json', 'Content-Type': 'application/json' },
			body: JSON.stringify(body)
		})
	);
}

/** The Policy named "cluster", the only one Kuratio reads, or null when there is none. */
export function clusterPolicy(): Promise<Detail<PolicyObject> | null> {
	return api<Detail<PolicyObject>>('policies/cluster').catch((e) => {
		if (e instanceof APIError && e.status === 404) return null;
		throw e;
	});
}

async function handle<T>(res: Response): Promise<T> {
	if (res.status === 401) {
		// OIDC session expired: start a new login and come back here.
		location.href = '/auth/login?rd=' + encodeURIComponent(location.pathname + location.search);
		throw new APIError('login required', 401);
	}
	if (!res.ok) {
		let msg = res.statusText;
		let signin = false;
		try {
			const body = await res.json();
			msg = body.error ?? msg;
			signin = body.signin === true;
		} catch {
			/* not JSON */
		}
		throw new APIError(msg, res.status, signin);
	}
	return res.status === 204 ? (undefined as T) : res.json();
}
