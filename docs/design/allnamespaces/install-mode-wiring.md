# OADP Install-Mode Wiring

_Status: Draft — 2026-12-04_

This document shows how OLM, the OperatorGroup, the CSV, ServiceAccounts, RBAC, the operator manager cache, DataProtectionApplications (DPAs), and Velero fit together in each install mode.
It is a public-safe reference; customer migration mechanics and release timelines are out of scope.
See [AllNamespaces install mode and multi-tenant DPA support](archived/allnamespaces-multitenancy-design.md) for the design decisions this wiring supports.

## Legend

- `[ns]` — namespace-scoped object
- `[cluster]` — cluster-scoped object
- `[watch]` — manager cache watch scope
- Arrows show control or data flow, not network traffic.

## OwnNamespace

```text
+-- OWNNAMESPACE - OLMv0, namespace-scoped -----------------------------------+
|                                                                            |
|  CONTROL PLANE (OLM install time)                                          |
|                                                                            |
|  +----------------+   +----------------+   +------------------+   +------------------+
|  | OperatorGroup  |-->| CSV            |-->| OLM creates      |-->| Operator         |
|  | [ns]           |   | [ns]           |   | SAs + RBAC       |   | Deployment [ns]  |
|  | targetNS:      |   | installModes:  |   | permissions [ns] |   | WATCH_NAMESPACE= |
|  |  - openshift   |   |  OwnNS: true   |   |  -> Role + RB    |   |   openshift-adp  |
|  |    -adp        |   |  AllNS: false  |   | clusterPerm [cl] |   | OPERATOR_NS=     |
|  +----------------+   +----------------+   |  -> CR + CRB     |   |   openshift-adp  |
|                                            | SAs: controller, |   +--------+---------+
|                                            |      velero, ... |            |
|                                            +------------------+            v
|                                                                   +------------------+
|                                                                   | Manager cache    |
|  +-- CLUSTER-SCOPED RBAC -------------------------------------+   | watch:           |
|  | CSV.clusterPermissions -> ClusterRole -> ClusterRoleBinding|   |   openshift-adp  |
|  |   -> operator SA: openshift-adp-controller-manager         |   +--------+---------+
|  |   -> velero SA:   openshift-adp/velero                     |            |
|  | Change 5: ClusterRole oadp-velero                          |            v
|  |           CRB oadp-velero-openshift-adp                    |   +------------------+
|  +------------------------------------------------------------+   | DPA: oadp-sample |
|                                                                   | [ns: openshift-  |
|                                                                   |      adp]        |
|                                                                   +--------+---------+
|                                                                            |
|                                                                            v
|                                                                   +------------------+
|                                                                   | Operator         |
|                                                                   | reconciler       |
|                                                                   |  +-> Velero      |
|                                                                   |  |   Deployment  |
|                                                                   |  |   SA: velero  |
|                                                                   |  |   VELERO_NS=  |
|                                                                   |  |   openshift-  |
|                                                                   |  |     adp       |
|                                                                   |  +-> BSL / VSL / |
|                                                                   |      NodeAgent   |
|                                                                   +------------------+
|                                                                            |
|  +-- NAMESPACE tenant-a --------------------------------------------------+
|  | DPA: tenant-dpa [ns]                                                   |
|  |   -> not in manager cache                                              |
|  |   -> not reconciled in OwnNamespace                                    |
|  +------------------------------------------------------------------------+
|                                                                            |
+----------------------------------------------------------------------------+
```

Notes:

- OwnNamespace scopes the manager cache and the CSV `permissions` RoleBindings.
- `permissions` creates install-namespace Roles/RoleBindings.
- `clusterPermissions` creates cluster-scoped ClusterRoles/ClusterRoleBindings in both install modes.
- The CSV is not copied to tenant namespaces.
- The CSV box shows the mode selected by the OperatorGroup. A dual-mode CSV also declares `AllNamespaces: true`; the OperatorGroup determines the active mode.
- The manager cache is gated to the operator namespace in OwnNamespace mode. DPAs in tenant namespaces are neither watched nor reconciled.

