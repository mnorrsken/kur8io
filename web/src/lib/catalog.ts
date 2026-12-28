// The catalog page: which entry a link means, and what to say about it.

import type { Tone } from './status';
import type { Available, CatalogEntry, CatalogExpression } from './types';

type Key = Pick<CatalogEntry, 'from' | 'kind' | 'name'>;

export function catalogHref(e: Key): string {
	return '/catalog/' + [e.from, e.kind.toLowerCase(), e.name].map(encodeURIComponent).join('/');
}

/** The entry of a link made by catalogHref. */
export function findEntry(
	entries: CatalogEntry[],
	from?: string,
	kind?: string,
	name?: string
): CatalogEntry | undefined {
	return entries.find((e) => e.from === from && e.kind.toLowerCase() === kind && e.name === name);
}

/** Whether the cluster can use an entry, in words; undefined for what is part of Kuratio itself. */
export function availableHelp(a: Available | undefined, from: string): { short: string; text: string; tone: Tone } | undefined {
	switch (a) {
		case 'yes':
			return { short: 'available', text: `The plugin ${from} runs in this cluster and offers it.`, tone: 'ok' };
		case 'noPlugin':
			return { short: 'plugin not running', text: `No plugin named ${from} has registered in this cluster.`, tone: 'none' };
		case 'notOffered':
			return { short: 'not in this version', text: `The plugin ${from} runs, but its version does not have it.`, tone: 'warn' };
		case 'notAllowed':
			return {
				short: 'not allowed',
				text: "The Policy's spec.plugins does not list this action, so no runbook may run it.",
				tone: 'warn'
			};
	}
	return undefined;
}

/** The expressions that matter for an entry: a runbook's for an action, else those of its check source. */
export function expressionsFor(e: CatalogEntry, all: CatalogExpression[]): CatalogExpression[] {
	if (e.kind === 'Action') return all.filter((x) => !x.sources?.length);
	const source = e.kind === 'Source' ? e.name : e.from === 'core' ? 'Node' : 'Plugin';
	return all.filter((x) => x.sources?.includes(source));
}
