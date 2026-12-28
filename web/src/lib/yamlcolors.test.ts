import { describe, expect, it } from 'vitest';
import { change, colors } from './yamlcolors';

const painted = (text: string) => colors(text).map((c) => `${c.kind} ${text.slice(c.from, c.to)}`);

describe('colors', () => {
	it.each([
		['spec:\n  paused: true # x\n  n: 3\n  s: "a"\n  t: 5m', ['literal true', 'literal 3', 'string "a"']],
		["spec:\n  faultWhen: |-\n    has(a) &&\n\n      b == 'c'\n  domain: d", ['function has', 'operator &&', 'operator ==', "string 'c'"]],
		['spec:\n  faultWhen: size(a) > 1\n    || b', ['function size', 'operator >', 'literal 1', 'operator ||']],
		['spec:\n  faultWhen: "!has(a)"', ['operator !', 'function has']],
		["spec:\n  faultWhen: 'a == ''b'''", ["string 'a == ''b'''"]],
		['spec:\n  faultWhen: |-', []],
		['spec:\n  domain: size(a)', []]
	])('%j', (text, want) => expect(painted(text)).toEqual(want));
});

describe('change', () => {
	it.each([
		['abc', 'abc'],
		['abc', 'abXc'],
		['aaa', 'aa'],
		['aa', 'aaaa'],
		['', 'x'],
		['x', ''],
		['a b c', 'a d c']
	])('%j to %j', (a, b) => {
		const c = change(a, b);
		expect(c ? a.slice(0, c.from) + c.insert + a.slice(c.to) : a).toBe(b);
	});
	it('is small', () => expect(change('n: 1\nm: 2', 'n: 1\nm: 3')).toEqual({ from: 8, to: 9, insert: '3' }));
});
