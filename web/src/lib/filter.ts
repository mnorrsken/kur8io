// List filters kept in the URL: one exact-match parameter per facet, plus
// "q" for text search over the fields a page names.

export interface Facet<T> {
	key: string;
	label: string;
	get: (row: T) => string | undefined;
}

export function facetValues<T>(rows: T[], f: Facet<T>): { value: string; count: number }[] {
	const counts = new Map<string, number>();
	for (const r of rows) {
		const v = f.get(r);
		if (v) counts.set(v, (counts.get(v) ?? 0) + 1);
	}
	return [...counts].map(([value, count]) => ({ value, count })).sort((a, b) => a.value.localeCompare(b.value));
}

/** The part of URLSearchParams the filters read. */
export interface Params {
	get(key: string): string | null;
}

export function applyFilters<T>(
	rows: T[],
	params: Params,
	facets: Facet<T>[],
	text: (row: T) => (string | undefined)[]
): T[] {
	const q = (params.get('q') ?? '').trim().toLowerCase();
	const active = facets.filter((f) => params.get(f.key));
	return rows.filter((r) => {
		for (const f of active) if (f.get(r) !== params.get(f.key)) return false;
		if (!q) return true;
		return text(r).some((s) => s?.toLowerCase().includes(q));
	});
}
