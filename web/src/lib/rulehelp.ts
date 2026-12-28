// Help while editing a rule: what can stand at the cursor, what it means, and
// what is wrong. The fields come from the cluster's own API schema; names of
// probes, actions and variables from Kuratio's catalog.

import { findEntry } from './catalog';
import { celTokens } from './cel';
import type { Catalog, CatalogEntry, CatalogField, CheckRow, RunbookRow } from './types';
import { children, parseYaml, plain, valueAt, yamlPos, type Path, type YamlEntry, type YamlLine } from './yaml';

/** The part of an OpenAPI schema that is used here. */
export interface Schema {
	type?: string;
	description?: string;
	properties?: Record<string, Schema>;
	additionalProperties?: Schema | boolean;
	items?: Schema;
	required?: string[];
	enum?: (string | number)[];
	default?: unknown;
	'x-kubernetes-int-or-string'?: boolean;
	'x-kubernetes-preserve-unknown-fields'?: boolean;
}

export interface RuleContext {
	/** The schema of spec. */
	spec: Schema;
	catalog?: Catalog;
	checks?: Pick<CheckRow, 'name' | 'domain'>[];
	runbooks?: Pick<RunbookRow, 'name' | 'domain'>[];
}

export interface Suggestion {
	label: string;
	/** Text to insert when it is not the label. */
	insert?: string;
	detail?: string;
	info?: string;
	kind: 'field' | 'value' | 'variable' | 'function';
	required?: boolean;
	/** Another list of suggestions makes sense right after it. */
	more?: boolean;
}

export function schemaAt(ctx: RuleContext, path: Path): Schema | undefined {
	let s: Schema | undefined = { type: 'object', properties: { spec: ctx.spec } };
	for (const p of path) {
		if (!s) return undefined;
		if (typeof p === 'number') s = s.items;
		else if (s.properties && Object.hasOwn(s.properties, p)) s = s.properties[p];
		else s = typeof s.additionalProperties === 'object' ? s.additionalProperties : undefined;
	}
	return s;
}

export function typeName(s: Schema): string {
	if (s['x-kubernetes-int-or-string']) return 'number or text';
	if (s.type === 'array') return s.items?.type === 'object' ? 'list of objects' : 'list';
	return s.type ?? 'any';
}

const pattern = (path: Path) => path.map((p) => (typeof p === 'number' ? '*' : p)).join('.');

const expressions = [
	'spec.variables.*.expression',
	'spec.faultWhen',
	'spec.evidence.*.expression',
	'spec.source.kubernetes.nodeName',
	'spec.source.kubernetes.aggregate.where',
	'spec.diagnosis.when',
	'spec.steps.*.preconditions.*'
];

export function isExpression(path: Path): boolean {
	return expressions.includes(pattern(path));
}

const sourceType = ['spec', 'source', 'type'];

/** The variables that Kuratio's catalog names for an expression. */
export function variables(ctx: RuleContext, lines: YamlLine[], path: Path): CatalogField[] {
	const all = ctx.catalog?.expressions ?? [];
	switch (pattern(path)) {
		case 'spec.variables.*.expression':
		case 'spec.faultWhen':
		case 'spec.evidence.*.expression': {
			const mine = all.filter((x) => x.sources?.includes(valueAt(lines, sourceType) ?? ''));
			const aggregate = children(lines, ['spec', 'source', 'kubernetes', 'aggregate']).length > 0;
			return (mine.find((x) => x.where.endsWith('aggregate') === aggregate) ?? mine[0])?.variables ?? [];
		}
		case 'spec.diagnosis.when':
			return all.find((x) => x.where.endsWith('diagnosis.when'))?.variables ?? [];
		case 'spec.steps.*.preconditions.*':
			return all.find((x) => x.where.endsWith('preconditions'))?.variables ?? [];
	}
	return [];
}

