// Shapes of the Go API's responses. Raw objects (KObject) are what the API
// server holds; only the fields the UI reads are typed, all optional, so an
// older or newer Kuratio does not break a page.

export interface Target {
	kind: string;
	namespace?: string;
	name: string;
}

export interface Cond {
	status: string;
	reason?: string;
	message?: string;
}

export interface IncidentRow {
	name: string;
	/** In Kuratio Workloads. */
	namespace?: string;
	domain: string;
	check: string;
	target: Target;
	node?: string;
	phase: string;
	severity?: string;
	undiagnosedReason?: string;
	faultPresent: boolean;
	diagnosis?: string;
	runbook?: string;
	remediation?: string;
	remediationPhase?: string;
	reopenCount?: number;
	created: string;
	firstSeen?: string;
	lastSeen?: string;
	resolved?: string;
	mode: string;
}

/** Incidents whose faults began at about the same time. */
export interface GroupRow {
	name: string;
	severity?: string;
	/** How many incidents it has; Kuratio lists at most 100 of them. */
	count: number;
	listed: number;
	/** How many of the listed faults are still there. */
	ongoing: number;
	domains: string[];
	/** Of the fault seen first, which need not be the cause. */
	firstCheck?: string;
	firstTarget?: Target;
	created: string;
	start?: string;
	end?: string;
}

/** An incident as it was in a group. */
export interface GroupMember {
	name: string;
	check: string;
	domain: string;
	target: Target;
	node?: string;
	severity?: string;
	start: string;
	end?: string;
	/** False when the incident has been deleted since. */
	exists: boolean;
	/** Of the incident now; empty when it is about a later fault. */
	phase?: string;
}

/** A node whose agent reports what its checks see. */
export interface NodeRow {
	name: string;
	checks: number;
	faults: number;
	errors: number;
	openIncidents: number;
	reported?: string;
	/** The report is too old to say anything about now. */
	stale: boolean;
}

/** What one check last saw on one node. */
export interface NodeResult {
	node: string;
	check: string;
	domain?: string;
	severity?: string;
	result: string;
	since: string;
	message?: string;
	reported?: string;
	stale: boolean;
}

/** A check summed up over the nodes that run it. */
export interface NodeSummary {
	total: number;
	faults: number;
	errors: number;
	stale: number;
}

export interface RemediationRow {
	name: string;
	/** In Kuratio Workloads. */
	namespace?: string;
	/** The incident it was made for. */
	incident: string;
	/** The others that wait for the same repair. */
	joined?: string[];
	runbook: string;
	domain?: string;
	risk: string;
	target: Target;
	node?: string;
	dryRun?: boolean;
	approval?: string;
	phase: string;
	steps: number;
	stepsDone: number;
	progressing?: Cond;
	blocked?: Blocked;
	created: string;
	started?: string;
	completed?: string;
}

/**
 * What keeps a remediation from going on: it waits for a human, Kuratio holds it for now, or it was skipped or
 * rejected. Its progressing condition says why.
 */
export type Blocked = 'approval' | 'held' | 'stopped';

export interface CheckRow {
	name: string;
	domain: string;
	severity?: string;
	source: string;
	probe?: string;
	interval?: string;
	for?: string;
	lastResult?: string;
	lastRun?: string;
	ready?: Cond;
	openIncidents: number;
	runbooks: string[];
	mode: string;
	/** Only of a check that the node agents run. */
	nodes?: NodeSummary;
}

export interface RunbookRow {
	name: string;
	domain: string;
	diagnosis: string;
	checks: string[];
	risk: string;
	actions: string[];
	offline?: boolean;
	lastResort?: boolean;
	cooldown?: string;
	ready?: Cond;
	openBreakers: number;
	mode: string;
	/** Who runs the steps: "controller", "agent" or both. */
	runsOn: string[];
	next: Next;
}

/** What Kuratio does with an incident this runbook diagnoses, by its own rules. */
export interface Next {
	next: string;
	reason: string;
	message: string;
	risk: string;
}

export interface DomainRow {
	name: string;
	mode: string;
	modeSource: string;
	checks: number;
	runbooks: number;
	open: number;
	undiagnosed: number;
}

export interface Condition {
	type: string;
	status: string;
	reason?: string;
	message?: string;
	lastTransitionTime?: string;
}

export interface Meta {
	name: string;
	namespace?: string;
	uid?: string;
	generation?: number;
	creationTimestamp?: string;
	labels?: Record<string, string>;
	annotations?: Record<string, string>;
}

/** A raw API object. */
export interface KObject<S = Record<string, unknown>, T = Record<string, unknown>> {
	apiVersion?: string;
	kind?: string;
	metadata: Meta;
	spec?: S;
	status?: T & { conditions?: Condition[]; observedGeneration?: number };
}

