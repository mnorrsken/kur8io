// Tones for status pills. Every pill shows its text too; the tone only adds
// a colored dot.

import type { ApprovedBy, Blocked, IncidentObject, NamespaceRow, NodeRow, NodeSummary, PolicyObject } from './types';

export type Tone = 'bad' | 'high' | 'warn' | 'info' | 'ok' | 'none';

const tones: Record<string, Record<string, Tone>> = {
	incident: {
		Detected: 'warn',
		Diagnosed: 'warn',
		Remediating: 'info',
		Verifying: 'info',
		Resolved: 'ok',
		Undiagnosed: 'bad'
	},
	remediation: {
		Pending: 'none',
		AwaitingApproval: 'high',
		Running: 'info',
		Verifying: 'info',
		Succeeded: 'ok',
		Failed: 'bad',
		Rejected: 'none',
		Skipped: 'none'
	},
	step: { Pending: 'none', Running: 'info', Succeeded: 'ok', Failed: 'bad', Skipped: 'none' },
	risk: { low: 'info', high: 'high' },
	severity: { critical: 'bad', warning: 'warn', info: 'info' },
	mode: { observe: 'none', suggest: 'warn', enforce: 'ok' },
	result: { Pass: 'ok', Fault: 'warn', Error: 'bad' },
	condition: { True: 'ok', False: 'bad', Unknown: 'none' },
	event: { Normal: 'none', Warning: 'warn' }
};

export function tone(kind: keyof typeof tones, value?: string): Tone {
	return (value && tones[kind][value]) || 'none';
}

/**
 * Whether an incident or remediation in this phase needs no more attention, so that tables fade it.
 * Failed is final too, but it stays visible: it is a problem somebody may have to look at.
 */
export function finished(phase?: string): boolean {
	return ['Resolved', 'Succeeded', 'Rejected', 'Skipped'].includes(phase ?? '');
}

/** How a node is, by its last report. */
export function nodeState(n: Pick<NodeRow, 'faults' | 'errors' | 'stale'>): { text: string; tone: Tone } {
	if (n.stale) return { text: 'no report', tone: 'bad' };
	if (n.faults) return { text: 'faults', tone: 'warn' };
	if (n.errors) return { text: 'no answer', tone: 'bad' };
	return { text: 'ok', tone: 'ok' };
}

/** On how many nodes a check has its worst result: "on 2 of 6 nodes", or "on 6 nodes" when all pass. */
export function nodesText(s: NodeSummary): string {
	const nodes = s.total === 1 ? 'node' : 'nodes';
	const bad = s.faults || s.errors;
	const text = bad ? `on ${bad} of ${s.total} ${nodes}` : s.stale === s.total ? '' : `on ${s.total - s.stale} ${nodes}`;
	const stale = s.stale ? `${s.stale} without a report` : '';
	return [text, stale].filter(Boolean).join(', ');
}

/** Says in a few words what a mode lets Kuratio do. */
export function modeHelp(mode?: string): string {
	switch (mode) {
		case 'observe':
			return 'records incidents only';
		case 'suggest':
			return 'creates remediations that wait for approval';
		case 'enforce':
			return 'runs low-risk runbooks on its own, and high-risk ones the Policy auto-approves';
	}
	return '';
}

const undiagnosedReasons: Record<string, string> = {
	NoMatch: 'no runbook can repair this fault',
	Conflict: 'more than one runbook matches',
	VerificationFailed: 'a runbook ran, but verification failed after its retries',
	Reopened: 'the fault keeps coming back after verified fixes'
};

/** Why an incident is Undiagnosed: Kuratio's own message, which says more than the reason, or else the reason in words. */
export function undiagnosedText(status: IncidentObject['status']): string {
	const message = status?.history?.findLast((h) => h.phase === 'Undiagnosed')?.message;
	return message || undiagnosedReasons[status?.undiagnosedReason ?? ''] || '';
}

/** What Kuratio does with an incident a runbook diagnoses, in words, with the tone of its pill and its banner. */
export function nextHelp(next?: string): { short: string; text: string; tone: Tone } {
	switch (next) {
		case 'Record':
			return { short: 'records only', text: 'Kuratio only records the incident and changes nothing', tone: 'none' };
		case 'Report':
			return { short: 'goes to a human', text: 'Kuratio cannot run it: the incident goes to a human', tone: 'warn' };
		case 'Skip':
			return { short: 'skipped', text: 'Kuratio creates a remediation and skips it', tone: 'warn' };
		case 'Approval':
			return { short: 'waits for approval', text: 'Kuratio creates a remediation that waits for a human', tone: 'high' };
		case 'Varies':
			return { short: 'not the same everywhere', text: 'It depends on the namespace', tone: 'none' };
		case 'Run':
			return { short: 'runs on its own', text: 'Kuratio runs it without waiting for a human', tone: 'info' };
	}
	return { short: next || 'unknown', text: next || 'unknown', tone: 'none' };
}

/** Why a node is in maintenance, in words. */
export function maintenanceReason(reason: string): string {
	switch (reason) {
		case 'Cordoned':
			return 'cordoned';
		case 'Settling':
			return 'back from a reboot, settling';
	}
	return reason;
}

/** What keeps a remediation from going on, in words, or "" when nothing does. */
export function blockedText(blocked?: Blocked): string {
	switch (blocked) {
		case 'approval':
			return 'The repair waits for a human to approve it.';
		case 'held':
			return 'Kuratio holds the repair for now and looks again by itself.';
		case 'stopped':
			return 'The repair was stopped, and Kuratio makes no new one while this fault lasts.';
	}
	return '';
}

/** Who answered a remediation, e.g. "Approved by jane". */
export function approvalText(approval: string, by?: ApprovedBy): string {
	if (by?.user) return `${approval} by ${by.user}`;
	return by?.program ? `${approval} with ${by.program}` : `${approval} by a human`;
}

/** Kuratio's message when it is installed without the node agent, or "". Before v0.6.0 it does not say. */
export function nodeAgentOff(policy?: PolicyObject | null): string {
	const c = policy?.status?.conditions?.find((c) => c.type === 'NodeAgent');
	return c?.status === 'False' ? c.message || 'the node agent is turned off' : '';
}

/** Whether the Policy lets runbooks run this action of a plugin. */
export function pluginActionAllowed(policy: PolicyObject, plugin: string, action: string): boolean {
	return !!policy.spec?.plugins?.find((p) => p.name === plugin)?.actions?.includes(action);
}

/** Whether Kuratio can repair in a team's namespace; undefined before it has looked. */
export function repairState(r: Pick<NamespaceRow, 'paused' | 'canRepair'>): { text: string; title?: string; tone: Tone } | undefined {
	if (r.paused) return { text: 'paused', tone: 'warn' };
	if (!r.canRepair) return undefined;
	if (r.canRepair.status === 'False') return { text: 'no right to repair', title: r.canRepair.message, tone: 'warn' };
	return { text: 'possible', title: r.canRepair.message, tone: 'ok' };
}

/** Says where a domain's mode comes from. */
export function modeSourceHelp(source?: string): string {
	switch (source) {
		case 'status':
			return 'as the controller applies it';
		case 'spec':
			return 'set in the Policy; the controller has not reported it yet';
		case 'default':
			return 'the Policy default mode';
		case 'none':
			return 'no cluster Policy: every domain observes';
	}
	return '';
}
