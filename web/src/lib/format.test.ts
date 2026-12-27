import { describe, expect, it } from 'vitest';
import { age, ago, between, duration, durationMs, runsOn, targetText } from './format';

describe('duration', () => {
	it('parses Go durations', () => {
		expect(durationMs('1h0m0s')).toBe(3_600_000);
		expect(durationMs('1m30s')).toBe(90_000);
		expect(durationMs('250ms')).toBe(250);
		expect(durationMs('nonsense')).toBeNull();
		expect(durationMs('5x')).toBeNull();
	});
	it('shortens for display', () => {
		expect(duration('168h0m0s')).toBe('7d');
		expect(duration('1h30m0s')).toBe('1h 30m');
		expect(duration('30s')).toBe('30s');
		expect(duration('0s')).toBe('0s');
		expect(duration('odd')).toBe('odd');
		expect(duration(undefined)).toBe('');
	});
});

describe('age', () => {
	const now = Date.parse('2026-01-10T12:00:00Z');
	it.each([
		['2026-01-10T11:59:54Z', '<1m'],
		['2026-01-10T11:59:00.200Z', '<1m'],
		['2026-01-10T11:59:00Z', '1m'],
		['2026-01-10T11:00:01Z', '59m'],
		['2026-01-10T11:00:00Z', '1h'],
		['2026-01-09T12:00:00Z', '1d'],
		['2026-01-10T12:00:03Z', '<1m'],
		['', '']
	])('%s is %s', (iso, want) => expect(age(iso, now)).toBe(want));
});

describe('ago', () => {
	it('is relative to now', () => {
		const now = Date.parse('2026-01-01T12:00:00Z');
		expect(ago('2026-01-01T11:55:00Z', now)).toMatch(/5 minutes ago/);
		expect(ago('2026-01-01T11:59:01Z', now)).toBe('<1m ago');
		expect(ago('2026-01-01T12:00:02Z', now)).toBe('<1m ago');
		expect(ago('2026-01-01T12:00:40Z', now)).toBe('in <1m');
		expect(ago('', now)).toBe('');
	});
});

describe('runsOn', () => {
	it('names the controller and the agent', () => {
		expect(runsOn(['controller'], 'worker-2')).toBe('the controller');
		expect(runsOn(['agent'])).toBe('the node agent');
		expect(runsOn(['controller', 'agent'], 'worker-2')).toBe('the controller and the agent on worker-2');
		expect(runsOn([])).toBe('');
	});
});

describe('targetText', () => {
	it('names namespaced and cluster targets', () => {
		expect(targetText({ kind: 'Pod', namespace: 'kube-system', name: 'dns-1' })).toBe('Pod kube-system/dns-1');
		expect(targetText({ kind: 'Node', name: 'worker-2' })).toBe('Node worker-2');
	});
});

describe('between', () => {
	const t0 = '2026-01-01T10:00:00Z';
	it.each([
		['2026-01-01T10:00:00Z', '0s'],
		['2026-01-01T09:59:00Z', '0s'],
		['2026-01-01T10:00:40Z', '40s'],
		['2026-01-01T10:02:20Z', '2m 20s'],
		['2026-01-02T11:05:09Z', '1d 1h'],
		[undefined, '']
	])('%s', (to, want) => expect(between(t0, to)).toBe(want));
});