export interface Overview {
	counts: { checks: number; runbooks: number; incidents: number; open: number; critical: number; remediations: number };
	openByPhase: Record<string, number>;
	domains: DomainRow[];
	awaitingApproval: RemediationRow[];
	held: RemediationRow[];
	paused: boolean;
	openIncidents: IncidentRow[];
	openGroups: GroupRow[];
	recentRemediations: RemediationRow[];
	checksFailing: CheckRow[];
	runbooksFailing: RunbookRow[];
	policy: PolicyObject | null;
	/** Kuratio Workloads: how each namespace stands, and all that the user may see. */
	namespaces?: NamespaceRow[];
	allNamespaces?: string[];
	synced: boolean;
	installed: boolean;
}

/** How a team's namespace stands in Kuratio Workloads. */
export interface NamespaceRow {
	name: string;
	/** Missing when it is not the same for all rules. */
	mode?: string;
	paused?: boolean;
	/** Whether the team gave Kuratio the right to repair. */
	canRepair?: Cond;
	open: number;
	critical: number;
	undiagnosed: number;
	awaitingApproval: number;
}

/** The Policy of a team's namespace in Kuratio Workloads, and how the namespace stands. */
export interface PolicyRow extends NamespaceRow {
	/** The mode that the team asks for. Missing when it is not the same for all rules. */
	asked?: string;
	/** Whether the Policy is valid. Missing before Kuratio read it. */
	ready?: Cond;
	/** Missing when the Policy does not say. */
	maxActionsPerHour?: number;
	/** Names of the team's own maintenance windows. */
	windows: string[];
	created: string;
}

/** What a shared rule does in one namespace. */
export interface RuleInNamespace {
	namespace: string;
	mode: string;
	paused?: boolean;
	next?: Next;
}

export interface NodeMaintenance {
	node: string;
	reason: string;
	untilTime?: string;
}

export interface KEvent {
	time: string;
	type: string;
	reason: string;
	action?: string;
	message: string;
	count: number;
	source?: string;
}

export interface Detail<O = KObject> {
	object: O;
	yaml: string;
	events: KEvent[];
	eventsError?: string;
	mode?: string;
	modeSource?: string;
	/** The Policy stops every action in the cluster. */
	paused: boolean;
	/** Set when the incident's node is in maintenance. */
	maintenance?: NodeMaintenance;
	/** What is wrong, on the page of an incident or a remediation. */
	checkDescription?: string;
	check?: CheckRow;
	runbook?: RunbookRow;
	incident?: IncidentRow;
	checks?: CheckRow[];
	runbooks?: RunbookRow[];
	incidents?: IncidentRow[];
	remediations?: RemediationRow[];
	/** The group itself, or that of the incident. */
	group?: GroupRow;
	members?: GroupMember[];
	node?: NodeRow;
	/** Of the node's checks, or of the check on all nodes. */
	results?: NodeResult[];
	/** Kuratio Workloads: what a shared rule does in each namespace, and the modes in force in that of a Policy. */
	namespaces?: RuleInNamespace[];
	domains?: DomainRow[];
}

/** `incident` is the one it was made for, `incidents` are the others that share it. */
export interface RemediationDetail extends Detail<RemediationObject> {
	runbookObject?: RunbookObject;
	runbookChanged: boolean;
	blocked?: Blocked;
	/** The incident's evidence. */
	evidence?: { name: string; value: string }[];
	approvedBy?: ApprovedBy;
}

/** Who set spec.approval. The user is known when it was done in this UI. */
export interface ApprovedBy {
	user?: string;
	program: string;
	time?: string;
}

/** Whether the signed-in user can make a change in this UI. */
export interface UserState {
	state: 'off' | 'signin' | 'denied' | 'ok';
	user?: string;
	message?: string;
}

/** A rule as a person can change it. */
export interface Editable extends UserState {
	yaml?: string;
	/** Of the object that the YAML shows; an edit sends it back. */
	version?: string;
	managedBy?: { tool: string; name?: string };
}

/** What an edit does: the object before and after it. */
export interface EditResult {
	before: string;
	after: string;
}

// Kind-specific raw shapes.

export interface Action {
	type: string;
	[params: string]: unknown;
}

export interface Step {
	name: string;
	action: Action;
	preconditions?: string[];
	timeout?: string;
}

export type RunbookObject = KObject<
	{
		description?: string;
		domain?: string;
		diagnosis?: { name?: string; checks?: string[]; when?: string };
		risk?: string;
		steps?: Step[];
		verification?: { delay?: string; retries?: number };
		cooldown?: string;
		offline?: boolean;
		lastResort?: boolean;
	},
	{ breakers?: { target: string; failures: number; open?: boolean; lastFailureTime?: string }[] }
>;