/** The catalog's entry for the source, probe or action that a line names. */
export function catalogEntry(ctx: RuleContext, lines: YamlLine[], path: Path): CatalogEntry | undefined {
	const value = valueAt(lines, path);
	const plugin = valueAt(lines, [...path.slice(0, -1), 'plugin']) ?? '';
	const find = (from: string, kind: string) => findEntry(ctx.catalog?.entries ?? [], from, kind, value);
	switch (pattern(path)) {
		case 'spec.source.type':
			return find('core', 'source');
		case 'spec.source.node.probe':
			return find('core', 'probe');
		case 'spec.source.plugin.probe':
			return find(plugin, 'probe');
		case 'spec.steps.*.action.type':
			return find('core', 'action');
		case 'spec.steps.*.action.plugin.action':
			return find(plugin, 'action');
	}
	return undefined;
}

/** The fields of `result` for the check in the text. */
export function resultFields(ctx: RuleContext, lines: YamlLine[]): CatalogField[] {
	const type = valueAt(lines, sourceType);
	const path = type === 'Node' || type === 'Plugin' ? ['spec', 'source', type.toLowerCase(), 'probe'] : sourceType;
	return catalogEntry(ctx, lines, path)?.results ?? [];
}

/** The check's own variables that the expression at a path can read: a variable reads only those before it. */
export function ownVariables(lines: YamlLine[], path: Path): CatalogField[] {
	const list = ['spec', 'variables'];
	const where = pattern(path);
	if (path[1] !== 'variables' && !['spec.faultWhen', 'spec.evidence.*.expression', 'spec.source.kubernetes.nodeName'].includes(where)) return [];
	const before = path[1] === 'variables' ? Number(path[2]) : Infinity;
	return children(lines, list)
		.map((e) => e.path.at(-1))
		.filter((i) => typeof i === 'number' && i < before)
		.map((i) => ({
			name: valueAt(lines, [...list, i!, 'name']) ?? '',
			type: '',
			description: valueAt(lines, [...list, i!, 'expression']) ?? ''
		}))
		.filter((v) => v.name);
}

const unique = (names: string[]) => [...new Set(names)].sort();

/** Names that the cluster or the catalog knows, for fields that the schema leaves open. */
function names(ctx: RuleContext, lines: YamlLine[], path: Path): string[] {
	const entries = ctx.catalog?.entries ?? [];
	const plugins = unique(entries.filter((e) => e.from !== 'core').map((e) => e.from));
	const of = (from: string | undefined, kind: string) => entries.filter((e) => e.from === from && e.kind === kind).map((e) => e.name);
	const plugin = valueAt(lines, [...path.slice(0, -1), 'plugin']);
	switch (pattern(path)) {
		case 'spec.domain':
		case 'spec.domains.*.name':
			return unique([...(ctx.checks ?? []), ...(ctx.runbooks ?? [])].map((r) => r.domain));
		case 'spec.diagnosis.checks.*':
			return unique((ctx.checks ?? []).map((c) => c.name));
		case 'spec.autoApprove.*':
			return unique((ctx.runbooks ?? []).map((r) => r.name));
		case 'spec.source.plugin.plugin':
		case 'spec.steps.*.action.plugin.plugin':
		case 'spec.plugins.*.name':
			return plugins;
		case 'spec.source.plugin.probe':
			return of(plugin, 'Probe');
		case 'spec.steps.*.action.plugin.action':
			return of(plugin, 'Action');
		case 'spec.plugins.*.actions.*':
			return of(valueAt(lines, [...path.slice(0, -2), 'name']), 'Action');
	}
	return [];
}

function values(ctx: RuleContext, lines: YamlLine[], path: Path): Suggestion[] {
	const s = schemaAt(ctx, path);
	const known = s?.enum?.map(String) ?? (s?.type === 'boolean' ? ['true', 'false'] : names(ctx, lines, path));
	const def = s?.default === undefined || typeof s.default === 'object' ? undefined : String(s.default);
	const list = def === undefined || known.includes(def) ? known : [def, ...known];
	return list.map((label) => ({ label, kind: 'value', detail: label === def ? 'default' : undefined }));
}

