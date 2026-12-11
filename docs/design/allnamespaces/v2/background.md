# Background and rationale

Why AllNamespaces exists, what constrains it, and which questions it does not answer.
Read this if you want the motivation behind [allnamespaces-design.md](allnamespaces-design.md).

## Today: OwnNamespace

OADP is installed through OLM with `OwnNamespace`. OLM creates the
CSV-declared ServiceAccounts only in the operator's install namespace, and
creates RBAC in both install-namespace (`permissions`) and cluster scope
(`clusterPermissions`). The operator watches that namespace; each DPA deploys
Velero, NodeAgent, and any optional operands into the same namespace.

That model gives every customer one operator namespace. Serving several
tenants means installing the operator several times — which OLMv1's default
cluster-scoped model does not support.

## What AllNamespaces adds

`AllNamespaces` lets one OADP operator reconcile the same OADP custom
resources — DPA, DPT, and CloudStorage — in tenant namespaces, gated by one
allowlist. Each DPA still deploys its own Velero and NodeAgent in its own
namespace. One operator, one DPA per tenant namespace, one Velero per DPA.
The operator namespace remains the install namespace and is distinct from the
set of namespaces the operator reconciles.

## Why not AllNamespaces-only in 1.7

An AllNamespaces-only 1.7 CSV cannot upgrade a 1.6 OwnNamespace installation.
The existing namespaced OperatorGroup is incompatible with the new CSV's
install modes, so OLM fails the upgrade with `UnsupportedOperatorGroup` and
leaves the Subscription, InstallPlan, and CSV in a failed transition. Dual-mode
avoids this: upgrade to the 1.7 dual-mode CSV under the existing OperatorGroup,
then swap the OperatorGroup to global. The failed-transition paths are
documented in [upgrade-failure-analysis.md](../upgrade-failure-analysis.md).

## OLM constraints that shape the design

- OLM creates CSV-declared ServiceAccounts **only** in the install namespace;
  tenant identities are never created by OLM.
- OLM creates RBAC from two CSV sections: `permissions` → install-namespace
  Roles/RoleBindings; `clusterPermissions` → cluster ClusterRoles/CRBs. In
  AllNamespaces mode, `permissions` is additionally lifted to a same-named
  ClusterRole/CRB, while the install-namespace Role/RoleBinding stays in place.
- OLM never creates tenant-namespace SAs or RBAC; tenant RBAC is OADP's problem.
- 1.7 ships the dual-mode CSV under OLMv0; OLMv1 remains a later transition
  with cluster-scoped `ClusterExtension`, but still validates CSV
  `installModes` and renders CSV RBAC, so the bundle must keep both modes
  supported.
- OLMv1 is cluster-scoped; the allowlist and the cache-scope problem remain.

Opportunities this design deliberately declines to take: a fourth controller
to watch the ConfigMap, admission-time rejection of denied CRs (deferred, not
rejected), and cache scoping in 1.7 (open decision).

## Version evolution

OADP 1.5 introduced NAC and had no VM File Restore. OADP 1.6 added VM File
Restore and expanded Velero/operator RBAC for VM and KubeVirt operations.
OADP 1.7 adds the dual-mode install, `OPERATOR_NAMESPACE`, the missing NAC
`permissions` entry, and the operator RBAC needed to manage per-DPA workload
ClusterRoles/CRBs. AllNamespaces adds no new permission *rules*; it changes
which RBAC objects OLM creates and binds, and which identities OADP creates
for tenants.
