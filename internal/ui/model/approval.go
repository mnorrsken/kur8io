package model

import "time"

// Access is what the API server says about a user and one object.
type Access struct {
	// User is the name Kubernetes knows them by.
	User    string
	Allowed bool
}

// Decision is a human's answer to one remediation.
type Decision struct {
	Name string
	// UID of the remediation the human saw.
	UID string
	// Approval is Approved or Rejected.
	Approval string
	User     string
}

// ApprovedBy is who set a remediation's approval.
type ApprovedBy struct {
	// User is known when it was set in this UI.
	User string `json:"user,omitempty"`
	// Program that set it, such as kubectl-edit.
	Program string     `json:"program"`
	Time    *time.Time `json:"time,omitempty"`
}
