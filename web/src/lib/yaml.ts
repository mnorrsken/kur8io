// Finds out where in a YAML text the cursor is, also while the text is not
// finished. It knows the block style that rules are written in; what is inside
// [ ] and { } counts as one value.

export type Path = (string | number)[];

/** A key with its value, or a list item. */
export interface YamlEntry {
	path: Path;
	line: number;
	/** Column of the key or the dash, and of what follows the key. */
	col: number;
	end: number;
	/** The text of the value on this line, without its comment. */
	value: string;
	valueCol: number;
	/** The value is a block of text (| or >) on the next lines. */
	block: boolean;
}

interface State {
	/** The keys and items around the end of the line, from the outside in. */
	stack: YamlEntry[];
	/** The last of them, when it has a value that can go on in the next line. */
	open?: YamlEntry;
}

export interface YamlLine {
	text: string;
	entries: YamlEntry[];
	/** The entry whose value goes on in this line. */
	inside?: YamlEntry;
	after: State;
}

const keyRe = /^(?:"((?:[^"\\]|\\.)*)"|'([^']*)'|([\w./$][^:#]*?|-[\w./$][^:#]*?))\s*:(?=\s|$)/;
const valueRe = /^(?:"(?:[^"\\]|\\.)*"?|'(?:[^']|'')*'?|(?:(?!\s#).)*)/;
const blockRe = /^[|>][-+\d]*$/;

export function parseYaml(text: string): YamlLine[] {
	const lines: YamlLine[] = [];
	let state: State = { stack: [] };
	const items = new Map<YamlEntry | undefined, number>();

	text.split('\n').forEach((raw, n) => {
		const line = raw.replace(/\r$/, '');
		const out: YamlLine = { text: line, entries: [], after: state };
		lines.push(out);
		let col = line.search(/\S/);
		if (col < 0) return;
		if (state.open && col > state.open.col) {
			out.inside = state.open;
			return;
		}
		if (line[col] === '#') return;
		if (/^(---|\.\.\.)(\s|$)/.test(line)) {
			out.after = state = { stack: [] };
			return;
		}
		const stack = [...state.stack];
		const entry = (key: string | undefined, end: number): YamlEntry => {
			// A key ends its siblings; an item may start at the column of its own key.
			while (stack.length) {
				const top = stack[stack.length - 1];
				const list = key === undefined && top.col === col && typeof top.path.at(-1) === 'string' && !top.value;
				if (top.col < col || list) break;
				stack.pop();
			}
			const parent = stack.at(-1);
			const index = items.get(parent) ?? 0;
			if (key === undefined) items.set(parent, index + 1);
			const gap = line.slice(end).search(/\S/);
			const valueCol = gap < 0 ? line.length : end + gap;
			const e: YamlEntry = {
				path: [...(parent?.path ?? []), key ?? index],
				line: n,
				col,
				end,
				value: '',
				valueCol,
				block: false
			};
			stack.push(e);
			out.entries.push(e);
			return e;
		};
		let last: YamlEntry | undefined;
		for (;;) {
			const rest = line.slice(col);
			if (/^-(\s|$)/.test(rest)) {
				last = entry(undefined, col + 1);
				col = last.valueCol;
				if (line[col] === '#') break;
				continue;
			}
			const m = keyRe.exec(rest);
			if (m) last = entry(m[1] ?? m[2] ?? m[3], col + m[0].length);
			break;
		}
		if (last) {
			last.value = (valueRe.exec(line.slice(last.valueCol))?.[0] ?? '').trimEnd();
			if (last.value.startsWith('#')) last.value = '';
			last.block = blockRe.test(last.value);
		}
		out.after = state = { stack, open: last?.value ? last : undefined };
	});
	return lines;
}

/** What the cursor is at. */
export type YamlPos =
	/** A key, or an empty place where one can start: parent is the object that it is in. */
	| { at: 'key'; parent: Path; from: number; entry?: YamlEntry }
	/** The value of an entry, or a list item that may also become an object. */
	| { at: 'value'; entry: YamlEntry; from: number };

export function yamlPos(lines: YamlLine[], n: number, col: number): YamlPos | null {
	const line = lines[n];
	if (!line) return null;
	const indent = line.text.search(/\S/);
	if (line.inside) return { at: 'value', entry: line.inside, from: indent };
	if (line.text[indent] === '#') return null;

	const e = line.entries.findLast((e) => col >= e.col);
	if (e && typeof e.path.at(-1) === 'string' && col <= e.end - 1) {
		return { at: 'key', parent: e.path.slice(0, -1), from: e.col, entry: e };
	}
	if (e) return col < e.end ? null : { at: 'value', entry: e, from: Math.min(col, e.valueCol) };

	// An empty line, or a word that is not a key yet.
	const at = indent < 0 ? col : Math.min(indent, col);
	const { stack, open } = n > 0 ? lines[n - 1].after : { stack: [], open: undefined };
	if (open && at > open.col) return open.block ? { at: 'value', entry: open, from: at } : null;
	return { at: 'key', parent: stack.findLast((s) => s.col < at)?.path ?? [], from: at };
}

function startsWith(path: Path, start: Path): boolean {
	return start.every((p, i) => path[i] === p);
}

/** The entries directly in an object or a list. */
export function children(lines: YamlLine[], parent: Path): YamlEntry[] {
	return lines.flatMap((l) => l.entries.filter((e) => e.path.length === parent.length + 1 && startsWith(e.path, parent)));
}

/** The value of a one-line string without its quotes. */
export function plain(value: string): string {
	const m = /^(["'])(.*)\1$/.exec(value);
	return m ? m[2] : value;
}

/** The value at a path, when it is written on one line. */
export function valueAt(lines: YamlLine[], path: Path): string | undefined {
	const e = children(lines, path.slice(0, -1)).find((e) => e.path.at(-1) === path.at(-1));
	return e && !e.block && e.value ? plain(e.value) : undefined;
}
