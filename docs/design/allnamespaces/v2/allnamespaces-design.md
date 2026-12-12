# AllNamespaces install mode and multi-tenant OADP in OpenShift

**Status:** Draft for OADP 1.7 (v2, supersedes [allnamespaces-multitenancy-design.md](../allnamespaces-multitenancy-design.md) when promoted)

**Audience:** OADP engineers and reviewers

> This document specifies the design. It does not explain why dual-mode is
> necessary (that is [background.md](background.md)), contain the CVE-2026-133354
> analysis (that is [tenant-trust-model.md](tenant-trust-model.md)), serve as the
> migration runbook (that is [multi-install-migration.md](multi-install-migration.md)),
> or carry test receipts. Open items are §8.

```mermaid
flowchart LR
    OLM[OLM install model<br/>one operator per install] --> MN[Need: many tenants, one operator]
    CVE[CVE-2026-133354<br/>role aggregation] --> TR[Tenant trust model]
    MN --> Design
    TR --> Design
    subgraph Design[AllNamespaces design]
        direction TB
        A[Install mode and identity<br/>install modes · namespace resolution<br/>tenant RBAC and workload identity]
        B[The gate<br/>allowlist · denial contract<br/>tenant boundary layer]
        C[Operands and cache<br/>singleton datamover · NAC/VMFR<br/>cache scope]
    end
    Design --> Mig[Migration runbook]
```

## How to read this

This document is the design. The supporting material lives in sibling
documents — read them as appendices, not as alternatives:

| If you want… | Go to |
|---|---|
| Why dual-mode is required and the OLM/OLMv1 constraints | [background.md](background.md) |
| The CVE-2026-133354 tenant trust model | [tenant-trust-model.md](tenant-trust-model.md) |
| How to migrate several existing installs into one operator | [multi-install-migration.md](multi-install-migration.md) |
| Vocabulary | [glossary.md](glossary.md) |

Reading path for a reviewer: this document, then `tenant-trust-model.md`.
For the OLM wiring detail: [install-mode-wiring.md](../install-mode-wiring.md).

## 1. Summary

OADP 1.7 ships a dual-mode ClusterServiceVersion (CSV): `OwnNamespace` and
`AllNamespaces` are both available in the same bundle. OwnNamespace behavior is
unchanged. AllNamespaces lets one operator instance reconcile the OADP custom
resources — `DataProtectionApplication` (DPA), `DataProtectionTest` (DPT), and
`CloudStorage` — across multiple tenant namespaces, gated by a
cluster-admin-managed tenant namespace allowlist.

Each DPA deploys its own Velero and NodeAgent in its own namespace. The
operator is one per installation and lives in the install namespace; tenant
workloads and their identities live in tenant namespaces; the allowlist
decides which tenant CRs may reconcile and which per-tenant RBAC the operator
creates.

## 2. Scope

**In scope:** the dual-mode CSV; operator namespace resolution; per-DPA
workload identity and RBAC; the tenant namespace allowlist and the reconcile
gate; manager cache scope (including the open decision); singleton and
operator-namespace-only operands; the tenant trust model and its security
consequences (in summary form; see the linked trust-model document).

**Out of scope:** OLMv1 migration mechanics; per-tenant PSA labeling, CLI/VMDP
setup, and resource quotas; automatic migration of existing OwnNamespace
installs; admission-time rejection (deferred, see §8).

## 3. Install mode and identity

```mermaid
flowchart LR
    subgraph OLM[Install]
        OG[OperatorGroup] --> CSV[CSV]
        CSV --> OP[OADP operator Deployment]
    end
    subgraph Tenant[Tenant namespace]
        DPA[DPA]
        Workloads[Velero and operands]
    end
    DPA --> OP
    OP --> GATE[tenant boundary layer]
    GATE --> CM[(oadp-tenant-namespace-allowlist)]
    GATE -->|allow| SA[velero SA and per-namespace CRB]
    SA --> Workloads
```

The diagram is the whole model in one picture: OLM owns the install namespace,
the tenant DPA owns the workloads, the gate is the only control point.

### 3.1 Install modes and operator namespace resolution

The CSV declares both modes; the OperatorGroup selects the active one.

Two environment variables, set by OLM in every install mode, decide the
install mode and nothing else:

- **`WATCH_NAMESPACE` — which install mode** (from `olm.targetNamespaces`):
  a namespace name means `OwnNamespace`; `""` means `AllNamespaces`; unset is
  a configuration error. Read only for install-mode detection (and, as a
  fallback when `OPERATOR_NAMESPACE` is unset, by the STS credential flow).
  Never used to look up cluster objects.
- **`OPERATOR_NAMESPACE` — where the operator lives** (the pod's
  `metadata.namespace` via fieldRef): always the install namespace, never
  empty. Everything that needs the operator's own namespace uses this:
  PSA labeling, CLI/VMDP setup, the tenant allowlist ConfigMap, STS
  credential creation.

Rule of thumb: `WATCH_NAMESPACE` picks the mode; `OPERATOR_NAMESPACE` locates
the pod.


### 3.2 Identity and RBAC model

OLM creates CSV-declared ServiceAccounts only in the install namespace, and
creates RBAC from `permissions` (as install-namespace Roles/RoleBindings)
and `clusterPermissions` (as cluster ClusterRoles/CRBs). In AllNamespaces
mode the `permissions` Role/RoleBinding is additionally lifted to a
same-named ClusterRole/CRB. OLM never creates tenant-namespace SAs or RBAC.
That is the central constraint behind this design.

The operator owns exactly one stable ClusterRole, `oadp-velero`, whose rules
mirror the CSV `clusterPermissions` for the `velero` ServiceAccount (including
`securitycontextconstraints use privileged`). The rules are kept in sync with
the CSV by a contract test; drift would give tenant workloads the wrong
permissions. The operator's own RBAC on `clusterroles` is scoped to
`bind`/`patch`/`update` with `resourceNames: [oadp-velero]`; `escalate`
remains unscoped because the create path carries no object name.

Tenant identity per DPA:

| Object | Created by | Owners | Lifetime |
|---|---|---|---|
| `velero` ServiceAccount (tenant ns) | Operator | DPA (`SetControllerReference`) | DPA deletion |
| `oadp-velero-<ns>` ClusterRoleBinding | Operator | none (cluster-scoped) | DPA deletion, allowlist revocation, or stale-binding cleanup |
| `oadp-velero` ClusterRole | Operator | none (shared) | never deleted; shared by all DPAs |
| Velero Deployment / NodeAgent DaemonSet | Operator | DPA | operand disable or DPA deletion |

Kubevirt-datamover uses the `velero` ServiceAccount and adds no separate
identity. NAC and VMFR are **operator-namespace-only**; they have no tenant
ServiceAccount, ClusterRole, or binding, ever — their identities are
OLM-owned in the operator namespace.

```mermaid
sequenceDiagram
    participant DPA
    participant TenantDPA as Tenant DPA
    participant Operator
    participant RBAC
    participant Workload

    DPA->>Operator: Enable NAC or VMFR (operator namespace)
    Note over Operator: OLM-owned SA/RBAC already exist there, nothing to create
    Operator->>Workload: Create Deployment

    DPA->>Operator: Disable NAC or VMFR
    Operator->>Workload: Delete Deployment

    TenantDPA->>Operator: Enable NAC or VMFR
    Note over Operator: OperandNotAllowed, the operand is not reconciled

    DPA->>Operator: Delete DPA
    Operator->>RBAC: SA garbage-collected through ownerRef
    Operator->>RBAC: CRB cleanup is best-effort
```

Revocation: removing a namespace from the allowlist is revocation, not just
a pause. The stale-binding cleanup deletes the namespace's workload CRBs
(`oadp-velero-<ns>`, and legacy `oadp-non-admin-controller-<ns>` /
`oadp-vm-file-restore-controller-manager-<ns>` bindings) whenever it
observes them. Velero and NodeAgent keep running but have no cluster access
until their namespace is re-allowlisted. Workloads, SAs, and the stable
`oadp-velero` ClusterRole are not deleted.

## 4. The gate

### 4.1 Tenant namespace allowlist

The allowlist — ConfigMap `oadp-tenant-namespace-allowlist` in the operator
namespace, key `namespaces` — is the control point for multi-tenant
AllNamespaces. It decides which tenant CRs may reconcile, which tenant
workload identities the operator creates, and which namespaces the cache
needs to watch (the cache scope itself is an open decision, §8).

Rules:

- The operator namespace is **always implicitly allowed**; the ConfigMap
  cannot remove it and is not consulted in OwnNamespace mode.
