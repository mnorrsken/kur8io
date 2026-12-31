import { describe, expect, it } from 'vitest';
import {
	approvalText,
	blockedText,
	finished,
	nextHelp,
	nodeAgentOff,
	nodesText,
	nodeState,
	pluginActionAllowed,
	repairState,
	undiagnosedText
} from './status';
import type { PolicyObject } from './types';

const policy = (spec: PolicyObject['spec']): PolicyObject => ({ metadata: { name: 'cluster' }, spec });

describe('finished', () => {
	it.each(['Resolved', 'Succeeded', 'Rejected', 'Skipped'])('%s is', (p) => expect(finished(p)).toBe(true));
	it.each(['Undiagnosed', 'Remediating', 'AwaitingApproval', 'Pending', 'Running', 'Failed', '', undefined])(
		'%s is not',
		(p) => expect(finished(p)).toBe(false)
	);
});

describe('nodeAgentOff', () => {
	it('speaks only when Kuratio reports the agent off', () => {
		const p = (status: string): PolicyObject => ({
			metadata: { name: 'cluster' },
			status: { conditions: [{ type: 'NodeAgent', status, message: 'turned off' }] }
		});
		expect(nodeAgentOff(p('False'))).toBe('turned off');
		expect(nodeAgentOff(p('True'))).toBe('');
		expect(nodeAgentOff(policy({}))).toBe('');
		expect(nodeAgentOff(null)).toBe('');
	});
});

describe('repairState', () => {
	it.each([
		[{ paused: true, canRepair: { status: 'True' } }, 'paused'],
		[{ canRepair: { status: 'False' } }, 'no right to repair'],
		[{ canRepair: { status: 'True' } }, 'possible'],
		[{}, undefined]
	])('%o is %s', (r, text) => expect(repairState(r)?.text).toBe(text));
});

describe('nodeState', () => {
	it.each([
		[{ faults: 1, errors: 1, stale: true }, 'no report'],
		[{ faults: 1, errors: 1, stale: false }, 'faults'],
		[{ faults: 0, errors: 1, stale: false }, 'no answer'],
		[{ faults: 0, errors: 0, stale: false }, 'ok']
	])('%o is %s', (n, want) => expect(nodeState(n).text).toBe(want));
});

describe('nodesText', () => {
	it.each([
		[{ total: 6, faults: 0, errors: 0, stale: 0 }, 'on 6 nodes'],
		[{ total: 1, faults: 0, errors: 0, stale: 0 }, 'on 1 node'],
		[{ total: 6, faults: 2, errors: 1, stale: 0 }, 'on 2 of 6 nodes'],
		[{ total: 6, faults: 0, errors: 1, stale: 1 }, 'on 1 of 6 nodes, 1 without a report'],
		[{ total: 6, faults: 0, errors: 0, stale: 2 }, 'on 4 nodes, 2 without a report'],
		[{ total: 3, faults: 0, errors: 0, stale: 3 }, '3 without a report']
	])('%o: %s', (s, want) => expect(nodesText(s)).toBe(want));
});

describe('nextHelp', () => {
	it('shows a value it does not know', () => {
		expect(nextHelp('Run').short).toBe('runs on its own');
		expect(nextHelp('Later').short).toBe('Later');
	});
});

describe('blockedText', () => {
	it('speaks only when something blocks', () => {
		expect(blockedText('held')).toContain('for now');
		expect(blockedText('stopped')).toContain('stopped');
		expect(blockedText(undefined)).toBe('');
	});
});

describe('pluginActionAllowed', () => {
	it('needs the action listed under the plugin', () => {
		const p = policy({ plugins: [{ name: 'ceph' }, { name: 'cilium', actions: ['RestartAgent'] }] });
		expect(pluginActionAllowed(p, 'cilium', 'RestartAgent')).toBe(true);
		expect(pluginActionAllowed(p, 'ceph', 'RestartDaemon')).toBe(false);
		expect(pluginActionAllowed(p, 'flannel', 'RestartDaemon')).toBe(false);
	});
});

describe('undiagnosedText', () => {
	it('prefers the message of the latest Undiagnosed episode', () => {
		const history = [
			{ time: '2026-01-01T10:00:00Z', phase: 'Undiagnosed', message: 'no runbook matches' },
			{ time: '2026-01-01T11:00:00Z', phase: 'Detected', message: 'the fault came back' },
			{ time: '2026-01-01T11:01:00Z', phase: 'Undiagnosed', message: 'runbook reboot fits, but it needs the node agent' }
		];
		expect(undiagnosedText({ undiagnosedReason: 'NoMatch', history })).toBe(
			'runbook reboot fits, but it needs the node agent'
		);
	});
	it('falls back to the reason in words', () => {
		expect(undiagnosedText({ undiagnosedReason: 'Conflict' })).toBe('more than one runbook matches');
		expect(undiagnosedText({ undiagnosedReason: 'New' })).toBe('');
	});
});

describe('approvalText', () => {
	it('names the user when it is known', () => {
		expect(approvalText('Approved', { user: 'jane', program: 'kur8io-ui' })).toBe('Approved by jane');
		expect(approvalText('Rejected', { program: 'kubectl-edit' })).toBe('Rejected with kubectl-edit');
		expect(approvalText('Approved')).toBe('Approved by a human');
	});
});
