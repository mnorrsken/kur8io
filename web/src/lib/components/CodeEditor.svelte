<script lang="ts">
	// CodeMirror with YAML, for reading, editing and comparing. It is large, so
	// pages load it only when they need it: await import('./CodeEditor.svelte').
	import {
		autocompletion,
		closeBrackets,
		closeBracketsKeymap,
		completionKeymap,
		insertCompletionText,
		pickedCompletion,
		startCompletion,
		type CompletionContext,
		type CompletionResult
	} from '@codemirror/autocomplete';
	import { defaultKeymap, history, historyKeymap, indentWithTab } from '@codemirror/commands';
	import { yaml } from '@codemirror/lang-yaml';
	import { bracketMatching, foldGutter, foldKeymap, HighlightStyle, syntaxHighlighting } from '@codemirror/language';
	import { forceLinting, linter, lintGutter, lintKeymap } from '@codemirror/lint';
	import { unifiedMergeView } from '@codemirror/merge';
	import { search, searchKeymap } from '@codemirror/search';
	import { EditorState, StateField, type Extension, type Range, type Text } from '@codemirror/state';
	import {
		Decoration,
		drawSelection,
		EditorView,
		highlightActiveLine,
		highlightActiveLineGutter,
		keymap,
		lineNumbers,
		type DecorationSet
	} from '@codemirror/view';
	import { tags } from '@lezer/highlight';
	import { onMount } from 'svelte';
	import { problems, suggest, type RuleContext } from '../rulehelp';
	import { change, colors } from '../yamlcolors';

	let {
		text = $bindable(),
		label,
		readonly = false,
		before,
		ctx,
		oncursor
	}: {
		text: string;
		/** Says to a screen reader what this is. */
		label: string;
		readonly?: boolean;
		/** Show what changed since this text. */
		before?: string;
		/** Turns on suggestions and checks. */
		ctx?: RuleContext;
		oncursor?: (line: number, col: number) => void;
	} = $props();

	let host: HTMLDivElement;
	let view: EditorView | undefined;

	function complete(c: CompletionContext): CompletionResult | null {
		const line = c.state.doc.lineAt(c.pos);
		const got = ctx && suggest(ctx, c.state.doc.toString(), line.number - 1, c.pos - line.from);
		if (!got) return null;
		const from = line.from + got.from;
		// While typing, a list with every field or function only comes after a first letter.
		if (!c.explicit && from === c.pos && got.options[0].kind !== 'value') return null;
		return {
			from,
			to: got.to === undefined ? undefined : line.from + got.to,
			validFor: /^[\w-]*$/,
			options: got.options.map((o) => ({
				label: o.label,
				detail: [o.detail, o.required && 'required'].filter(Boolean).join(', '),
				info: o.info,
				type: { field: 'property', value: 'enum', variable: 'variable', function: 'function' }[o.kind],
				boost: o.required ? 1 : 0,
				apply: (v, done, from, to) => {
					v.dispatch({
						...insertCompletionText(v.state, o.insert ?? o.label, from, to),
						annotations: pickedCompletion.of(done)
					});
					if (o.more) startCompletion(v);
				}
			}))
		};
	}

	const mark = Object.fromEntries(
		['string', 'literal', 'function', 'operator', 'comment'].map((k) => [k, Decoration.mark({ class: 'tok-' + k })])
	);
	const paint = (doc: Text): DecorationSet =>
		Decoration.set(colors(doc.toString()).map((c): Range<Decoration> => mark[c.kind].range(c.from, c.to)));
	const valueColors = StateField.define<DecorationSet>({
		create: (s) => paint(s.doc),
		update: (d, tr) => (tr.docChanged ? paint(tr.state.doc) : d),
		provide: (f) => EditorView.decorations.from(f)
	});

	function extensions(): Extension[] {
		const both = [
			lineNumbers(),
			yaml(),
			syntaxHighlighting(
				HighlightStyle.define([
					{ tag: tags.definition(tags.propertyName), color: 'var(--code-key)' },
					{ tag: tags.comment, color: 'var(--muted)', fontStyle: 'italic' },
					{ tag: [tags.punctuation, tags.separator, tags.meta], color: 'var(--muted)' }
				])
			),
			valueColors,
			search({ top: true }),
			EditorView.lineWrapping,
			EditorView.contentAttributes.of({ 'aria-label': label })
		];
		if (before !== undefined) {
			return [
				both,
				EditorState.readOnly.of(true),
				unifiedMergeView({ original: before, mergeControls: false, collapseUnchanged: { margin: 3, minSize: 4 } })
			];
		}
		const keys = [...searchKeymap, ...foldKeymap, ...defaultKeymap];
		if (readonly) {
			return [
				both,
				foldGutter(),
				EditorState.readOnly.of(true),
				EditorView.contentAttributes.of({ 'aria-readonly': 'true' }),
				keymap.of(keys)
			];
		}
		return [
			both,
			lintGutter(),
			foldGutter(),
			history(),
			drawSelection(),
			bracketMatching(),
			closeBrackets(),
			highlightActiveLine(),
			highlightActiveLineGutter(),
			autocompletion({ override: [complete], icons: false }),
			linter(
				(v) =>
					(ctx ? problems(ctx, v.state.doc.toString()) : []).map((p) => {
						const line = v.state.doc.line(p.line + 1);
						return { from: line.from + p.from, to: line.from + p.to, severity: 'error' as const, message: p.message };
					}),
				{ delay: 600 }
			),
			keymap.of([...closeBracketsKeymap, ...completionKeymap, ...lintKeymap, ...historyKeymap, ...keys, indentWithTab]),
			EditorView.updateListener.of((u) => {
				if (u.docChanged) text = u.state.doc.toString();
				if (oncursor && (u.docChanged || u.selectionSet)) {
					const at = u.state.selection.main.head;
					const line = u.state.doc.lineAt(at);
					oncursor(line.number - 1, at - line.from);
				}
			})
		];
	}

	onMount(() => {
		view = new EditorView({ parent: host, doc: text, extensions: extensions() });
		return () => view?.destroy();
	});

	// A new text from outside: change only what differs, so that the place, the
	// folds and the undo steps stay.
	$effect(() => {
		const now = text;
		if (!view) return;
		const c = change(view.state.doc.toString(), now);
		if (c) view.dispatch({ changes: c });
	});
	$effect(() => {
		if (ctx && view) forceLinting(view);
	});
