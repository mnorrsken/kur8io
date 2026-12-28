// Splits a CEL expression into tokens, for coloring only: it never judges
// whether the expression is valid, and the texts always add up to the input.

export type CelKind = 'string' | 'literal' | 'function' | 'operator' | 'comment';
/** A piece of the expression. Names of variables and fields, brackets and spaces have no kind. */
export interface CelToken {
	text: string;
	kind?: CelKind;
}

// A string without its closing quote runs to the end of its line, or of the text for a triple quote.
const string = [
	/[bB]?[rR](?:"""[\s\S]*?(?:"""|$)|'''[\s\S]*?(?:'''|$)|"[^"\n]*"?|'[^'\n]*'?)/,
	/[bB]?(?:"""(?:\\[\s\S]|[^\\])*?(?:"""|$)|'''(?:\\[\s\S]|[^\\])*?(?:'''|$)|"(?:\\.|[^"\\\n])*"?|'(?:\\.|[^'\\\n])*'?)/
];
const number = /0x[\da-fA-F]+[uU]?|\d*\.\d+(?:[eE][+-]?\d+)?|\d+(?:[eE][+-]?\d+|[uU])?/;
const token = new RegExp(
	[
		/(?<comment>\/\/[^\n]*)/.source,
		`(?<string>${string.map((s) => s.source).join('|')})`,
		`(?<number>${number.source})`,
		/(?<name>[A-Za-z_]\w*)/.source,
		/(?<operator>&&|\|\||[=!<>]=|[-+*/%<>!?:])/.source
	].join('|'),
	'g'
);

function nameKind(name: string, rest: string): CelKind | undefined {
	if (name === 'in') return 'operator';
	if (name === 'true' || name === 'false' || name === 'null') return 'literal';
	return /^\s*\(/.test(rest) ? 'function' : undefined;
}

export function celTokens(expr: string): CelToken[] {
	const out: CelToken[] = [];
	const push = (text: string, kind?: CelKind) => {
		const last = out.at(-1);
		if (!kind && last && !last.kind) last.text += text;
		else if (text) out.push(kind ? { text, kind } : { text });
	};
	let end = 0;
	for (const m of expr.matchAll(token)) {
		const text = m[0];
		push(expr.slice(end, m.index));
		end = m.index + text.length;
		const g = m.groups!;
		if (g.name) push(text, nameKind(text, expr.slice(end, end + 20)));
		else push(text, g.comment ? 'comment' : g.string ? 'string' : g.number ? 'literal' : 'operator');
	}
	push(expr.slice(end));
	return out;
}
