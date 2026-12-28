// What the server says about itself, for every page.

class App {
	version = $state('');
	fixture = $state(false);
	/** Signed-in users may change rules here, if Kubernetes lets them. */
	editing = $state(false);
}

export const app = new App();
