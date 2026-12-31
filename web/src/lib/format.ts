import type { Action, Target } from './types';

const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: 'auto' });

/** "<1m ago", "3 minutes ago", "in 2 hours". */
export function ago(iso?: string, now = Date.now()): string {
	if (!iso) return '';
	const t = new Date(iso).getTime();
	if (!t || t < 0) return '';
	const s = (t - now) / 1000;
	const abs = Math.abs(s);
	// A few seconds ahead is a clock that differs, not the future.
	if (abs < 60) return s > 5 ? 'in <1m' : '<1m ago';
	if (abs < 3600) return rtf.format(Math.round(s / 60), 'minute');
	if (abs < 86400) return rtf.format(Math.round(s / 3600), 'hour');
	return rtf.format(Math.round(s / 86400), 'day');
}

/** The time since, as short as it gets: "<1m", "3m", "2h", "5d". For narrow table columns. */
export function age(iso?: string, now = Date.now()): string {
	if (!iso) return '';
	const t = new Date(iso).getTime();
	if (!t || t < 0) return '';
	// A clock that is a bit ahead gives a time in the future: that is "<1m".
	const s = Math.max(0, Math.floor((now - t) / 1000));
	if (s < 60) return '<1m';
	if (s < 3600) return `${Math.floor(s / 60)}m`;
	if (s < 86400) return `${Math.floor(s / 3600)}h`;
	return `${Math.floor(s / 86400)}d`;
}

/** The time between two moments in the two largest units: "40s", "2m 20s", "1h 5m". */
export function between(from?: string, to?: string): string {
	const s = Math.floor((new Date(to ?? '').getTime() - new Date(from ?? '').getTime()) / 1000);
	if (!(s > 0)) return s <= 0 ? '0s' : '';
	return duration(s + 's').split(' ').slice(0, 2).join(' ');
}

/** Local date and time to the second, for tooltips and history. */
export function datetime(iso?: string): string {
	if (!iso) return '';
	const d = new Date(iso);
	return isNaN(d.getTime()) ? iso : d.toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'medium' });
}

/** "Pod kube-system/coredns-x", "Node worker-2". */
export function targetText(t?: Target): string {
	if (!t) return '';
	return `${t.kind} ${t.namespace ? t.namespace + '/' : ''}${t.name}`;
}

/** Parses a Go duration ("1h0m0s", "30s", "168h") into milliseconds. */
export function durationMs(d?: string): number | null {
	if (!d) return null;
	const re = /(\d+(?:\.\d+)?)(ns|us|µs|ms|s|m|h)/g;
	const unit: Record<string, number> = { ns: 1e-6, us: 1e-3, µs: 1e-3, ms: 1, s: 1e3, m: 6e4, h: 3.6e6 };
	let total = 0;
	let seen = 0;
	for (const m of d.matchAll(re)) {
		total += Number(m[1]) * unit[m[2]];
		seen += m[0].length;
	}
	return seen === d.length ? total : null;
}

/** Shortens a Go duration for display: "1h0m0s" → "1h", "168h0m0s" → "7d". */
export function duration(d?: string): string {
	const ms = durationMs(d);
	if (ms === null) return d ?? '';
	if (ms === 0) return '0s';
	const parts: string[] = [];
	let rest = Math.round(ms / 1000);
	for (const [u, n] of [
		['d', 86400],
		['h', 3600],
		['m', 60],
		['s', 1]
	] as const) {
		if (rest >= n) {
			parts.push(Math.floor(rest / n) + u);
			rest %= n;
		}
	}
	return parts.join(' ') || d!;
}

/** Who runs a runbook's steps, in words: "the controller", "the agent on worker-2" or both. */
export function runsOn(who: string[], node?: string): string {
	return who.map((w) => (w === 'agent' ? (node ? `the agent on ${node}` : 'the node agent') : `the ${w}`)).join(' and ');
}

export function qs(params: Record<string, string | number | undefined>): string {
	const sp = new URLSearchParams();
	for (const [k, v] of Object.entries(params)) if (v !== undefined && v !== '') sp.set(k, String(v));
	const s = sp.toString();
	return s ? '?' + s : '';
}

/** The page of an object. Only what belongs to a team in Kuratio Workloads has a namespace. */
export function href(kind: 'incidents' | 'remediations', name: string, namespace?: string): string;
export function href(kind: 'groups' | 'checks' | 'runbooks' | 'nodes', name: string): string;
export function href(kind: string, name: string, namespace?: string): string {
	return `${namespace ? '/p/' + encodeURIComponent(namespace) : ''}/${kind}/${encodeURIComponent(name)}`;
}