function fields(ctx: RuleContext, lines: YamlLine[], parent: Path, indent: number, self?: YamlEntry): Suggestion[] {
	if (parent.length === 0) return [];
	const s = schemaAt(ctx, parent);
	const there = children(lines, parent)
		.filter((e) => e.line !== self?.line || e.col !== self.col)
		.map((e) => e.path.at(-1));
	return Object.entries(s?.properties ?? {})
		.filter(([k]) => !there.includes(k))
		.map(([k, f]) => {
			const pad = '\n' + ' '.repeat(indent);
			const object = f.type === 'object' && !f['x-kubernetes-int-or-string'];
			return {
				label: k,
				insert: self ? undefined : k + ':' + (object ? pad + '  ' : f.type === 'array' ? pad + '- ' : ' '),
				detail: typeName(f),
				info: f.description,
				kind: 'field',
				required: s?.required?.includes(k),
				more: !self
			};
		});
}

// CEL's own functions, for a reminder; Kuratio has some more.
const functions: Record<string, string> = {
	has: 'has(a.b): whether the field is there',
	size: 'size(list): how many',
	string: 'string(x): as text',
	int: 'int(x): as a whole number',
	timestamp: "timestamp('2026-01-01T00:00:00Z')",
	duration: "duration('5m')"
};
const methods: Record<string, string> = {
	exists: 'list.exists(x, x.ready): true for at least one',
	all: 'list.all(x, x.ready): true for every one',
	filter: 'list.filter(x, x.ready): only those',
	map: 'list.map(x, x.name): one value of each',
	size: 'list.size(): how many',
	contains: "text.contains('a')",
	startsWith: "text.startsWith('a')",
	endsWith: "text.endsWith('a')",
	matches: "text.matches('^a+$'): a regular expression"
};

