# Enabling `AllNamespaces` and multi-tenancy for OADP Operator

**Status:** Draft for OADP 1.7 (v2, supersedes [allnamespaces-multitenancy-design.md](../allnamespaces-multitenancy-design.md) when promoted)

## 1. Summary

OADP today (1.6) ships `OwnNamespace`: the operator restricts its cache and reconciliation to its install namespace (`openshift-adp` by default).
A customer running multiple tenants installs the operator multiple times.

1.7 keeps `OwnNamespace` and adds `AllNamespaces`, so one operator can reconcile DPAs, DPTs, and CloudStorages across many namespaces.
Reconciliation is gated by a cluster-admin-controlled allowlist; custom resources in namespaces outside the allowlist are stamped `NamespaceNotAllowed` and not reconciled.

The design is laid out in five parts:

1. **Install Mode** — who decides the mode, and how the operator knows what it is (§3)
2. **Identity and RBAC Model** — what the operator creates and binds per tenant (§4)
3. **Tenant allowlist and gating** — the one control point for reconciliation (§5)
4. **Operands** — what the operator may run in tenant namespaces (§6)
5. **Performance (Caching)** — how much of the cluster the cache may hold (§7)

## 2. Goals and Non-goals

### Goals

1. Enable `AllNamespaces` install mode alongside the existing `OwnNamespace` install mode — without regressing OwnNamespace behavior.
2. Manage per-tenant RBAC for tenant namespaces; OLM creates RBAC only for the install namespace.
3. Gate tenant-namespace reconciliation behind an admin-controlled allowlist (default-deny).
4. Scope operands to operator-namespace-only or singletons where sharing is not safe.
5. Address the manager's memory footprint on multi-tenant clusters.
6. A tenant trust model [tenant-trust-model.md](tenant-trust-model.md).

### Non-Goals

1. Migration to `AllNamespaces` (see the migration runbook).
2. Migration to OLMv1.
3. Admission-time rejection in 1.7.
4. Scoping the tenant CRDs into a namespace-scoped cache — they stay cluster-wide so the denial path works.
5. Any behavior change to OwnNamespace installs.

## 3. Install Mode

Both install modes ship in 1.7.
The OperatorGroup picks between them at install time, and the choice is fixed for the pod's lifetime.
This section covers who decides, and what the operator does in each mode.

### 3.1 The decision

The CSV declares both modes `supported: true`.
The OperatorGroup decides which one you get: `targetNamespaces` present ⇒ `OwnNamespace`, absent ⇒ `AllNamespaces`.
OLM stamps the choice on the pod as the `olm.targetNamespaces` annotation.
Two env vars deliver it to the operator:

- `WATCH_NAMESPACE` — wired to that annotation. A namespace ⇒ `OwnNamespace`; `""` (annotation absent) ⇒ `AllNamespaces`; unset ⇒ the operator refuses to start.
- `OPERATOR_NAMESPACE` — wired to the pod's own namespace. Always set; in `AllNamespaces` it is mandatory, and missing/empty ⇒ the operator refuses to start.

Failure contract, on purpose: the operator never guesses its own namespace.
`AllNamespaces` + missing `OPERATOR_NAMESPACE` ⇒ refuses to start.
`OwnNamespace` + unset `WATCH_NAMESPACE` ⇒ refuses to start.

### 3.2 OwnNamespace

OLM installs the operator into a namespace and scopes everything to it.
The pod starts with `WATCH_NAMESPACE=<ns>`.
The operator builds a **namespace-scoped cache** and reconciles `DataProtectionApplication`, `DataProtectionTest`, and `CloudStorage` custom resources in that namespace only.
Foreign custom resources are invisible — not denied, not cached, not stamped.
OLM-created identities are sufficient, so the operator is self-sufficient in this mode.
This is the 1.6 behavior; existing installs upgrade into it unchanged.

### 3.3 AllNamespaces

OLM installs the operator globally.
The pod starts with `WATCH_NAMESPACE=""` and `OPERATOR_NAMESPACE` set to its own namespace.
The operator builds a **split cache** (§7) that sees every tenant custom resource in the cluster.
It reconciles only namespaces on the tenant allowlist — others are stamped `NamespaceNotAllowed` and skipped (§5).
Because OLM creates nothing for tenants, the operator builds each tenant's workload identity itself (§4), and tenant operand behavior is constrained (§6).