- The operator creates the ConfigMap with an empty `namespaces` key on first
  reconcile when it is absent; a missing ConfigMap means no tenants; a
  missing or empty key means no tenants; the ConfigMap is never overwritten.
  If it is deleted, the operator recreates the empty default.
- The allowlist is evaluated at the top of every reconcile, before any
  validation or network call. A CR in a denied namespace is reconciled no
  further and is stamped with `NamespaceNotAllowed`: DPA → `Reconciled=False`,
  DPT → `Status.Phase=Denied`, CloudStorage → `BucketReady=False`. All three
  carry the same reason string.
- Denial is convergence, not rejection of the namespaced object: CR updates
  in a denied namespace are accepted by the API, and the CR reconciles as
  soon as its namespace is allowlisted (no rollout required).
- All three controllers watch the ConfigMap and re-enqueue their own CRs
  when it changes.

```mermaid
flowchart LR
    DPA[DataProtectionApplication] --> DPAK[DPA reconciler]
    DPT[DataProtectionTest] --> DPTK[DPT reconciler]
    CS[CloudStorage] --> CSK[CloudStorage reconciler]
    DPAK --> GATE[tenant boundary layer]
    DPTK --> GATE
    CSK --> GATE
    GATE --> CM[(oadp-tenant-namespace-allowlist ConfigMap)]
    GATE -->|allow| OK[Reconcile resources]
    GATE -->|deny| NS[NamespaceNotAllowed: condition or phase, metric, event]
```

*One gate, three controllers: the same allowlist decision serves DPA, DPT, and
CloudStorage; every denial carries `NamespaceNotAllowed`.*

```mermaid
sequenceDiagram
    participant Admin
    participant CM as Tenant allowlist ConfigMap
    participant Operator
    participant API as Kubernetes API
    participant Tenant as Tenant namespace
    participant Cluster as Cluster-scoped
    participant Workload

    Admin->>CM: Configure allowed tenant namespaces
    Note over Tenant,Cluster: Tenant namespace is empty
    Admin->>API: Create DPA in tenant namespace
    Operator->>CM: Read tenant allowlist
    Operator->>Operator: Check namespace

    alt Namespace not allowed
        Operator->>API: Set Reconciled=False, NamespaceNotAllowed
        Note over Tenant: No SA, RBAC, or workload is created
    else Namespace allowed
        Operator->>API: Create velero ServiceAccount
        API-->>Tenant: SA velero, ownerRef to DPA
        Operator->>API: Ensure stable ClusterRole oadp-velero
        API-->>Cluster: ClusterRole oadp-velero, shared by DPAs
        Operator->>API: Create CRB oadp-velero-tenant-a
        API-->>Cluster: CRB subject tenant-a/velero
        Operator->>API: Create Velero and NodeAgent
        API-->>Tenant: Deployment and DaemonSet
        Workload->>API: Pod uses SA velero
        API-->>Workload: Authorized through SA, CRB, and ClusterRole
    end

    Note over Operator: NAC and VMFR are operator-namespace-only, no tenant SA/ClusterRole/CRB is ever created for them
```

*The happy and unhappy paths for a tenant DPA: allowlisted means the operator
creates the velero SA and binds it, and the workload runs; denied means the
namespace stays untouched.*

```mermaid
sequenceDiagram
    participant Admin
    participant CM as tenant allowlist ConfigMap
    participant Tenant
    participant Operator
    participant DPA
    participant RBAC
    participant Workload

    Admin->>CM: Set allowed tenant namespaces
    Tenant->>DPA: Create DPA in tenant namespace
    Operator->>CM: Read allowlist
    Operator->>Operator: Check namespace

    alt Namespace allowed
        Operator->>RBAC: Create per-DPA SA and CRB
        Operator->>Workload: Reconcile Velero and operands
    else Namespace not allowed
        Operator->>DPA: Reconciled=False, NamespaceNotAllowed
        Note over Operator: No SA, RBAC, or workload is created
    end
```

*The same contract, compressed: allowed triggers SA/CRB creation and
reconciliation; denied sets `NamespaceNotAllowed` and creates nothing.*

