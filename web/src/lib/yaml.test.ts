import { describe, expect, it } from 'vitest';
import { children, parseYaml, valueAt, yamlPos } from './yaml';

const rule = `apiVersion: v1
metadata:
  annotations:
    example.com/a: "x: y" # why
spec:
  # which
  domain: node

  evidence:
  - name: size
    expression: |-
      size(a) > 1 ? b : c

      other: not a key
  - name: 'free'
    expression: string(a)
      + tail: x
  steps:
    - name: one
      preconditions:
      - a == b
      -
  "quoted key": 1
`;

/** The position of ¦ in the text. */
function pos(text: string) {
	const [before, after] = text.split('¦');
	const at = before.split('\n');
	return yamlPos(parseYaml(before + after), at.length - 1, at.at(-1)!.length);
}

describe('parseYaml', () => {
	it('gives every key and item its path', () => {
		expect(parseYaml(rule).flatMap((l) => l.entries.map((e) => e.path.join('.') + (e.value && ' = ' + e.value)))).toEqual([
			'apiVersion = v1',
			'metadata',
			'metadata.annotations',
			'metadata.annotations.example.com/a = "x: y"',
			'spec',
			'spec.domain = node',
			'spec.evidence',
			'spec.evidence.0',
			'spec.evidence.0.name = size',
			'spec.evidence.0.expression = |-',
			'spec.evidence.1',
			"spec.evidence.1.name = 'free'",
			'spec.evidence.1.expression = string(a)',
			'spec.steps',
			'spec.steps.0',
			'spec.steps.0.name = one',
			'spec.steps.0.preconditions',
			'spec.steps.0.preconditions.0 = a == b',
			'spec.steps.0.preconditions.1',
			'spec.quoted key = 1'
		]);
	});
	it('finds values and children', () => {
		const lines = parseYaml(rule);
		expect(valueAt(lines, ['spec', 'evidence', 1, 'name'])).toBe('free');
		expect(valueAt(lines, ['spec', 'evidence', 0, 'expression'])).toBeUndefined();
		expect(valueAt(lines, ['spec', 'nope'])).toBeUndefined();
		expect(children(lines, ['spec', 'evidence', 0]).map((e) => e.path.at(-1))).toEqual(['name', 'expression']);
	});
	it.each(['', '\n\n', ':', '- ', '-', '- - a', "a: 'open", '\t- x', 'a:\r\n  b: 1\r\n', '? x\n: y', '{a: b', '- a: b\n c'])(
		'does not stumble over %j',
		(text) => {
			const lines = parseYaml(text);
			lines.forEach((l, n) => {
				for (let col = 0; col <= l.text.length; col++) yamlPos(lines, n, col);
			});
		}
	);
});

describe('yamlPos', () => {
	const key = (parent: string, from: number) => ({ at: 'key', parent, from });
	const value = (path: string, from: number) => ({ at: 'value', path, from });
	it.each([
		['spec:\n  dom¦ain: x', key('spec', 2)],
		['spec:\n  domain¦: x', key('spec', 2)],
		['spec:\n  domain:¦', value('spec.domain', 9)],
		['spec:\n  domain: ¦', value('spec.domain', 10)],
		['spec:\n  domain: no¦de', value('spec.domain', 10)],
		['spec:\n  ¦', key('spec', 2)],
		['spec:\n  do¦', key('spec', 2)],
		['spec:\n  domain: x\n  ¦', key('spec', 2)],
		['spec:\n  domain: x\n¦', key('', 0)],
		['spec:\n  domain: x\n    ¦', null],
		['spec:\n  source:\n    ¦\n  domain: x', key('spec.source', 4)],
		['spec:\n  source:\n    type: Node\n  ¦', key('spec', 2)],
		['spec:\n  evidence:\n  - ¦', value('spec.evidence.0', 4)],
		['spec:\n  evidence:\n  - na¦', value('spec.evidence.0', 4)],
		['spec:\n  evidence:\n  - name: x\n    ¦', key('spec.evidence.0', 4)],
		['spec:\n  evidence:\n    - name: x\n    - ¦', value('spec.evidence.1', 6)],
		['spec:\n  evidence:\n  - name: x\n  ¦', key('spec', 2)],
		['spec:\n  when: |-\n    a ==¦ b', value('spec.when', 4)],
		['spec:\n  when: |-\n    ¦', value('spec.when', 4)],
		['spec:\n  when: a\n    && b¦', value('spec.when', 4)],
		['spec:\n  # not: ¦here', null]
	])('%j', (text, want) => {
		const p = pos(text);
		const got = p && (p.at === 'key' ? key(p.parent.join('.'), p.from) : value(p.entry.path.join('.'), p.from));
		expect(got).toEqual(want);
	});
});