function inExpression(ctx: RuleContext, lines: YamlLine[], path: Path, before: string): Suggestion[] {
	const last = celTokens(before).at(-1);
	if (last?.kind === 'comment' || (last?.kind === 'string' && !/^.*(['"]).*\1$/s.test(last.text))) return [];
	const calls = (list: Record<string, string>): Suggestion[] =>
		Object.entries(list).map(([label, info]) => ({ label, insert: label + '(', info, kind: 'function' }));
	const vars = (list: CatalogField[]): Suggestion[] =>
		list.map((v) => ({ label: v.name, detail: v.type, info: v.description, kind: 'variable' }));
	if (/(^|[^\w.])result\.\w*$/.test(before)) return vars(resultFields(ctx, lines));
	if (/(^|[^\w.])variables\.\w*$/.test(before)) return vars(ownVariables(lines, path));
	if (/[\w)\]]\.\w*$/.test(before)) return calls(methods);
	return [...vars(variables(ctx, lines, path)), ...calls(functions)];
}

/** What can be written at a place of the text, instead of what is there between `from` and `to` (or the cursor). */
export function suggest(
	ctx: RuleContext,
	text: string,
	line: number,
	col: number
): { from: number; to?: number; options: Suggestion[] } | null {
	const lines = parseYaml(text);
	const p = yamlPos(lines, line, col);
	if (!p) return null;
	const written = lines[line].text;
	const result = (from: number, options: Suggestion[], to?: number) => (options.length ? { from, to, options } : null);
	if (p.at === 'key') {
		// Not in the middle of other words.
		if (!p.entry && /\s/.test(written.slice(p.from).trimEnd())) return null;
		return result(p.from, fields(ctx, lines, p.parent, p.from, p.entry), p.entry && p.entry.end - 1);
	}
	const { path } = p.entry;
	const before = written.slice(p.from, col);
	if (typeof path.at(-1) === 'number' && schemaAt(ctx, path)?.type === 'object') {
		if (/\s/.test(before)) return null;
		return result(p.from, fields(ctx, lines, path, p.from));
	}
	if (isExpression(path)) {
		// YAML's own quote is not part of the expression.
		const cel = p.entry.line === line ? before.replace(/^["']/, '') : before;
		return result(col - /\w*$/.exec(before)![0].length, inExpression(ctx, lines, path, cel));
	}
	if (p.entry.block || p.entry.line !== line) return null;
	return result(p.from, values(ctx, lines, path), Math.max(col, p.entry.valueCol + p.entry.value.length));
}

export interface Help {
	/** Where it is, such as spec.source.type. */
	path: string;
	schema: Schema;
	required: boolean;
	/** The fields it can have. */
	fields: { name: string; type: string; required: boolean; set: boolean; description?: string }[];
	variables: CatalogField[];
	results: CatalogField[];
	entry?: CatalogEntry;
}

/** What the field at the cursor means; undefined outside of spec. */
export function helpAt(ctx: RuleContext, text: string, line: number, col: number): Help | undefined {
	const lines = parseYaml(text);
	const p = yamlPos(lines, line, col);
	if (!p) return undefined;
	const path = p.at === 'value' || p.entry ? p.entry!.path : p.parent;
	const schema = path.length ? schemaAt(ctx, path) : undefined;
	if (!schema) return undefined;
	const list = schema.type === 'array' && schema.items?.properties ? schema.items : schema;
	const there = children(lines, path).map((e) => e.path.at(-1));
	const vars = variables(ctx, lines, path);
	return {
		path: path.reduce<string>((s, p) => s + (typeof p === 'number' ? `[${p}]` : (s && '.') + p), ''),
		schema,
		required: !!schemaAt(ctx, path.slice(0, -1))?.required?.includes(String(path.at(-1))),
		fields: Object.entries(list.properties ?? {}).map(([name, f]) => ({
			name,
			type: typeName(f),
			required: !!list.required?.includes(name),
			set: list === schema && there.includes(name),
			description: f.description
		})),
		variables: vars,
		results: vars.some((v) => v.name === 'result') ? resultFields(ctx, lines) : [],
		entry: catalogEntry(ctx, lines, path)
	};
}

export interface Problem {
	line: number;
	from: number;
	to: number;
	message: string;
}

/**
 * What the schema says is wrong. It is a quick look while typing: the API
 * server checks everything before a save.
 */
export function problems(ctx: RuleContext, text: string): Problem[] {
	const out: Problem[] = [];
	const lines = parseYaml(text);
	const entries = lines.flatMap((l) => l.entries);
	const seen = new Set<string>();
	const at = (e: YamlEntry, message: string, value = false) =>
		out.push({
			line: e.line,
			from: value ? e.valueCol : e.col,
			to: value ? e.valueCol + e.value.length : Math.max(e.end - 1, e.col + 1),
			message
		});
	for (const e of entries) {
		const key = e.path.at(-1)!;
		const id = JSON.stringify(e.path);
		if (seen.has(id)) at(e, `${key} is there twice`);
		seen.add(id);
		if (e.path[0] !== 'spec') continue;
		const parent = schemaAt(ctx, e.path.slice(0, -1));
		const s = schemaAt(ctx, e.path);
		if (!s) {
			if (typeof key === 'string' && parent?.properties && !parent['x-kubernetes-preserve-unknown-fields']) {
				at(e, `${key} is not a field here`);
			}
			continue;
		}
		const inside = children(lines, e.path).map((c) => c.path.at(-1));
		if (s.required && inside.length) {
			const missing = s.required.filter((r) => !inside.includes(r));
			if (missing.length) at(e, `missing: ${missing.join(', ')}`);
		}
		if (!e.value || e.block || /^[&*!]/.test(e.value)) continue;
		const v = plain(e.value);
		if (s.enum && !s.enum.map(String).includes(v)) at(e, `must be one of ${s.enum.join(', ')}`, true);
		else if (s.type === 'boolean' && !/^(true|false)$/i.test(e.value)) at(e, 'must be true or false', true);
		else if (s.type === 'integer' && !s['x-kubernetes-int-or-string'] && !/^[-+]?\d+$/.test(e.value)) at(e, 'must be a whole number', true);
	}
	return out;
}
