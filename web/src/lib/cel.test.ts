import { describe, expect, it } from 'vitest';
import { celTokens } from './cel';

const kinds = (expr: string) =>
	celTokens(expr)
		.filter((t) => t.kind)
		.map((t) => `${t.kind} ${t.text}`);

describe('celTokens', () => {
	it('tells functions, strings, literals and operators from names', () => {
		expect(kinds("size(result.pods.filter(p, p.phase == 'Failed')) >= 3 && !result.ok")).toEqual([
			'function size',
			'function filter',
			'operator ==',
			"string 'Failed'",
			'operator >=',
			'literal 3',
			'operator &&',
			'operator !'
		]);
	});
	it.each([
		["'a' in (x + y)", ["string 'a'", 'operator in', 'operator +']],
		['has(a.true_name) ? null : 1.5e3', ['function has', 'operator ?', 'literal null', 'operator :', 'literal 1.5e3']],
		['c[0].in_use == 0x1Fu', ['literal 0', 'operator ==', 'literal 0x1Fu']],
		[String.raw`'it\'s' + "a && b"`, [String.raw`string 'it\'s'`, 'operator +', 'string "a && b"']],
		[String.raw`s.matches(r'\d+\')`, ['function matches', String.raw`string r'\d+\'`]],
		["'''a 'b' c''' + b", ["string '''a 'b' c'''", 'operator +']],
		["a / b // why 'not'", ['operator /', "comment // why 'not'"]],
		['r.name', []]
	])('%s', (expr, want) => expect(kinds(expr)).toEqual(want));

	it.each(["has(a", "a == 'open", "'''open 'x'", "a == 'b\\", '§ # @ `x-y`', "a\n  && b == 'x\ny'", ''])(
		'keeps every character of %j',
		(expr) =>
			expect(
				celTokens(expr)
					.map((t) => t.text)
					.join('')
			).toBe(expr)
	);
});