### 3.4 What stays the same

Images, CRDs, operand versions, webhooks, and install-namespace RBAC are identical in both modes.
Only the scope of visibility and the scope of action differ.
Upgrading an existing 1.6 install to `AllNamespaces` is an upgrade of the CSV followed by swapping the OperatorGroup to global (see [upgrade-failure-analysis.md](../upgrade-failure-analysis.md)).

### 3.5 Wiring

Annotation origin, OLM rendering, upgrade behavior, full env-var mechanics → [install-mode-wiring.md](../install-mode-wiring.md).

## 4. Identity and RBAC Model

OLM creates identities for exactly one namespace — the install namespace.
Tenant namespaces get nothing.
So the operator builds the tenant identity layer itself, per DPA.

### 4.1 What OLM provides — and where it stops

| Object | Created by OLM | Reaches a tenant namespace? |
|---|---|---|
| ServiceAccounts (operator, velero, NAC, VMFR) | yes, install ns only | no |
| `permissions` → namespaced Roles/RoleBindings | install ns only | no |
| `clusterPermissions` → ClusterRoles/CRBs | cluster-wide, tied to install-ns SAs | no |
| Same `permissions` lifted to ClusterRole/CRB in `AllNamespaces` mode | cluster-wide, still tied to install ns | no |

OLM creates nothing for tenant namespaces.
All tenant identities are operator-created.

### 4.2 The identity layer, per DPA

| Object | Created by | Owners | Lifetime |
|---|---|---|---|
| `velero` ServiceAccount (tenant ns) | Operator | DPA (`ownerRef`) | DPA deletion |
| `oadp-velero-<ns>` ClusterRoleBinding | Operator | none (cluster-scoped) | DPA deletion, allowlist revocation, or stale-binding cleanup |
| `oadp-velero` ClusterRole | Operator | none (shared) | never deleted; shared by all DPAs |
| Velero Deployment / NodeAgent DaemonSet | Operator | DPA | operand disable or DPA deletion |

Kubevirt-datamover runs as `velero`; no separate identity.
NAC and VMFR get none, ever — operator-namespace-only, identities OLM-owned.

### 4.3 One stable ClusterRole, and the operator can't widen it

The operator owns exactly one ClusterRole, `oadp-velero`, mirroring the CSV `clusterPermissions` for the `velero` ServiceAccount (including `securitycontextconstraints use privileged`).
A contract test keeps the Go rules and the CSV in sync; drift means wrong tenant permissions.

The operator's own RBAC on `clusterroles` is scoped to `bind` / `patch` / `update` with `resourceNames: [oadp-velero]`; `escalate` stays unscoped only because the create path carries no object name.

### 4.4 Revocation is eviction, not pause

Removing a namespace from the allowlist deletes its workload CRBs (`oadp-velero-<ns>` and legacy NAC/VMFR bindings) whenever the operator observes them.
Velero and NodeAgent keep running but lose cluster access until the namespace is re-allowlisted.
ServiceAccounts and the shared `oadp-velero` ClusterRole are not deleted.

### 4.5 Why tenants can't widen what they get

Tenant DPAs reconcile with release images.
`spec.unsupportedOverrides` is ignored outside the operator namespace (`UnsupportedOverridesIgnored`, `OperandNotAllowed`).
A tenant can never run its own velero image with cluster-admin RBAC.

Identity layer, done.
But identity existing isn't permission to act — §5 decides who may use it.

## 5. Tenant allowlist and gating

Tenant namespaces need permission to make the operator act.
So reconciliation is gated by a namespace allowlist that the cluster admin controls.

### 5.1 The allowlist

The allowlist lives in a ConfigMap called `oadp-tenant-namespace-allowlist` in the operator namespace.
Its key is `namespaces`, and the value is a comma- or newline-separated list of namespace names.
Only the cluster admin may edit it.
If the ConfigMap is missing or empty, the operator treats it as "no tenants" — a fresh `AllNamespaces` install therefore reconciles only the operator namespace until an admin adds one.
If the ConfigMap is deleted, the operator recreates the empty default, so there is always a file for the admin to edit.
In `OwnNamespace` mode the ConfigMap isn't used at all; the mode itself scopes reconciliation.

