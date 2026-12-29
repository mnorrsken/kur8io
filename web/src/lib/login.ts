// The login for changes: a token that often ends before the session does.

import type { UserState } from './types';

const key = 'kur8io-ui-renew';

export const loginHref = (back: string) => '/auth/login?rd=' + encodeURIComponent(back);

/**
 * Starts a login that asks the user nothing, when the login for changes has
 * ended. True means that the browser leaves this page and comes back to it.
 * It tries once in this tab until a login works, so it cannot go in circles.
 */
export function renewLogin(state: UserState['state'], back: string): boolean {
	try {
		if (state !== 'signin') {
			sessionStorage.removeItem(key);
			return false;
		}
		if (sessionStorage.getItem(key)) return false;
		sessionStorage.setItem(key, '1');
	} catch {
		// Without storage nothing would stop a circle.
		return false;
	}
	location.replace(loginHref(back) + '&silent=1');
	return true;
}