## AllNamespaces

```text
+-- ALLNAMESPACES - OLMv0, cluster-scoped ------------------------------------+
|                                                                            |
|  CONTROL PLANE (OLM install time)                                          |
|                                                                            |
|  +----------------+   +----------------+   +------------------+   +------------------+
|  | OperatorGroup  |-->| CSV            |-->| OLM creates      |-->| Operator         |
|  | [ns]           |   | [ns]           |   | SAs + RBAC       |   | Deployment [ns]  |
|  | spec: {}       |   | installModes:  |   | permissions [ns] |   | WATCH_NAMESPACE= |
|  | global         |   |  AllNS: true   |   |  -> ClusterRole  |   |   ""             |
|  | status.ns: [""]|   |  OwnNS: true   |   |     + CRB        |   | OPERATOR_NS=     |
|  +----------------+   |  (dual-mode)   |   | clusterPerm [cl] |   |   openshift-adp  |
|                       +----------------+   |  -> CR + CRB     |   +--------+---------+
|                                            | SAs in openshift-|            |
|                                            | adp ONLY         |            v
|                                            +------------------+   +------------------+
|                                                                   | Manager cache    |
|  +-- CLUSTER-SCOPED RBAC -------------------------------------+   | watch:           |
|  | CSV.permissions -> lifted ClusterRole + CRB                |   |   all namespaces |
|  |   (install-ns Roles/RoleBindings remain)                   |   |                  |
|  | CSV.clusterPermissions -> ClusterRole + CRB                |   +--------+---------+
|  |   -> operator SA: openshift-adp-controller-manager         |            |
|  |   -> velero SA:   openshift-adp/velero                     |            |
|  | Change 5: SA velero in each DPA namespace                  |            |
|  |           ClusterRole oadp-velero                          |            |
|  |           CRB oadp-velero-<DPA namespace>                  |            |
|  +------------------------------------------------------------+            |
|                                                                            |
|                 +----------------------------------------------------------+
|                 |                                                          |
|                 v                                                          v
|        +------------------+                                      +------------------+
|        | DPA: oadp-sample |                                      | DPA: tenant-dpa  |
|        | [ns: openshift-  |                                      | [ns: tenant-a]   |
|        |      adp]        |                                      |                  |
|        +--------+---------+                                      +--------+---------+
|                 |                                                          |
|                 v                                                          v
|        +------------------+                                      +------------------+
|        | Velero Deployment|                                      | Velero Deployment|
|        | [ns: openshift-  |                                      | [ns: tenant-a]   |
|        |      adp]        |                                      |                  |
|        | SA: velero       |                                      | SA: velero       |
|        | VELERO_NS=       |                                      | VELERO_NS=       |
|        |   openshift-adp  |                                      |   tenant-a       |
|        | watch: Backups / |                                      | watch: Backups / |
|        | Restores / BSLs  |                                      | Restores / BSLs  |
|        +------------------+                                      +------------------+
|                                                                            |
|  +-- NAMESPACE tenant-a --------------------------------------------------+
|  | DPA: tenant-dpa [ns]                                                   |
|  |   -> in the manager cache (all namespaces today; the design may scope   |
|  |      this cache to the tenant allowlist)                               |
|  |   -> Velero SA + RBAC created in tenant-a by the operator              |
|  +------------------------------------------------------------------------+
|                                                                            |
|  NOTES                                                                     |
|  - WATCH_NAMESPACE="" is OLM's all-namespaces signal.                      |
|  - OPERATOR_NAMESPACE=openshift-adp still drives PSA/CLI/VMDP setup.       |
|  - OLM creates SAs only in openshift-adp; tenant SAs are operator-created. |
|  - The tenant allowlist gates which namespaces may reconcile the OADP    |
|    CRs (DPA, DPT, CloudStorage).                                          |
|  - OLMv0 aggregate admin/edit/view roles can permit CR creation by users  |
|    in other namespaces; the allowlist is the operator-side control.       |
|                                                                            |
+----------------------------------------------------------------------------+
```

Notes:

- `WATCH_NAMESPACE=""` is OLM's all-namespaces signal.
- `OPERATOR_NAMESPACE=openshift-adp` still drives PSA labeling and CLI/VMDP setup.
- The CSV box shows the dual-mode bridge. An AllNamespaces-only CSV sets `OwnNamespace: false`; the runtime wiring is otherwise the same.
- OLM creates the CSV-declared ServiceAccounts only in `openshift-adp`; the operator creates tenant workload SAs on demand.
- kubevirt-datamover is the only cross-namespace singleton operand. NAC and VMFR are operator-namespace-only; the operator-namespace DPA owns them, and no tenant SAs, ClusterRoles, or CRBs are ever created for them.
- OLMv0 creates install-namespace Roles/RoleBindings from CSV `permissions` and cluster-scoped ClusterRoles/CRBs from `clusterPermissions`.
- In AllNamespaces mode, OLM lifts each `permissions` Role/RoleBinding to a same-named ClusterRole/CRB while leaving the install-namespace Role/RoleBinding in place.
- OLMv0's aggregated `admin`/`edit`/`view` ClusterRoles can allow users in other namespaces to create the OADP CRs (DPA, DPT, CloudStorage). The tenant allowlist decides whether the operator reconciles them.
- The manager cache may be scoped to the tenant allowlist. Cache scope is a separate design decision; see the main design document.

## OLMv1

```text
+-- OLMv1 - ClusterExtension, cluster-scoped ----------------------------------+
|                                                                            |
|  CONTROL PLANE (OLMv1 install time)                                        |
|                                                                            |
|  +----------------+   +----------------+   +------------------+   +------------------+
|  | ClusterCatalog |-->| ClusterExtension|-->| Bundle CSV       |-->| Operator         |
|  | [cluster]      |   | [cluster]      |   | (rendered)       |   | Deployment [ns]  |
|  |                |   | spec.namespace:|   | installModes     |   | WATCH_NAMESPACE= |
|  |                |   |   openshift-adp|   | validated        |   |   ""             |
|  |                |   | serviceAccount:|   | permissions /    |   | OPERATOR_NS=     |
|  |                |   |   deprecated   |   | clusterPerms ->  |   |   openshift-adp  |
|  |                |   |   ignored      |   | RBAC             |   +--------+---------+
|  |                |   | source: Catalog|   | SAs in install ns|            |
|  +----------------+   +----------------+   +------------------+            v
|                                                                   +------------------+
|  +-- NO OPERATORGROUP ------------------------------------------+   | Manager cache    |
|  | OLMv1 operator-controller uses its own cluster-admin SA.    |   | watch:           |
|  | ClusterExtension is cluster-scoped.                         |   |   all namespaces |
|  | spec.namespace is the install namespace, not a watch scope. |   +--------+---------+
|  +------------------------------------------------------------+            |
|                                                                            |
|                 +----------------------------------------------------------+
|                 |                                                          |
|                 v                                                          v
|        +------------------+                                      +------------------+
|        | DPA: oadp-sample |                                      | DPA: tenant-dpa  |
|        | [ns: openshift-  |                                      | [ns: tenant-a]   |
|        |      adp]        |                                      |                  |
|        +--------+---------+                                      +--------+---------+
|                 |                                                          |
|                 v                                                          v
|        +------------------+                                      +------------------+
|        | Velero Deployment|                                      | Velero Deployment|
|        | [ns: openshift-  |                                      | [ns: tenant-a]   |
|        |      adp]        |                                      |                  |
|        | SA: velero       |                                      | SA: velero       |
|        | (OLM-created)    |                                      | (operator-       |
|        | VELERO_NS=       |                                      |  created)        |
|        |   openshift-adp  |                                      | VELERO_NS=       |
|        | watch: Backups / |                                      |   tenant-a       |
|        | Restores / BSLs  |                                      | watch: Backups / |
|        |                  |                                      | Restores / BSLs  |
|        +------------------+                                      +------------------+
|                                                                            |
|  +-- OPERATOR-MANAGED TENANT WORKLOAD RBAC -------------------------------+
|  | SA velero [ns: each tenant DPA namespace]                               |
|  | ClusterRole oadp-velero [cluster]                                       |
|  | ClusterRoleBinding oadp-velero-<tenant namespace> [cluster]             |
|  |   -> velero SA [ns: <tenant namespace>]                                 |
|  +------------------------------------------------------------------------+
|                                                                            |
|  +-- OLMv1 NOTES ---------------------------------------------------------+
|  | No OperatorGroup and no user-selectable install mode.                   |
|  | CSV installModes are still validated; AllNamespaces support is required.|
|  | CSV permissions/clusterPermissions are rendered into RBAC.              |
|  | CSV-declared SAs are created in the install namespace only.             |
|  | OLMv1 sets olm.targetNamespaces; AllNamespaces resolves to "".          |
|  | Uninstall is cascading; use --cascade=orphan to retain CRDs and data.   |
|  | PSA labels are not managed by OLMv1.                                    |
|  +------------------------------------------------------------------------+
|                                                                            |
+----------------------------------------------------------------------------+
```