The allowlist is checked at the top of every reconcile, before validation and before any network call.
A custom resource in a namespace that isn't on the list gets the denial stamp written to its status and the reconciler returns without doing anything else.

| CRD | Denial surface | Reason |
|---|---|---|
| `DataProtectionApplication` | `Reconciled=False` | `NamespaceNotAllowed` |
| `DataProtectionTest` | `Status.Phase=Denied` + `Status.ErrorMessage` | `NamespaceNotAllowed` |
| `CloudStorage` | `BucketReady=False` | `NamespaceNotAllowed` |

A denied custom resource stays in the cluster untouched.
When the namespace is added to the allowlist, the next reconcile works on it — no changes needed.
All three controllers watch the ConfigMap so edits take effect on the next reconcile, not on pod restart.
Every deny also bumps `oadp_tenant_gate_denied_total{controller=...}` and emits an event.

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

*One gate, three controllers — the same allowlist decision, the same denial, the same reason string.*

### 5.2 The gate is one component, not three

All three controllers call the same gate rather than carrying their own copies of the check, so the decision can't drift between them.
The gate owns the mechanics: parsing the ConfigMap, adding the operator namespace implicitly, creating or recreating the default empty ConfigMap, emitting the gate metric, and stamping the denial onto the right surface for each CRD.

Controllers depend on the gate's interface, not on the ConfigMap itself, so the policy source could change later without touching them.
The gate doesn't do operand RBAC, singleton semantics, or admission authoring — it's just the point where the allowlist decision is enforced at runtime.

The gate says yes.
§6 covers what runs then.

## 6. Operands

The gate says yes — but a tenant enabling an operand doesn't automatically get it.
Every operand has a behavior model, and most of them don't cross the boundary at all.

### 6.1 Singleton vs operator-namespace-only

NAC watches `NonAdminBackup`s cluster-wide and routes them to the velero in its own namespace.
Hand it to a tenant and that tenant can read every non-admin backup on the cluster, including the enforcement specs.
So NAC and VMFR are operator-namespace-only.
A tenant DPA that enables them isn't rejected — the operand is skipped (`OperandNotAllowed`) and the rest of the DPA reconciles normally.
Tenants never get NAC/VMFR identities or bindings.

Kubevirt-datamover is the considered exception.
It creates objects only for its own DPA, so sharing one instance across tenants via first-come-first-served is safe.
The first allowlisted DPA to enable it wins; losers get `SingletonAlreadyOwned` on the operand and reconcile everything else normally.
Ownership is re-evaluated on every reconcile, so a loser can claim once the owner is gone.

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

### 6.2 Operand behavior matrix

| Operand | In a tenant namespace | Identity |
|---|---|---|
| Velero | deploys per DPA | `velero` ServiceAccount + `oadp-velero-<ns>` CRB |
| NodeAgent | deploys per DPA | same ServiceAccount |
| Kubevirt-datamover | singleton FCFS; losers get `SingletonAlreadyOwned` and reconcile the rest normally | `velero` SA |
| Non-Admin Controller | operator-namespace-only; operand skipped in tenants | none (OLM-owned) |
| VM File Restore | operator-namespace-only; same handling | none (OLM-owned) |
| CLI server / VMDP assets | operator-namespace-only | OLM-owned |

### 6.3 Tenant object rules

Three tenant-side rules sit alongside the operand model:

- A tenant DPA's `spec.unsupportedOverrides` — keys that exist to run arbitrary images as velero or node-agent — are ignored outside the operator namespace. The DPA reconciles with release images and reports `UnsupportedOverridesIgnored` (`OperandNotAllowed`).
- A DPT outside the operator namespace may only target PVCs in its own namespace.
- A tenant CloudStorage custom resource may adopt, tag, or delete only buckets the operator created (`oadp_owned` written at creation); anything else is refused.

What §6 covers is eligibility at a moment in time.
The cost of all this watching — the cache — is §7.

## 7. Performance (Caching)

The operator's memory limit is 512Mi.
Every install gets close to that ceiling when the cache watches too much.
Multi-tenant installs carry more of the two heaviest types: Secrets and ConfigMaps.

