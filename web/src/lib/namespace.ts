// Kuratio Workloads: where an object is. In the cluster version there is no
// namespace, and every address stays as it is.

const prefix = /^\/p\/([^/]+)(\/.*)$/;

/** The namespace that a page is about: "shop" for /p/shop/incidents/x, or undefined. */
export function namespaceOf(pathname: string): string | undefined {
	const m = prefix.exec(pathname);
	return m ? decodeURIComponent(m[1]) : undefined;
}

/** The route that shows a page: /p/shop/incidents/x is /incidents/x, and a team's Policy has a page of its own. */
export function pagePath(pathname: string): string {
	const m = prefix.exec(pathname);
	if (!m) return pathname;
	return m[2] === '/policy' ? '/policies/team' : m[2];
}

/** The path of an object in the API, without /api/v1/. */
export function objectPath(kind: 'incidents' | 'remediations' | 'policies', name: string, namespace?: string): string {
	const path = `${kind}/${encodeURIComponent(name)}`;
	return namespace ? `ns/${encodeURIComponent(namespace)}/${path}` : path;
}

/** A row's key in a list: names are only unique in their namespace. */
export function rowKey(r: { namespace?: string; name: string }): string {
	return `${r.namespace ?? ''}/${r.name}`;
}

/** The part of a page's address that keeps the namespace filter: "?namespace=a&namespace=b", or "". */
export function namespaceQuery(params: { getAll(key: string): string[] }): string {
	const sp = new URLSearchParams(params.getAll('namespace').map((n) => ['namespace', n]));
	return sp.size ? '?' + sp : '';
}
