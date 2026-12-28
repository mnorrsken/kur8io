package model

// ArgoCD is the one tool whose objects may be edited here.
const ArgoCD = "Argo CD"

// ManagedBy is a tool that writes an object from somewhere else, such as git.
type ManagedBy struct {
	Tool string `json:"tool"`
	// Name of its application or release, when known.
	Name string `json:"name,omitempty"`
}

// Editable says whether a person may change the object here. Argo CD's objects
// may be, for now; what other tools write is read-only.
func (m *ManagedBy) Editable() bool { return m == nil || m.Tool == ArgoCD }