export type CheckObject = KObject<
	{
		description?: string;
		domain?: string;
		severity?: string;
		source?: { type?: string; [k: string]: unknown };
		interval?: string;
		for?: string;
		variables?: { name: string; expression: string }[];
		faultWhen?: string;
		evidence?: { name: string; expression: string }[];
	},
	{ lastRunTime?: string; lastResult?: string }
>;

export interface HistoryEntry {
	time: string;
	phase: string;
	message?: string;
}

export interface BundleEvent {
	time?: string;
	type?: string;
	reason?: string;
	message?: string;
	count?: number;
	source?: string;
}

export type IncidentObject = KObject<
	{ fingerprint?: string; checkRef?: string; domain?: string; target?: Target; nodeName?: string },
	{
		phase?: string;
		severity?: string;
		undiagnosedReason?: string;
		faultPresent?: boolean;
		lastCheckedTime?: string;
		diagnosis?: { name: string; runbookRef: string };
		remediationRef?: string;
		evidence?: { name: string; value: string }[];
		firstSeenTime?: string;
		faultSince?: string;
		faultStartTime?: string;
		lastSeenTime?: string;
		resolvedTime?: string;
		reopenCount?: number;
		history?: HistoryEntry[];
		bundle?: { collectedTime?: string; target?: string; events?: BundleEvent[]; runbooks?: string[]; errors?: string[] };
		notification?: {
			since?: string;
			remediation?: string;
			group?: string;
			endTime?: string;
			webhookSentTime?: string;
			alertSentTime?: string;
			lastError?: string;
		};
	}
>;

export interface StepStatus {
	name: string;
	phase: string;
	startTime?: string;
	completionTime?: string;
	message?: string;
}

export type RemediationObject = KObject<
	{
		incidentRef?: string;
		runbookRef?: string;
		runbookGeneration?: number;
		risk?: string;
		target?: Target;
		nodeName?: string;
		dryRun?: boolean;
		approval?: string;
	},
	{
		phase?: string;
		steps?: StepStatus[];
		verificationAttempts?: number;
		lastVerificationTime?: string;
		startTime?: string;
		completionTime?: string;
	}
>;

export interface DomainStatus {
	name: string;
	mode: string;
	sinceTime?: string;
	lastProblemTime?: string;
	lastProblem?: string;
	enforceTime?: string;
}

export interface PluginStatus {
	name: string;
	node: string;
	scope?: string;
	version?: string;
	apiVersion?: string;
	probes?: string[];
	actions?: { name: string; risk: string; dryRun?: boolean }[];
	error?: string;
}

export type PolicyObject = KObject<
	{
		defaultMode?: string;
		domains?: { name: string; mode: string }[];
		soakPeriod?: string;
		settlePeriod?: string;
		autoApprove?: string[];
		paused?: boolean;
		rateLimits?: {
			maxActionsPerHour?: number;
			backoffBase?: string;
			backoffMax?: string;
			circuitBreakerFailures?: number;
		};
		maintenanceWindows?: { name: string; schedule: string; duration: string }[];
		exclusions?: { nodeSelector?: unknown; namespaces?: string[] };
		notification?: { webhookURL?: { name: string; key: string }; alertmanagerURL?: string };
		plugins?: { name: string; actions?: string[] }[];
		volumeExpansion?: { maxSize?: string };
		infraNamespaces?: string[];
	},
	{
		domains?: DomainStatus[];
		plugins?: PluginStatus[];
		maintenance?: NodeMaintenance[];
	}
>;

/** A field that a rule sets. */
export interface CatalogParam {
	name: string;
	type: string;
	description: string;
	required?: boolean;
	default?: string;
}

/** A value that an expression can read. */
export interface CatalogField {
	name: string;
	type: string;
	description: string;
}

export type CatalogKind = 'Source' | 'Probe' | 'Action';

/** Whether the cluster can use a plugin's probe or action. */
export type Available = 'yes' | 'noPlugin' | 'notOffered' | 'notAllowed';

/** A source, probe or action that a Check or Runbook can use. */
export interface CatalogEntry {
	kind: CatalogKind;
	/** "core", or the name of the plugin. */
	from: string;
	name: string;
	description?: string;
	/** False for one that Kuratio's catalog does not have: only the cluster says something about it. */
	known: boolean;
	runsIn: string[];
	target?: string;
	ok?: string;
	risk?: string;
	offline?: boolean;
	paramsIn?: string;
	params: CatalogParam[];
	results: CatalogField[];
	notes: string[];
	example?: string;
	available?: Available;
	checks: string[];
	runbooks: string[];
}

export interface CatalogExpression {
	where: string;
	/** The Check sources it is about; none for a Runbook. */
	sources?: string[];
	variables: CatalogField[];
}

export interface Catalog {
	/** The Kuratio version that the texts describe. */
	version: string;
	entries: CatalogEntry[];
	expressions: CatalogExpression[];
}
