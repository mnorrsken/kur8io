package kube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/mnorrsken/kur8io-ui/internal/model"
)

var remediations = schema.GroupVersionResource{Group: Group, Version: Version, Resource: model.Remediations}

// AsUser makes every change to the cluster, as the signed-in user. It has no
// credentials of its own: every call uses the user's token, so the API server
// knows the human and its RBAC decides.
type AsUser struct{ cfg *rest.Config }

// NewAsUser returns a client for the cluster of cfg. The credentials in cfg are
// not used.
func NewAsUser(cfg *rest.Config) *AsUser {
	c := rest.AnonymousClientConfig(cfg)
	c.Timeout = 10 * time.Second
	return &AsUser{cfg: c}
}

func (a *AsUser) as(token string) (*rest.Config, error) {
	if token == "" {
		return nil, errors.New("no user token")
	}
	c := rest.CopyConfig(a.cfg)
	c.BearerToken = token
	return c, nil
}

// Access asks the API server who the user is, and whether they may do this to
// the object.
func (a *AsUser) Access(ctx context.Context, token, verb, resource, name string) (model.Access, error) {
	cfg, err := a.as(token)
	if err != nil {
		return model.Access{}, err
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return model.Access{}, fmt.Errorf("creating clientset: %w", err)
	}
	who, err := cs.AuthenticationV1().SelfSubjectReviews().Create(ctx, &authenticationv1.SelfSubjectReview{}, metav1.CreateOptions{})
	if err != nil {
		return model.Access{}, fmt.Errorf("asking who the user is: %w", err)
	}
	may, err := cs.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authorizationv1.SelfSubjectAccessReview{
		Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authorizationv1.ResourceAttributes{
			Group: Group, Version: Version, Resource: resource, Verb: verb, Name: name,
		}},
	}, metav1.CreateOptions{})
	if err != nil {
		return model.Access{}, fmt.Errorf("asking what the user may do: %w", err)
	}
	return model.Access{User: who.Status.UserInfo.Username, Allowed: may.Status.Allowed}, nil
}

// Approve sets spec.approval. The UID makes sure that it is the remediation the
// user saw, not a newer one with the same name. user is recorded as the field
// manager: Kubernetes keeps no other trace of the person on the object.
func (a *AsUser) Approve(ctx context.Context, token string, d model.Decision) error {
	cfg, err := a.as(token)
	if err != nil {
		return err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return fmt.Errorf("creating dynamic client: %w", err)
	}
	patch, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"uid": d.UID},
		"spec":     map[string]any{"approval": d.Approval},
	})
	if err != nil {
		return fmt.Errorf("encoding patch: %w", err)
	}
	if _, err := dyn.Resource(remediations).Patch(ctx, d.Name, types.MergePatchType, patch,
		metav1.PatchOptions{FieldManager: fieldManager(d.User)}); err != nil {
		return fmt.Errorf("setting the approval: %w", err)
	}
	return nil
}

// managerPrefix starts the field manager of what this UI writes; the user
// follows.
const managerPrefix = "kur8io-ui:"

// maxFieldManager is the API server's limit, in bytes.
const maxFieldManager = 128

// fieldManager names the user within the API server's rules: printable, and at
// most 128 bytes.
func fieldManager(user string) string {
	s := managerPrefix + strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) || r == utf8.RuneError {
			return '_'
		}
		return r
	}, user)
	for len(s) > maxFieldManager {
		_, n := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-n]
	}
	return s
}

// ApprovedBy reads the remediation and says who set its approval. The cache
// cannot tell: it drops managed fields.
func (c *Cache) ApprovedBy(ctx context.Context, name string) (*model.ApprovedBy, error) {
	u, err := c.dyn.Resource(remediations).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("reading remediation: %w", err)
	}
	return ApprovalSetBy(u.Object), nil
}

// ApprovalSetBy finds who set spec.approval in an object's managed fields, or
// nil. Only an approval from this UI names a user; others name a program, such
// as kubectl-edit. It is a label for people, not proof: who may patch may also
// choose the field manager. The API server's audit log is the proof.
func ApprovalSetBy(o map[string]any) *model.ApprovedBy {
	u := unstructured.Unstructured{Object: o}
	for _, m := range u.GetManagedFields() {
		if m.FieldsV1 == nil {
			continue
		}
		var f struct {
			Spec map[string]any `json:"f:spec"`
		}
		if json.Unmarshal(m.FieldsV1.GetRawBytes(), &f) != nil {
			continue
		}
		if _, ok := f.Spec["f:approval"]; !ok {
			continue
		}
		by := &model.ApprovedBy{Program: m.Manager}
		if user, ok := strings.CutPrefix(m.Manager, managerPrefix); ok {
			by.Program, by.User = strings.TrimSuffix(managerPrefix, ":"), user
		}
		if m.Time != nil {
			by.Time = &m.Time.Time
		}
		return by
	}
	return nil
}