```mermaid
flowchart TD
    REQ([Reconcile request]) --> NS{namespace}
    NS -->|operator namespace| ALLOW[Allow]
    NS -->|not operator namespace| MODE{install mode}
    MODE -->|OwnNamespace| DENY
    MODE -->|AllNamespaces| CM[(Read allowlist ConfigMap)]
    CM -->|namespaces key missing or empty| DENY[Deny]
    CM -->|namespace not listed| DENY
    CM -->|namespace listed| ALLOW
    DENY --> STAMP[Stamp denial, bump oadp_tenant_gate_denied_total, emit event]
    STAMP --> DONE[Return; CR not reconciled]
    ALLOW --> GO[Reconcile]
```

*The gate as a decision tree: the operator namespace always allows;
everything else needs AllNamespaces install mode and a listed entry in the
ConfigMap — otherwise the CR is stamped and skipped.*


### 4.2 Tenant boundary layer

One gate, one contract, consumed by all three controllers. The gate — not the
controllers — owns parsing the allowlist, the implicit operator namespace,
the default ConfigMap create/recreate, gate metrics
(`oadp_tenant_gate_denied_total{controller=...}`), and the denial-status
stamps (`Reconciled=False` for DPA, `Status.Phase=Denied` for DPT,
`BucketReady=False` for CloudStorage — all reason `NamespaceNotAllowed`).
Any code path that reads tenant CRs passes through the gate before acting;
watch/predicate paths only enqueue and their reconciles re-evaluate the gate.

Controllers depend on the boundary's interface, not on the ConfigMap
implementation, so the source can change (ConfigMap → a future policy CRD)
without touching them. The boundary layer is not responsible for operand
RBAC, singleton semantics, or admission policy authoring — only for runtime
enforcement.

## 5. Operands and cache

### 5.1 Operands: one singleton, two operator-namespace-only

Not all operands behave identically:

- **Non-Admin Controller and VM File Restore are operator-namespace-only.**
  NAC watches NonAdminBackups cluster-wide and routes them to the Velero in
  its own namespace — any tenant that claimed it could read every non-admin
  backup and set the enforcement specs. A tenant DPA that enables either is
  not rejected; the operand is skipped with `OperandNotAllowed` and the rest
  of the DPA reconciles normally. Tenants never get NAC/VMFR identities or
  bindings.
- **kubevirt-datamover is first-come-first-served across the allowlist.**
  It creates data-migration objects only for its own DPA; the loser gets the
  operand rejected with `SingletonAlreadyOwned` (operand condition False),
  and reconciles the rest of its DPA normally. Ownership is re-evaluated on
  the next reconcile; a losing DPA can claim the singleton once the owner is
  gone.

```mermaid
sequenceDiagram
    participant DPA_A
    participant DPA_B
    participant Operator

    DPA_A->>Operator: Enable kubevirt-datamover
    Operator->>Operator: No existing datamover deployment
    Operator->>DPA_A: Reconcile succeeds

    DPA_B->>Operator: Enable kubevirt-datamover
    Operator->>Operator: Datamover already owned by DPA_A namespace
    Operator->>DPA_B: Operand disabled, KubevirtDatamoverReady=False, SingletonAlreadyOwned
    Note over DPA_B: DPA reconciles normally, the datamover operand is not reconciled

    DPA_A->>Operator: Delete DPA
    Note over DPA_B: On next reconcile, may claim kubevirt-datamover
```
- **`spec.unsupportedOverrides` is ignored for tenant DPAs** — those keys
  exist to run arbitrary images as velero/node-agent and are honored only in
  the operator namespace. A tenant DPA that sets them reconciles with release
  images and reports `UnsupportedOverridesIgnored` (reason
  `OperandNotAllowed`) with an event.


### 5.2 Manager cache

The tenant CRDs — DPA, DPT, CloudStorage — are few and small; the cache
watches them cluster-wide. The heavier types (Secrets, ConfigMaps,
Deployments, DaemonSets) watch cluster-wide in 1.7 — new behavior;
OwnNamespace installs keep the operator-namespace-scoped cache they have
today (`DefaultNamespaces: {operatorNamespace: {}}`).

The operator's memory limit is 512Mi; Secrets are the largest component by
a wide margin. The intended end state is per-type `cache.Options.ByObject`
scoping of Secrets (then the other heavy types) to the operator namespace
plus the allowlist. The tenant CRDs stay cluster-wide because the denial
path must see and stamp denied CRs regardless of heavy-type cache scope.

