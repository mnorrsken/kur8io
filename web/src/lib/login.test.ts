import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { renewLogin } from './login';

const replace = vi.fn();

beforeEach(() => {
	const kept = new Map<string, string>();
	vi.stubGlobal('sessionStorage', {
		getItem: (k: string) => kept.get(k) ?? null,
		setItem: (k: string, v: string) => kept.set(k, v),
		removeItem: (k: string) => kept.delete(k)
	});
	vi.stubGlobal('location', { replace });
});

afterEach(() => {
	vi.unstubAllGlobals();
	replace.mockReset();
});

test('renews an ended login once, and again only after one that worked', () => {
	expect(renewLogin('signin', '/remediations/a?b')).toBe(true);
	expect(replace).toHaveBeenCalledWith('/auth/login?rd=%2Fremediations%2Fa%3Fb&silent=1');
	expect(renewLogin('signin', '/remediations/a')).toBe(false);
	expect(renewLogin('signin', '/remediations/other')).toBe(false);
	expect(replace).toHaveBeenCalledTimes(1);

	expect(renewLogin('ok', '/remediations/a')).toBe(false);
	expect(renewLogin('signin', '/remediations/a')).toBe(true);
	expect(replace).toHaveBeenCalledTimes(2);
});

test('leaves the page alone in every other state', () => {
	for (const s of ['ok', 'denied', 'off'] as const) expect(renewLogin(s, '/x')).toBe(false);
	expect(replace).not.toHaveBeenCalled();
});

test('does not renew without storage', () => {
	vi.stubGlobal('sessionStorage', {
		getItem: () => {
			throw new Error('blocked');
		}
	});
	expect(renewLogin('signin', '/x')).toBe(false);
	expect(replace).not.toHaveBeenCalled();
});
