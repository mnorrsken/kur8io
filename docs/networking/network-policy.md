# NetworkPolicies that block what the cluster needs

Part of the domain [`networking`](README.md).

The usual cause is a "deny all" policy without a second one that lets DNS through. The pods
run, but every name lookup in them fails.

| Check | What is blocked | Whose pods |
| --- | --- | --- |
| `networking-policy-blocks-dns` | From the pod to the cluster's DNS server, UDP port 53 | Infrastructure namespaces |
| `networking-policy-blocks-api` | From the pod to the API servers. Only pods with a token of a ServiceAccount that is not `default` | Infrastructure namespaces |
| `networking-policy-blocks-dns-server` | Into the DNS server | The whole cluster |

The incident is on the policy to blame, and the evidence has the names of all policies that
limit the pod and of the pods that are blocked. When several policies do it together, the one
that selects all pods of the namespace is named first.

An AdminNetworkPolicy goes before every NetworkPolicy, and the BaselineAdminNetworkPolicy
counts only for pods that no NetworkPolicy limits. Kuratio evaluates both and names them too.

The DNS server is `kube-dns` in `kube-system`, or `dns-default` in `openshift-dns` on OKD and
OpenShift. There its pods listen on port **5353**. Policies see the port of the pod, not that
of the Service, so one that allows port 53 lets no DNS through on OKD.

Kuratio changes nothing: a policy is there for a reason.

## What it does not see

The controller reads the policies and works out what they allow. It sends no packets. So:

- It does not know whether the network plugin enforces policies at all. Plain Flannel does
  not.
- A pod that a policy selects by its labels, and lets connect to nothing at all, is left out:
  that is on purpose.
- Cilium's and Calico's own policies, and a `ClusterNetworkPolicy`, are not evaluated. They can allow what a NetworkPolicy does not, so where there is one, nothing is
  reported: with a cluster-wide one for the whole cluster, else for its namespace.
- An AdminNetworkPolicy that may match or not (its peers are nodes, or two have the same
  priority), or that a node could not set up, counts as "allowed".
- With Cilium, an `ipBlock` does not match the nodes, so it does not open the way to the API
  servers. Kuratio thinks that it does.

## Let DNS through

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: allow-dns
spec:
  podSelector: {}
  policyTypes: [Egress]
  egress:
    - to:
        - namespaceSelector:
            matchLabels: {kubernetes.io/metadata.name: kube-system}
          podSelector:
            matchLabels: {k8s-app: kube-dns}
      ports:
        - {port: 53, protocol: UDP}
        - {port: 53, protocol: TCP}
```
