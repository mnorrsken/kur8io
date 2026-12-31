// What the server says about itself, for every page.

class App {
	version = $state('');
	fixture = $state(false);
	/** Signed-in users may change rules here, if Kubernetes lets them. */
	editing = $state(false);
	/** This is Kuratio Workloads: objects are in the teams' namespaces. */
	workloads = $state(false);
	/** The server has said which of the two it is. */
	ready = $state(false);
}

export const app = new App();
