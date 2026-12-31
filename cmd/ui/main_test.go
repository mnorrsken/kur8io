package main

import "testing"

// Without a login every visitor would see every team.
func TestCheckWorkloads(t *testing.T) {
	const ns, issuer, client = "kur8io-workloads", "https://idp.example.com", "kur8io-ui"
	tests := []struct {
		name                      string
		on, made                  bool
		namespace, issuer, client string
		editing                   bool
		ok                        bool
	}{
		{"cluster version", false, false, "", "", "", true, true},
		{"openshift login in the cluster version", false, false, ns, "", client, false, false},
		{"no login", true, false, ns, "", "", false, false},
		{"openshift", true, false, ns, "", client, false, true},
		{"oidc", true, false, ns, issuer, "", false, true},
		{"both logins", true, false, ns, issuer, client, false, false},
		{"no namespace", true, false, "", "", client, false, false},
		{"editing", true, false, ns, issuer, "", true, false},
		{"made-up cluster", true, true, "", "", "", false, true},
	}
	for _, tt := range tests {
		if err := checkWorkloads(tt.on, tt.made, tt.namespace, tt.issuer, tt.client, tt.editing); (err == nil) != tt.ok {
			t.Errorf("%s: %v", tt.name, err)
		}
	}
}