### 7.1 Decided approach — static tenant-namespace split

Tenant namespaces are never cached.
The cache covers the operator namespace and the tenant CRDs.
Everything else in tenant namespaces is read directly.

| Type | Scope |
|---|---|
| `DataProtectionApplication` · `DataProtectionTest` · `CloudStorage` | cluster-wide (denial path, §5) |
| Cluster-scoped objects | cluster-wide |
| Operator-namespace objects | namespace-scoped — cache, watches, behavior unchanged |
| Tenant-namespace objects | direct reads |
| ServiceAccounts · StorageClass · Infrastructure | never cached |

### 7.2 What changes

The operator splits its cache reads across two clients based on namespace.
Operator-namespace objects and tenant CRDs go through the cached client.
Everything in a tenant namespace goes direct to the API server.
Writes always go direct, unchanged.

Tenant namespaces no longer have a cache, so the Secret informer that fires when a creationSecret appears never sees it.
Instead, when the secret is missing the reconciler reports not-ready and requeues after 30 seconds.
`getProviderSecret` already does a direct `Get`, so no read-path code changes.
The operator namespace keeps its cache and its watch unchanged, and the 30-second requeue applies there too so there's one code path to reason about.

The `Owns()` calls need no changes — velero and NodeAgent readiness already works on a 30-second poll, not on informer events.

RBAC stays as it is; the operator already has `get`/`list`/`watch`/`update` in tenant namespaces.

Tenant namespaces never enter the cache, so no informer covers them.
Readiness everywhere is poll-based; the 30-second requeue is the poll.
Direct reads in tenant namespaces are the missing half of this design.
What was measured here is the informer cache; the split client is the remaining implementation.

### 7.3 What we measured
On a cluster carrying 10,000 synthetic Secrets and 10,000 synthetic ConfigMaps (~141MB of JSON), under the §7 cache shape:

| State | heap_alloc | `top pod` | cgroup |
|---|---|---|---|
| baseline (no load) | 16–23MB | 36Mi | ~41MB |
| 10k/10k, empty allowlist | 16–25MB | 39Mi | ~42MB |
| 10k/10k, 10 tenants allowlisted | 20–27MB | 39Mi | ~44MB |

Allowlist population costs ~+2MB heap.
Tenant namespaces never enter the informer cache — allowlisting ten of them changes nothing observable.
These measurements are informer-cache footprint at steady state, GC-timed, synthetic load only.
Directional, not a promise.

| Cost | Win |
|---|---|
| One direct read per tenant object per reconcile (30s cadence) | cache stays flat under load: ~20–27MB heap at 10k/10k with 10 tenants allowlisted, vs ~195MB unscoped |
| Tenant readiness converges within ~30s of the secret appearing | no restart when the allowlist changes; deterministic poll |
| API-server load scales with pending-DPA count | tenant CRDs stay cached for the denial path (§5) |

### 7.4 Alternatives considered

| Approach | Result |
|---|---|
| Client-side `DisableFor` on Secrets | Rejected. Client reads bypass the cache, but controllers watch Secrets — the informer exists anyway and still holds every Secret in the cluster. Measured at 10k/10k load: heap allocation unchanged. The read path changed; the memory didn't |
| Startup-scoped `ByObject` (operator namespace ∪ allowlist at pod start) | Rejected on operational grounds. Real memory win at the same load (top pod ~44Mi), but the scope is fixed for the pod's lifetime. Allowlist changes require a pod restart; OLM reverts `restartedAt` annotations on its CSV-owned Deployment, leaving pod deletion as the only reliable mechanism — heavy for an admin editing a ConfigMap |

The tenant-namespace split gets the memory back without either restarting the operator or trusting a watch nobody else relies on.

## 8. Security model

An allowlisted namespace is treated as `openshift-adp`-equivalent.
Anyone in it who can create OADP custom resources (DPA, DPT, CloudStorage) can produce a working velero pod bound to the near-cluster-admin `oadp-velero` ClusterRole.
This includes `edit` holders, because OLMv0 folds the OADP CRDs into the built-in `edit` role (CVE-2026-133354).
See [tenant-trust-model.md](tenant-trust-model.md) for the full argument and the explicit-RBAC escape hatch.

Allowlist semantics:

