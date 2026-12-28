import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';
import { helpAt, problems, suggest, type RuleContext, type Schema } from './rulehelp';
import type { Catalog, CatalogEntry } from './types';

// The schemas of fixture mode: those of the Kuratio version in go.mod.
const schemas: Record<string, Schema> = JSON.parse(
	readFileSync(new URL('../../../internal/fixture/schemas.json', import.meta.url), 'utf8')
);
const field = (name: string) => ({ name, type: 'map', description: 'about ' + name });
const entry = (e: Partial<CatalogEntry>) => ({ from: 'core', results: [], ...e }) as CatalogEntry;
const catalog: Catalog = {
	version: 'v0',
	entries: [
		entry({ kind: 'Probe', name: 'DNS', results: [field('ok'), field('latencyMs')] }),
		entry({ kind: 'Probe', from: 'ceph', name: 'Health', results: [field('state')] }),
		entry({ kind: 'Action', from: 'ceph', name: 'RestartDaemon' }),
		entry({ kind: 'Action', from: 'cnpg', name: 'RestartReplica' })
	],
	expressions: [
		{ where: 'Check faultWhen and evidence', sources: ['Kubernetes'], variables: [field('object')] },
		{ where: 'Check faultWhen and evidence, with aggregate', sources: ['Kubernetes'], variables: [field('objects')] },
		{ where: 'Check faultWhen and evidence', sources: ['Node', 'Plugin'], variables: [field('result')] },
		{ where: 'Runbook diagnosis.when', variables: [field('incident')] },
		{ where: 'Runbook step preconditions', variables: [field('targetObject')] }
	]
};
const ctx = (resource: string): RuleContext => ({
	spec: schemas[resource],
	catalog,
	checks: [
		{ name: 'b', domain: 'node' },
		{ name: 'a', domain: 'etcd' }
	],
	runbooks: [{ name: 'fix', domain: 'node' }]
});

function at<T>(f: (c: RuleContext, text: string, line: number, col: number) => T, resource: string, text: string): T {
	const [before, after] = text.split('¦');
	const lines = before.split('\n');
	return f(ctx(resource), before + after, lines.length - 1, lines.at(-1)!.length);
}
const labels = (resource: string, text: string) => at(suggest, resource, text)?.options.map((o) => o.label);
const node = 'spec:\n  source:\n    type: Node\n    node:\n      probe: DNS\n';

describe('suggest', () => {
	it('gives the fields that are not there yet', () => {
		const got = labels('checks', 'spec:\n  domain: x\n  ¦\n  interval: 1m\n');
		expect(got).toContain('severity');
		expect(got).not.toContain('domain');
		expect(got).not.toContain('interval');
	});
	it('starts objects and lists with the right indent', () => {
		const insert = (label: string) =>
			at(suggest, 'checks', 'spec:\n  ¦')!.options.find((o) => o.label === label)!.insert;
		expect(insert('source')).toBe('source:\n    ');
		expect(insert('evidence')).toBe('evidence:\n  - ');
		expect(insert('interval')).toBe('interval: ');
	});
	it('changes only the name of a field that has a value', () => {
		const got = at(suggest, 'checks', 'spec:\n  inter¦vall: 1m')!;
		expect([got.from, got.to]).toEqual([2, 11]);
		expect(got.options.find((o) => o.label === 'interval')!.insert).toBeUndefined();
	});
	it.each([
		['checks', 'spec:\n  severity: ¦', ['critical', 'warning', 'info']],
		['checks', 'spec:\n  severity: cr¦', ['critical', 'warning', 'info']],
		['checks', 'spec:\n  domain: ¦', ['etcd', 'node']],
		['checks', 'spec:\n  interval: ¦', ['30s']],
		['checks', 'spec:\n  evidence:\n  - ¦', ['expression', 'name']],
		['checks', 'spec:\n  evidence:\n  - name: x\n    ¦', ['expression']],
		['checks', 'spec:\n  source:\n    plugin:\n      plugin: ceph\n      probe: ¦', ['Health']],
		['runbooks', 'spec:\n  offline: ¦', ['true', 'false']],
		['runbooks', 'spec:\n  diagnosis:\n    checks:\n    - ¦', ['a', 'b']],
		['runbooks', 'spec:\n  steps:\n  - action:\n      plugin:\n        action: ¦\n        plugin: cnpg', ['RestartReplica']],
		['policies', 'spec:\n  autoApprove:\n  - ¦', ['fix']],
		['policies', 'spec:\n  plugins:\n  - name: ceph\n    actions:\n    - ¦', ['RestartDaemon']],
		['policies', 'spec:\n  plugins:\n  - name: ¦', ['ceph', 'cnpg']],
		['checks', node + '  faultWhen: result.¦', ['ok', 'latencyMs']],
		['checks', node + '  faultWhen: "!result.la¦"', ['ok', 'latencyMs']],
		['checks', node + "  faultWhen: result.x == 'a ¦'", undefined],
		['checks', node + "  faultWhen: result.x == 'a¦", undefined],
		['checks', 'metadata:\n  ¦', undefined],
		['checks', 'spec:\n  domain: x\n    ¦', undefined],
		['checks', 'spec:\n  source:\n    kubernetes:\n      labelSelector:\n        matchLabels:\n          ¦', undefined]
	])('%s %j', (resource, text, want) => expect(labels(resource, text)).toEqual(want));

	it.each([
		['checks', node + '  faultWhen: ¦', 'result'],
		['checks', node + '  faultWhen: |-\n    true &&\n    ¦', 'result'],
		['checks', 'spec:\n  source:\n    type: Kubernetes\n  faultWhen: ¦', 'object'],
		['checks', 'spec:\n  source:\n    kubernetes:\n      aggregate:\n        kind: X\n    type: Kubernetes\n  faultWhen: ¦', 'objects'],
		['runbooks', 'spec:\n  diagnosis:\n    when: ¦', 'incident'],
		['runbooks', 'spec:\n  steps:\n  - preconditions:\n    - ¦', 'targetObject']
	])('variables of %s %j', (resource, text, want) => {
		const got = at(suggest, resource, text)!.options;
		expect(got.filter((o) => o.kind === 'variable').map((o) => o.label)).toEqual([want]);
		expect(got.map((o) => o.label)).toContain('has');
	});
	const own = node + "  variables:\n  - name: a\n    expression: result.ok\n  - name: b\n    expression: '¦'\n  - expression: |-\n      x\n    name: c\n";
	it.each([
		['faultWhen', own.replace('¦', '') + '  faultWhen: size(variables.¦)', ['a', 'b', 'c']],
		['the start of a name', own.replace('¦', '') + '  faultWhen: "!variables.a¦"', ['a', 'b', 'c']],
		['evidence', own.replace('¦', '') + '  evidence:\n  - name: x\n    expression: variables.¦', ['a', 'b', 'c']],
		['nodeName', own.replace('¦', '').replace('    type:', '    kubernetes:\n      nodeName: variables.¦\n    type:'), ['a', 'b', 'c']],
		['a variable: only those before it', own.replace('¦', 'variables.¦'), ['a']],
		['a variable reads the result too', own.replace('¦', 'result.¦'), ['ok', 'latencyMs']],
		['where cannot read them', own.replace('¦', '').replace('    type:', '    kubernetes:\n      aggregate:\n        where: variables.¦\n    type:'), undefined],
		['a field of that name', own.replace('¦', '') + '  faultWhen: object.variables.¦', undefined],
		['a runbook', 'spec:\n  diagnosis:\n    when: variables.¦', undefined]
	])("the check's own variables in %s", (_, text, want) => {
		const got = at(suggest, text.includes('diagnosis') ? 'runbooks' : 'checks', text)?.options.filter((o) => o.kind === 'variable');
		expect(got?.length ? got.map((o) => o.label) : undefined).toEqual(want);
	});
	it('replaces the whole value', () => {
		const got = at(suggest, 'checks', 'spec:\n  severity: war¦ning # why')!;
		expect([got.from, got.to]).toEqual([12, 19]);
	});
	it('replaces only the last word of an expression', () => {
		expect(at(suggest, 'checks', node + '  faultWhen: result.ok && re¦')!.from).toBe(26);
		expect(labels('checks', node + '  faultWhen: result.pods.ex¦')).toContain('exists');
	});
});

