import type { Reroute } from '@sveltejs/kit/hooks';
import { pagePath } from '#lib/namespace.ts';

// In Kuratio Workloads the page of one object is at /p/<namespace>/incidents/<name>.
// The page itself is the same as in the cluster version.
export const reroute: Reroute = ({ url }) => pagePath(url.pathname);
