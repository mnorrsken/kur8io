// Colors for the values in a YAML text; the editor's own YAML parser does the
// keys. Expressions get the same colors as elsewhere in the UI.

import { celTokens, type CelKind } from './cel';
import { isExpression } from './rulehelp';
import { parseYaml } from './yaml';

export interface Color {
	from: number;
	to: number;
	kind: CelKind;
}

export function colors(text: string): Color[] {
	const out: Color[] = [];
	const lines = parseYaml(text);
	let start = 0;
	const starts = lines.map((l) => {
		const s = start;
		start += l.text.length + 1;
		return s;
	});
	lines.forEach((l, n) => {
		const e = l.entries.at(-1);
		if (!e?.value) return;
		// The value goes on in the lines that follow it.
		let last = n;
		while (lines[last + 1]?.inside === e || (lines[last + 1]?.text.trim() === '' && lines[last + 2]?.inside === e)) last++;
		const from = starts[n] + e.valueCol;
		const to = last === n ? from + e.value.length : starts[last] + lines[last].text.length;
		if (isExpression(e.path)) {
			const quote = /^["']/.exec(e.value)?.[0];
			const inner = quote ? text.slice(from + 1, to).replace(/["']\s*$/, '') : '';
			// With YAML's doubled or escaped quotes inside, the parts cannot be told apart simply.
			if (quote && (inner.includes(quote) || inner.includes('\\'))) {
				out.push({ from, to, kind: 'string' });
				return;
			}
			let at = e.block ? (last > n ? starts[n + 1] : to) : quote ? from + 1 : from;
			for (const t of celTokens(quote ? inner : text.slice(at, to))) {
				if (t.kind) out.push({ from: at, to: at + t.text.length, kind: t.kind });
				at += t.text.length;
			}
		} else if (/^["']/.test(e.value)) {
			out.push({ from, to, kind: 'string' });
		} else if (/^(true|false|null|~|[-+]?\d+(\.\d+)?)$/.test(e.value) && last === n) {
			out.push({ from, to, kind: 'literal' });
		}
	});
	return out;
}

/** The one replacement that turns a text into another; null when they are the same. */
export function change(old: string, now: string): { from: number; to: number; insert: string } | null {
	if (old === now) return null;
	const max = Math.min(old.length, now.length);
	let from = 0;
	while (from < max && old[from] === now[from]) from++;
	let end = 0;
	while (end < max - from && old[old.length - 1 - end] === now[now.length - 1 - end]) end++;
	return { from, to: old.length - end, insert: now.slice(from, now.length - end) };
}