describe('helpAt', () => {
	it('explains a field', () => {
		const h = at(helpAt, 'checks', 'spec:\n  sever¦ity: info')!;
		expect(h.path).toBe('spec.severity');
		expect(h.schema.default).toBe('warning');
		expect(h.schema.description).toBeTruthy();
	});
	it('lists the fields of an object, and which are set', () => {
		const h = at(helpAt, 'checks', 'spec:\n  evidence:\n  - name: x\n    ¦')!;
		expect(h.path).toBe('spec.evidence[0]');
		expect(h.fields.map((f) => [f.name, f.set, f.required])).toEqual([
			['expression', false, true],
			['name', true, true]
		]);
	});
	it('shows what an expression can read, and the catalog entry', () => {
		const h = at(helpAt, 'checks', node + '  faultWhen: |-\n    tr¦ue')!;
		expect(h.variables.map((v) => v.name)).toEqual(['result']);
		expect(h.results.map((v) => v.name)).toEqual(['ok', 'latencyMs']);
		expect(at(helpAt, 'checks', node.replace('DNS', 'D¦NS'))!.entry?.name).toBe('DNS');
	});
	it('has nothing outside of spec', () => expect(at(helpAt, 'checks', 'metadata:\n  na¦me: x')).toBeUndefined());
});

describe('problems', () => {
	const messages = (resource: string, text: string) => problems(ctx(resource), text).map((p) => `${p.line}:${p.from}-${p.to} ${p.message}`);
	it.each([
		['policies', 'spec:\n  pausd: true', ['1:2-7 pausd is not a field here']],
		['policies', 'spec:\n  paused: yep', ['1:10-13 must be true or false']],
		['policies', 'spec:\n  rateLimits:\n    maxActionsPerHour: many', ['2:23-27 must be a whole number']],
		['policies', 'spec:\n  defaultMode: "enforced"', ['1:15-25 must be one of observe, suggest, enforce']],
		['policies', 'spec:\n  paused: true\n  paused: false', ['2:2-8 paused is there twice']],
		['checks', 'spec:\n  domain: x\n  faultWhen: "true"', ['0:0-4 missing: source']],
		['checks', node + '  domain: x\n  faultWhen: |-\n    a: b\n', []],
		['checks', 'metadata:\n  labels:\n    anything: x\nspec:', []],
		['checks', 'spec:\n  domain: x\n  faultWhen: x\n  source:\n    type: Plugin\n    plugin:\n      plugin: a\n      probe: b\n      params:\n        any: 1', []],
		['policies', 'spec:\n  volumeExpansion:\n    maxSize: 100Gi', []]
	])('%s %j', (resource, text, want) => expect(messages(resource, text)).toEqual(want));
});