```mermaid
sequenceDiagram
    participant Operator
    participant CM as tenant allowlist ConfigMap
    participant Manager
    participant Cache

    Note over Operator: Option A - startup scope
    Operator->>CM: Read allowlist at startup
    Operator->>Manager: NewManager with DefaultNamespaces
    Manager->>Cache: Cache operator and allowed tenant namespaces
    Operator->>CM: Allowlist changed
    Operator->>Operator: RestartRequired / rollout

    Note over Operator: Option B - rebuild
    Operator->>CM: Watch allowlist
    Operator->>Manager: Stop current manager
    Operator->>Manager: Rebuild with new DefaultNamespaces
    Manager->>Cache: Resync scoped cache
```

Current controller-runtime has no runtime API for changing
`cache.Options.DefaultNamespaces`; the multi-namespace cache is static. Both
options therefore need an explicit cache rebuild path.

Whether and how the heavy types are scoped is an open decision (§8); it is
shared by all three controllers through the one manager cache, and the
choice must serve all three.

## 6. Security model (summary)

An allowlisted namespace is a `openshift-adp`-equivalent trust boundary for
everyone who can create CRs there — including built-in `edit` holders via
OLMv0 role aggregation (CVE-2026-133354). The security model and the explicit
editor/viewer path live in
[tenant-trust-model.md](tenant-trust-model.md). In one line each:

- Tenant CRDs never use the operator's STS/WIF cloud identity; tenants supply
  their own `creationSecret` (only enforced for bucket operations).
- Tenant `unsupportedOverrides` are ignored outside the operator namespace.
- DPT outside the operator namespace may only target PVCs in its own namespace.
- A tenant CloudStorage CR may adopt, tag, or delete only buckets the
  operator created (`oadp_owned` tag written at creation).
- NAC and VMFR are operator-namespace-only.
- Allowlist removal revokes the tenant's workload ClusterRoleBindings.

## 7. Upgrade and migration

Upgrading in place: a 1.6 customer upgrades to the 1.7 dual-mode CSV under
the existing OwnNamespace OperatorGroup, then swaps the OperatorGroup to
global. The failed-transition path is in
[upgrade-failure-analysis.md](../upgrade-failure-analysis.md).

Migrating several existing installs into one operator is
[multi-install-migration.md](multi-install-migration.md). It is a runbook, not
a property of this design, and it is untested until a live migration is run.

## 8. Open questions

- **Cache option decision.** Whether and how the heavy types are scoped to
  the allowlist (Option A: startup-scoped + restart; Option B: manager rebuild
  on allowlist change) is open and requires a memory/watch-count measurement.
- **Admission-time rejection.** Designed but deferred; the reconciler gate is
  the only 1.7 enforcement. A validating webhook reusing the same gate is the
  intended next enforcement point.
- **DPT denial has no `Conditions`.** Denied DPTs are stamped in
  `Status.Phase=Denied` + `Status.ErrorMessage` (reason `NamespaceNotAllowed`);
  revisit in a future API revision.
- **Secrets cache scoping target.** The intended end state is per-type
  `ByObject` scoping to operator namespace ∪ allowlist, well under the 512Mi
  limit; not in 1.7 scope, blocked on the cache decision above and a
  large-cluster measurement.

## 9. Accepted positions

- Allowlist removal revokes the workload CRBs; workloads and ServiceAccounts
  remain until the DPA is deleted. (See §4.1.)
- NAC and VMFR are operator-namespace-only; tenants get `OperandNotAllowed`
  on the operand and reconcile everything else normally. (See §5.1.)
- Last-DPA CRB leftover is accepted for now; a future finalizer or cleanup
  pass is required for the last-tenant case.
- FCFS reclaim is not event-driven; a losing DPA may claim the singleton only
  on its next reconcile.
- Denied CRs can exist unreconciled; the API accepts them, the operator
  refuses to reconcile them.
- Multi-install migration is validated nowhere; it is untested until a live
  migration is run.

## References

- [background.md](background.md) — why dual-mode, and the OLM/OLMv1 constraints
- [tenant-trust-model.md](tenant-trust-model.md) — CVE-2026-133354 and the
  tenant trust boundary
- [multi-install-migration.md](multi-install-migration.md) — migration runbook
- [upgrade-failure-analysis.md](../upgrade-failure-analysis.md) — tested upgrade paths
- [install-mode-wiring.md](../install-mode-wiring.md) — OLM wiring detail
- [glossary.md](glossary.md) — terms
