# Migrating multiple OADP installs to a single AllNamespaces operator

Runbook for the common starting position: several OADP installations on one
cluster, each backing a different tenant. This is a migration guide, not a
design property — the design in [allnamespaces-design.md](allnamespaces-design.md)
depends only on the end state, not on how you get there.

> **Untested.** This flow has not been exercised on a live cluster. Treat
> every step as unverified until it is. It is not exerciseable from the e2e
> suite with a single operator install; it requires a release-time rehearsal
> like the upgrade-failure analysis.

## Preconditions

- Every installation is upgraded to the same 1.7 dual-mode CSV. Upgrading
  only the surviving install and removing the others *first* loses their
  DPAs' coverage for the duration; do not do that.
- The surviving installation's OperatorGroup is still namespaced (that is
  what lets OLM coexist with the others until step 4).
- Velero and its workloads keep running in every install throughout; nothing
  here stops backups.
- Any namespace that will become a tenant namespace is not currently being
  reconciled by a second OADP install.

## The path

```mermaid
flowchart LR
    A[1. Upgrade every install to 1.7 dual-mode] --> B[2. Remove extra installs, keep their DPAs and Velero]
    B --> C[3. Add each namespace to the allowlist]
    C --> D[4. Swap remaining OperatorGroup to global]
    D --> E[5. Tenants reconcile under the surviving operator]
```

1. **Upgrade every install to 1.7 (dual-mode)** under its existing
   OperatorGroup. This is the same procedure as the single-install upgrade;
   repeat it N times. Each install's operator comes up healthy before
   anything else changes.

2. **Remove the extra operator installs while keeping their DPAs and Velero.**
   Delete the Subscription (or CSV) for each extra install. OLM removes the
   operator Deployment, the CSV-declared ServiceAccounts in the install
   namespace, and CSV-owned RBAC. It does **not** touch:

   - the tenant `velero` ServiceAccount (owner-ref'd to the DPA),
   - the `oadp-velero-<ns>` ClusterRoleBinding (cluster-scoped, no ownerRef),
   - the Velero Deployment, NodeAgent DaemonSet, NetworkPolicies, BackupStorageLocations,
     SnapshotLocations, BackupRepository configmaps, or the DPA itself.

   Velero keeps backing up through the gap. Deleting the old install's own
   allowlist ConfigMap is not required; it is harmless and can stay.

3. **Add each surviving tenant namespace to the allowlist.** The surviving
   operator may not see them yet; the ConfigMap watch re-enqueues their DPAs
   once the namespaces appear, or wait for the next resync. Each DPA that was
   denied (`NamespaceNotAllowed`) reconciles on first seeing its namespace
   allowlisted.

4. **Swap the surviving OperatorGroup to global** (`spec: {}`). OLM re-deploys
   the operator with `WATCH_NAMESPACE=""`. Nothing restarts data plane
   components; only the operator pod restarts.

5. **Verify** each tenant DPA reports `Reconciled=Complete`, its Velero
   Deployment is 1/1, its BSL shows Available, and its NAC/VMFR flags (if
   any) are in the `OperandNotAllowed` state — NAC/VMFR cannot run in tenant
   namespaces on the surviving operator; they must live in its operator
   namespace.

## Open points

- Between steps 2 and 3 the orphaned workloads are **unmanaged**: they run,
  but no operator reconciles them, recreates missing CRBs, or responds to
  config drift. Expect hours of unmanaged-but-running state, not minutes.
- Only the surviving operator namespace may host NAC/VMFR. Any tenant DPA
  that had them enabled keeps the operand rejected (`OperandNotAllowed`).
  Moving NAC/VMFR enablement into the surviving operator-namespace DPA is a
  deliberate migration, not an automatic one.
- CRBs of the removed installs (`oadp-velero-<removed-ns>`) survive until the
  stale-binding cleanup observes them; the cleanup runs on the surviving
  operator's reconcile of any allowlisted DPA.
- Secrets (cloud credentials, CA bundles) in the removed installs' namespaces
  persist; they are not owned by the install.
- If an install is deleted *before* upgrading to 1.7 dual-mode, the upgrade
  path in step 1 collapses — the remaining install upgrades fine, but the
  deleted install's tenants have no backups from that point on. Do not skip
  step 1.

## Verification checklist

- [ ] Every install on 1.7 dual-mode, all CSVs `Succeeded`
- [ ] Extra installs removed; their velero pods still `Running`
- [ ] Tenant namespaces on the allowlist; DPAs `Reconciled=Complete`
- [ ] Velero `1/1` in each tenant namespace; BSL `Available`
- [ ] NAC/VMFR tenant flags either moved to the operator namespace or
      accepted as `OperandNotAllowed`
- [ ] Stale CRBs from removed installs observed and deleted by cleanup

Once the last extra install is gone and the checklist above is green, what
remains is the steady state the install now runs in — the invariants enforced
at every reconcile.
[Next: allnamespaces-design.md](allnamespaces-design.md)
