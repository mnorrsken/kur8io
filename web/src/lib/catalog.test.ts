import { describe, expect, it } from 'vitest';
import { availableHelp, catalogHref, expressionsFor, findEntry } from './catalog';
import type { CatalogEntry, CatalogExpression } from './types';

function entry(kind: CatalogEntry['kind'], from: string, name: string): CatalogEntry {
	return { kind, from, name, known: true, runsIn: [], params: [], results: [], notes: [], checks: [], runbooks: [] };
}

describe('catalog', () => {
	// The source and the action are both called Plugin.
	const entries = [entry('Source', 'core', 'Plugin'), entry('Action', 'core', 'Plugin'), entry('Probe', 'ceph', 'Health')];

	it('finds the entry that a link names', () => {
		for (const e of entries) {
			const [, , from, kind, name] = catalogHref(e).split('/');
			expect(findEntry(entries, from, kind, name)).toBe(e);
		}
		expect(findEntry(entries, 'core', 'probe', 'Health')).toBeUndefined();
	});

	it('says why a plugin entry cannot be used', () => {
		expect(availableHelp('noPlugin', 'ceph')?.text).toContain('ceph');
		expect(availableHelp('notAllowed', 'ceph')?.tone).toBe('warn');
		expect(availableHelp(undefined, 'core')).toBeUndefined();
	});

	it('picks the expressions of the entry', () => {
		const all: CatalogExpression[] = [
			{ where: 'nodes', sources: ['Node', 'Plugin'], variables: [] },
			{ where: 'objects', sources: ['Kubernetes'], variables: [] },
			{ where: 'when', variables: [] }
		];
		const where = (e: CatalogEntry) => expressionsFor(e, all).map((x) => x.where);
		expect(where(entry('Source', 'core', 'Kubernetes'))).toEqual(['objects']);
		expect(where(entry('Probe', 'core', 'Memory'))).toEqual(['nodes']);
		expect(where(entry('Probe', 'ceph', 'Health'))).toEqual(['nodes']);
		expect(where(entry('Action', 'ceph', 'RestartDaemon'))).toEqual(['when']);
	});
});