</script>

<div class="editor" class:readonly={readonly || before !== undefined} bind:this={host}></div>

<style>
	.editor :global {
		.cm-editor {
			background: var(--surface-2);
			color: var(--ink);
			border-radius: 8px;
			font-size: 12.5px;
			max-height: var(--editor-height, 520px);
			overflow: hidden;
		}
		.cm-editor.cm-focused {
			outline: 2px solid var(--accent);
			outline-offset: 1px;
		}
		.cm-scroller {
			font-family: var(--font-mono);
			line-height: 1.55;
			overflow: auto;
		}
		.cm-content {
			caret-color: var(--ink);
			padding: 8px 0;
		}
		.cm-cursor {
			border-left-color: var(--ink);
		}
		.cm-gutters {
			background: var(--surface-2);
			color: var(--muted);
			border-right: 1px solid var(--hairline);
		}
		.cm-activeLine,
		.cm-activeLineGutter {
			background: color-mix(in srgb, var(--ink) 5%, transparent);
		}
		.cm-selectionBackground,
		&.cm-focused .cm-selectionBackground,
		.cm-content ::selection {
			background: color-mix(in srgb, var(--st-info) 35%, transparent) !important;
		}
		.cm-matchingBracket {
			background: color-mix(in srgb, var(--st-info) 25%, transparent) !important;
		}
		.cm-foldPlaceholder {
			background: var(--surface);
			border-color: var(--axis);
			color: var(--muted);
		}
		.tok-string {
			color: var(--code-string);
		}
		.tok-literal {
			color: var(--code-literal);
		}
		.tok-function {
			color: var(--code-function);
		}
		.tok-operator,
		.tok-comment {
			color: var(--muted);
		}
		.cm-tooltip,
		.cm-panels {
			background: var(--surface);
			color: var(--ink);
			border: 1px solid var(--axis);
			border-radius: 6px;
		}
		.cm-panels {
			border-width: 0 0 1px;
			border-radius: 0;
		}
		.cm-panel.cm-search {
			padding: 8px 10px;
		}
		.cm-textfield {
			background: var(--surface-2);
			border: 1px solid var(--axis);
		}
		.cm-button {
			background: var(--surface-2);
			border: 1px solid var(--axis);
			color: var(--ink);
		}
		.cm-tooltip-autocomplete > ul {
			font-family: var(--font-mono);
			max-height: 260px;
		}
		.cm-tooltip-autocomplete > ul > li {
			padding: 3px 8px;
		}
		.cm-tooltip-autocomplete > ul > li[aria-selected] {
			background: var(--accent-wash);
			color: var(--ink);
		}
		.cm-completionDetail {
			color: var(--muted);
			font-style: normal;
			margin-left: 10px;
		}
		.cm-completionInfo {
			max-width: 360px;
			padding: 8px 10px;
			font-size: 12.5px;
		}
		.cm-collapsedLines {
			background: var(--surface);
			color: var(--muted);
		}
		.cm-changedLine,
		.cm-insertedLine {
			background: color-mix(in srgb, var(--good) 16%, transparent) !important;
		}
		.cm-deletedChunk {
			background: color-mix(in srgb, var(--st-bad) 16%, transparent) !important;
		}
		.cm-changedText {
			background: color-mix(in srgb, var(--good) 32%, transparent) !important;
		}
		.cm-deletedText {
			background: color-mix(in srgb, var(--st-bad) 36%, transparent) !important;
		}
		.cm-changedLineGutter {
			background: var(--good) !important;
		}
		.cm-deletedLineGutter {
			background: var(--st-bad) !important;
		}
	}
</style>