- Positive-only list. An absent namespace is not allowed.
- Missing or empty allowlist ConfigMap means no tenants are reconciled.
- Adding a namespace not on the list makes the operator act on its custom resources. Removing one revokes the tenant's workload CRB; its velero pod keeps running but loses cluster access.

| Threat | Enforcement |
|---|---|
| Tenant points the operator at an admin-owned bucket and deletes it | Tenant must supply its own `creationSecret`; the operator does not use its own STS/WIF identity for tenant custom resources. `oadp_owned` tag required for adopt, tag, or delete |
| Tenant runs arbitrary image as velero | `spec.unsupportedOverrides` ignored outside the operator namespace; the DPA reconciles with release images and reports `UnsupportedOverridesIgnored` |
| Tenant snapshot-deletes admin-namespace PVCs | DPT targets only its own namespace's PVCs |
| Non-admin backup exfiltration via NAC/VMFR by a tenant | NAC and VMFR run only in the operator namespace; tenants get `OperandNotAllowed` for the operand |
| Stale workload CRB grants access after offboarding | Allowlist removal deletes the tenant's workload CRBs |

If the namespace is not allowlisted, the reconcile evaluates the gate, marks the custom resource `NamespaceNotAllowed` in its status, and returns without doing anything else.
Admission webhook-based rejection could be explored in the future; it is deferred for 1.7 (see §10).

## 9. Upgrade and migration

Migrating to AllNamespaces is two steps:

1. Upgrade the operator to the 1.7 dual-mode CSV under the existing OperatorGroup.
2. Swap the OperatorGroup to global.

The operator pod restarts at step 2.
Velero pods are unaffected.
Failure modes of the transition are in [upgrade-failure-analysis.md](../upgrade-failure-analysis.md).

Multi-install consolidation is a separate concern from this design.
[multi-install-migration.md](multi-install-migration.md) carries the draft procedure.
It is untested.
It needs expansion before it is usable.

## 10. Open questions

1. **Cache scope is decided, implemented, and live-verified; remaining work is validation.** Direction fixed: tenant namespaces never cached; operator namespace cached; tenant CRDs cluster-wide; missing-secret readiness via 30s requeue; split client implemented and exercised end-to-end on a synthetic tenant (velero 1/1, NodeAgent 3/3, `Reconciled=True`, flat memory at 10k/10k). Remaining gates: (i) deny path under split client; (ii) reconcile latency measured at 30s cadence; (iii) populated-allowlist regression run.

2. **Admission-time rejection.** Deferred. The reconciler gate is the only 1.7 enforcement. A validating webhook using the same gate is the intended next step.

3. **DPT denial has no Conditions because the DPT status doesn't have a Conditions field.** The DPT CRD defines `Phase` and `ErrorMessage` but no conditions array; denial is stamped into `Status.Phase=Denied` and `Status.ErrorMessage`, and adding `Conditions` would be an API revision. Revisit when the DPT API next revises.

## 11. Accepted positions

1. **Allowlist removal revokes workload CRBs only.** Existing velero workloads and ServiceAccounts remain until the DPA is deleted. (See §4.4, §5.1.)
2. **NAC and VMFR stay operator-namespace-only.** A tenant DPA that enables either is not rejected; the operand is skipped (`OperandNotAllowed`) and the rest of the DPA reconciles normally. (See §4.5, §6.1.)
3. **Singleton (Kubevirt-datamover) reclaim is not event-driven.** A losing DPA claims the singleton on its next reconcile, not on the winner's deletion.
4. **Multi-install migration is untested.** It is unverified until a live migration is run.

## References

- [background.md](background.md) — why dual-mode; the OLM and OLMv1 constraints behind it
- [tenant-trust-model.md](tenant-trust-model.md) — the tenant trust boundary; CVE-2026-133354 role aggregation
- [multi-install-migration.md](multi-install-migration.md) — draft procedure for consolidating several 1.7 dual-mode installs into one operator
- [upgrade-failure-analysis.md](../upgrade-failure-analysis.md) — why an AllNamespaces-only 1.7 CSV fails the 1.6→1.7 upgrade (`UnsupportedOperatorGroup`)
- [install-mode-wiring.md](../install-mode-wiring.md) — OLM wiring: who creates what, where
