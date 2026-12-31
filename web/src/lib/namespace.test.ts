import { expect, test } from 'vitest';
import { href } from './format';
import { namespaceOf, namespaceQuery, objectPath, pagePath, rowKey } from './namespace';

test('a link of a row leads to its page and its object', () => {
	const link = href('incidents', 'crash loop', 'shop');
	expect(link).toBe('/p/shop/incidents/crash%20loop');
	expect(namespaceOf(link)).toBe('shop');
	expect(pagePath(link)).toBe('/incidents/crash%20loop');
	expect(objectPath('incidents', 'crash loop', 'shop')).toBe('ns/shop/incidents/crash%20loop');
	expect(pagePath('/p/shop/policy')).toBe('/policies/team');
});

test('the addresses of the cluster version stay as they are', () => {
	expect(href('incidents', 'a')).toBe('/incidents/a');
	expect(objectPath('remediations', 'a')).toBe('remediations/a');
	for (const p of ['/', '/policy', '/incidents/p', '/p', '/p/shop']) {
		expect(pagePath(p)).toBe(p);
		expect(namespaceOf(p)).toBeUndefined();
	}
});

test('rules are shared, so their links have no namespace', () => {
	expect(href('checks', 'a')).toBe('/checks/a');
});

test('the same name in two namespaces is two rows', () => {
	expect(rowKey({ namespace: 'a', name: 'x' })).not.toBe(rowKey({ namespace: 'b', name: 'x' }));
});

test('keeps the namespace filter and nothing else', () => {
	expect(namespaceQuery(new URLSearchParams('namespace=a&phase=x&namespace=b'))).toBe('?namespace=a&namespace=b');
	expect(namespaceQuery(new URLSearchParams('q=x'))).toBe('');
});