Notes:

- OLMv1 has no OperatorGroup and no user-selectable install mode. The CSV's
  `installModes` are still validated; AllNamespaces support is required unless
  the namespaced Tech Preview is enabled.
- `ClusterExtension` is cluster-scoped; `spec.namespace` is the install
  namespace, not a watch scope.
- `spec.serviceAccount` is deprecated and ignored. OLMv1's operator-controller
  uses its own cluster-admin ServiceAccount for install operations.
- The workload ServiceAccount comes from the CSV deployment spec. OLMv1
  renders the CSV `permissions`/`clusterPermissions` into RBAC and binds it to
  that ServiceAccount.
- OLMv1 creates the CSV-declared ServiceAccounts in the install namespace only.
  Tenant-namespace SAs are operator-created.
- OLMv1 sets `olm.targetNamespaces` on the Deployment; AllNamespaces resolves
  to `""`, not unset.
- Uninstall follows Kubernetes cascading deletion. Use
  `oc delete clusterextension <name> --cascade=orphan` to retain CRDs and data.
- PSA labels are not managed by OLMv1; the operator must handle them explicitly.

## Comparison

| Aspect | OwnNamespace | AllNamespaces | OLMv1 |
|---|---|---|---|
| OperatorGroup | namespaced target | global (`spec: {}`) | none |
| installModes | `OwnNamespace: true` | `AllNamespaces: true` | validated; AllNamespaces required |
| `WATCH_NAMESPACE` | `openshift-adp` | `""` | `""` |
| Manager cache | `openshift-adp` | all namespaces today; allowlist-scoped per design | all namespaces; allowlist still applies |
| OLM-created SAs | all in `openshift-adp` | only `openshift-adp` | only `openshift-adp` from CSV |
| CSV RBAC | `permissions` Roles/RBs + `clusterPermissions` CRs/CRBs | same, plus lifted `permissions` CRs/CRBs | rendered; `permissions` lifted in AllNamespaces |
| CSV copies | none | every namespace | not applicable |
| Uninstall | OLMv0 | OLMv0 | cascading deletion |

## References

- [AllNamespaces install mode and multi-tenant DPA support](archived/allnamespaces-multitenancy-design.md)
- [OLM OperatorGroup design](https://github.com/operator-framework/operator-lifecycle-manager/blob/master/doc/design/operatorgroups.md)
- [OLM OperatorGroup documentation](https://olm.operatorframework.io/docs/concepts/crds/operatorgroup)
- [OLMv1 design decisions](https://operator-framework.github.io/operator-controller/project/olmv1_design_decisions/)
- [OLMv1 limitations](https://operator-framework.github.io/operator-controller/project/olmv1_limitations/)
- [operator-controller registry+v1 renderers (release-5.2)](https://github.com/openshift/operator-framework-operator-controller/blob/release-5.2/internal/operator-controller/rukpak/render/registryv1/generators/generators.go)
- [operator-controller bundle provider (release-5.2)](https://github.com/openshift/operator-framework-operator-controller/blob/release-5.2/internal/operator-controller/applier/provider.go)
