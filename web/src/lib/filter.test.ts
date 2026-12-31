import { describe, expect, it } from 'vitest';
import { applyFilters, facetValues, type Facet } from './filter';

type Row = { name: string; phase: string; domain: string };
const rows: Row[] = [
	{ name: 'a-kubelet', phase: 'Resolved', domain: 'node' },
	{ name: 'b-etcd', phase: 'Diagnosed', domain: 'etcd' },
	{ name: 'c-kubelet', phase: 'Diagnosed', domain: 'node' }
];
const facets: Facet<Row>[] = [
	{ key: 'phase', label: 'Phase', get: (r) => r.phase },
	{ key: 'domain', label: 'Domain', get: (r) => r.domain }
];

describe('filters', () => {
	it('counts facet values', () => {
		expect(facetValues(rows, facets[0])).toEqual([
			{ value: 'Diagnosed', count: 2 },
			{ value: 'Resolved', count: 1 }
		]);
	});
	it('applies facets and text together', () => {
		const p = new URLSearchParams('phase=Diagnosed&q=KUBELET');
		expect(applyFilters(rows, p, facets, (r) => [r.name]).map((r) => r.name)).toEqual(['c-kubelet']);
		expect(applyFilters(rows, new URLSearchParams(), facets, (r) => [r.name])).toHaveLength(3);
	});
	it('takes several values of one facet', () => {
		const p = new URLSearchParams('domain=etcd&domain=node&phase=Diagnosed');
		expect(applyFilters(rows, p, facets, (r) => [r.name]).map((r) => r.name)).toEqual(['b-etcd', 'c-kubelet']);
	});
});
