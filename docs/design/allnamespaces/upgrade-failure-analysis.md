# AllNamespaces-only 1.7 upgrade failure analysis

**Status:** Test report, 2026-11-30; updated 2026-12-04

**Related:** [AllNamespaces install mode and multi-tenant DPA support](archived/allnamespaces-multitenancy-design.md), [OLMv1 transition timeline](archived/olmv1-transition-timeline.md)

## Summary

A direct OLM upgrade from OADP 1.6 to an OADP 1.7 ClusterServiceVersion (CSV) that supports only `AllNamespaces` does **not** work.

OLM fails the 1.7 CSV with:

```text
Phase:   Failed
Reason:  UnsupportedOperatorGroup
Message: OwnNamespace InstallModeType not supported,
         cannot configure to watch own namespace
```

The 1.6 operator remains running, but OLM leaves the Subscription, InstallPlan, and CSV state in a failed transition: the 1.6 CSV is `Replacing`, the 1.7 CSV is `Failed`, and the Subscription reports `ResolutionFailed` / `ConstraintsNotSatisfiable`.

This confirms that an **AllNamespaces-only 1.7 CSV cannot be a straight in-place upgrade from a 1.6 OwnNamespace installation**. OADP 1.7 therefore ships the dual-mode CSV (`OwnNamespace` + `AllNamespaces`). The AllNamespaces-only path is rejected for 1.7. A follow-up dual-mode test confirmed the bridge: 1.6 `OwnNamespace` → 1.7 dual-mode upgrades cleanly, and the subsequent global OperatorGroup swap reaches AllNamespaces without a CSV failure.

## Test setup

- OpenShift Container Platform `5.0.0-ec.6`, three control-plane and three worker nodes.
- A custom file-based catalog providing package `redhat-oadp-operator`:
  - `stable-1.5` → `oadp-operator.v1.5.9` (`OwnNamespace` only)
  - `stable-1.6` → `oadp-operator.v1.6.2` (`OwnNamespace` only)
  - `stable-1.7` → `oadp-operator.v1.7.0` (`AllNamespaces` only, `replaces: oadp-operator.v1.6.2`)
- The 1.5.9 and 1.6.2 bundles were built from the `oadp-1.5` and `oadp-1.6` branches.
- The 1.7.0 operator image was built from the code in PR [#2488](https://github.com/openshift/oadp-operator/pull/2488). The CSV `installModes` were adjusted to simulate an AllNamespaces-only 1.7 CSV:

```yaml
installModes:
- supported: false
  type: OwnNamespace
- supported: false
  type: SingleNamespace
- supported: false
  type: MultiNamespace
- supported: true
  type: AllNamespaces
```

> This is an AllNamespaces-only test artifact, not a released 1.7 build. It exercises the OLM migration behavior, not a supported product artifact.

- No `DataProtectionApplication` or backup/restore was created. The test isolates operator/CSV install and upgrade state.
- The install and channel changes were performed through the OpenShift web console.

## Baseline: 1.5 → 1.6 succeeds

1.5.9 installed in `OwnNamespace`:

```text
Subscription: stable-1.5, AtLatestKnown, installedCSV=oadp-operator.v1.5.9
CSV:          oadp-operator.v1.5.9, Succeeded
OperatorGroup: targetNamespaces: [openshift-adp]
Operator pod: quay.io/konveyor/oadp-operator:oadp-1.5, Running
```

The Subscription channel was changed to `stable-1.6`. OLM created and completed an InstallPlan for 1.6.2:

```text
Subscription: stable-1.6, AtLatestKnown, installedCSV=oadp-operator.v1.6.2
CSV:          oadp-operator.v1.6.2, Succeeded
CSV:          oadp-operator.v1.5.9, Replaced
Operator pod: quay.io/konveyor/oadp-operator:oadp-1.6, Running
```

This is the normal 1.6 baseline and confirms the 1.6 CSV is `OwnNamespace` only.

## 1.7 AllNamespaces-only attempt

The Subscription channel was changed to `stable-1.7`. OLM created and approved an InstallPlan for `oadp-operator.v1.7.0`. The observed state was:

```text
CSV oadp-operator.v1.7.0
  Phase:   Failed
  Reason:  UnsupportedOperatorGroup
  Message: OwnNamespace InstallModeType not supported,
           cannot configure to watch own namespace

CSV oadp-operator.v1.6.2
  Phase:   Replacing
  Message: being replaced by csv: oadp-operator.v1.7.0

Subscription redhat-oadp-operator
  Channel: stable-1.7
  State:   AtLatestKnown
  currentCSV:   oadp-operator.v1.7.0
  installedCSV: oadp-operator.v1.7.0
  Condition: ResolutionFailed=True
    reason:  ConstraintsNotSatisfiable
    message: ... oadp-operator.v1.6.2 exists and is not referenced
             by a subscription ... subscription redhat-oadp-operator
             requires oadp-operator.v1.7.0

InstallPlan install-ff874
  CSV:     oadp-operator.v1.7.0
  Phase:   Installing
  Approved: true

OperatorGroup openshift-adp-vwqq8
  spec.targetNamespaces: [openshift-adp]
  status.namespaces:     [openshift-adp]
```

- No 1.7 operator pod was created.
- The 1.6 controller-manager, CLI server, and VMDP server pods remained running.
- The 1.7 event was:

```text
Warning UnsupportedOperatorGroup
clusterserviceversion/oadp-operator.v1.7.0
OwnNamespace InstallModeType not supported, cannot configure to watch own namespace
```

## Dual-mode 1.7 validation

A second run used the same catalog mechanism but a **dual-mode** 1.7 bundle built from the same PR #2488 operator image, with the CSV's original install modes:

```yaml
installModes:
- supported: true
  type: OwnNamespace
- supported: true
  type: AllNamespaces
```

Starting from a clean 1.6.2 OwnNamespace installation, changing the Subscription channel to `stable-1.7-dual` succeeded under the existing namespaced OperatorGroup:

- CSV `oadp-operator.v1.7.0` → `Succeeded`
- CSV `oadp-operator.v1.6.2` → `Replaced`
- Subscription: `stable-1.7-dual`, `AtLatestKnown`, `installedCSV=oadp-operator.v1.7.0`
- OperatorGroup: still `targetNamespaces: [openshift-adp]`, `status.namespaces: [openshift-adp]`
- Operator pod: running the 1.7 PR image
- No `UnsupportedOperatorGroup`

This validates the "safe superset" claim: adding `AllNamespaces` support to the CSV does not block the OwnNamespace upgrade.

### OperatorGroup swap to AllNamespaces

The namespaced OperatorGroup was then changed to a global OperatorGroup by removing `spec.targetNamespaces`. OLM:

- updated the OperatorGroup to `status.namespaces: [""]`
- rolled the controller-manager deployment to the empty `olm.targetNamespaces` annotation
- briefly reported `ComponentUnhealthy` for the deployment annotation transition
- completed the rollout; CSV `oadp-operator.v1.7.0` returned to `Succeeded`
- started the operator with `WATCH_NAMESPACE=""` and `OPERATOR_NAMESPACE=openshift-adp`

No CSV install-mode failure occurred. The transient `ComponentUnhealthy` condition cleared once the new pod became ready.

### Result

| Path | Result |
|---|---|
| 1.6 OwnNamespace → 1.7 AllNamespaces-only | **Fails** at OLM with `UnsupportedOperatorGroup` |
| 1.6 OwnNamespace → 1.7 dual-mode | **Succeeds** under the existing OwnNamespace OperatorGroup |
| 1.7 dual-mode OwnNamespace → global OperatorGroup | **Succeeds**; operator watches all namespaces |

The dual-mode CSV is therefore the shipped 1.7 path for existing 1.6 customers. The AllNamespaces-only path is not used in 1.7; it remains relevant only if that scope is revisited in a future release.

## Core components at play

| Component | Role in this failure |
|---|---|
| CSV `installModes` | The 1.7.0 CSV declares `AllNamespaces` only and `OwnNamespace: false`. |
| `OperatorGroup` | The existing group targets `[openshift-adp]`, which OLM interprets as `OwnNamespace`. |
| `Subscription` | Changing the channel selects the 1.7.0 CSV; it does **not** change the OperatorGroup or install mode. |
| `InstallPlan` | An approved plan for 1.7.0 exists, but an InstallPlan cannot make an incompatible CSV install-mode match. |
| CSV phase/conditions | 1.7.0 fails with `UnsupportedOperatorGroup`; 1.6.2 is left `Replacing`. |
| OLM resolver | Both 1.6.2 and 1.7.0 provide `Backup.velero.io`; the 1.6.2 CSV is orphaned/not referenced while the Subscription requires 1.7.0, producing `ConstraintsNotSatisfiable`. |
| Operator deployment | The 1.6 deployment remains running; the 1.7 deployment is never created. |

## Why a straight upgrade is impossible

1. **OLM derives the install mode from the OperatorGroup, not from the channel or the Subscription.** A 1.6 `OwnNamespace` installation necessarily has a namespaced OperatorGroup.
2. **The 1.7 AllNamespaces-only CSV rejects that OperatorGroup.** OLM validates the CSV's `installModes` against the group's target namespaces and fails the CSV with `UnsupportedOperatorGroup`.
3. **The mismatch is structural, not transient.** Retrying the same InstallPlan or channel change cannot make an AllNamespaces-only CSV valid for a namespaced OperatorGroup.
4. **The failure is intentionally before deployment.** The 1.7 Deployment is not created, so the 1.6 operator keeps running. That is good for availability, but it leaves OLM in a failed transition.
5. **A secondary resolver conflict follows.** The 1.6.2 CSV is left `Replacing` and no longer referenced by the Subscription, while both CSVs provide the same Velero CRDs. OLM reports `ConstraintsNotSatisfiable`. A migration procedure must clear this state, not just retry the upgrade.

## Impact

- The 1.6 operator remains available; the cluster is not left without an OADP operator.
- The Subscription reports `installedCSV=oadp-operator.v1.7.0` even though the 1.7 CSV is `Failed`. The reported installed CSV is therefore misleading during a failed transition.
- The 1.6 CSV is `Replacing`, the 1.7 CSV is `Failed`, and the 1.7 InstallPlan is `Installing`. This is not a stable state and requires cleanup or migration.
- A user who performs the channel change in the console will see the upgrade fail, but may not understand that the OperatorGroup is the blocker and that the 1.6 CSV is now orphaned.

## Implications for the 1.7 scope

- **AllNamespaces-only 1.7 cannot be a drop-in upgrade from 1.6 OwnNamespace.** OADP 1.7 therefore ships the dual-mode CSV.
- **Dual-mode 1.7 (`OwnNamespace` + `AllNamespaces`) is the bridge.** The 1.6 → 1.7 upgrade can complete under the existing OwnNamespace OperatorGroup, then the OperatorGroup can be swapped to global (`spec: {}`) for AllNamespaces. This is the “safe superset” behavior described in the design.
- **The migration runbook must cover the OLM state, not only the OperatorGroup.** It needs to address:
  1. How to move from a namespaced OperatorGroup to a global one.
  2. What happens to the failed 1.7 CSV and InstallPlan; whether they recover or must be recreated.
  3. How to clear the orphaned 1.6.2 CSV / resolver conflict.
  4. How to roll back to the 1.6 CSV if migration fails.
  5. Whether the supported path is an OperatorGroup swap, a Subscription/CSV recreation, or an uninstall/reinstall.

## Open questions / next experiments

These apply to the rejected AllNamespaces-only path unless noted otherwise.

- Does swapping the OperatorGroup to `spec: {}` allow the failed 1.7 CSV/InstallPlan to recover, or must the CSV and InstallPlan be recreated?
- Does deleting the orphaned 1.6.2 CSV clear `ConstraintsNotSatisfiable`? What is the availability impact while no CSV is installed?
- Does a fresh 1.7 AllNamespaces install with a global OperatorGroup from the start work? (Expected: yes.)
- Does the dual-mode 1.7 CSV upgrade 1.6 → 1.7 under OwnNamespace and then survive the OperatorGroup swap? **Verified: yes** (see Dual-mode 1.7 validation above).

## Reproduction state to inspect

```bash
oc get sub,csv,installplan,og -n openshift-adp
oc get csv oadp-operator.v1.7.0 -n openshift-adp \
  -o jsonpath='{.status.phase}{" "}{.status.reason}{" "}{.status.message}{"\n"}'
oc get sub redhat-oadp-operator -n openshift-adp \
  -o jsonpath='{.status.conditions[?(@.type=="ResolutionFailed")].message}{"\n"}'
oc get og -n openshift-adp -o yaml
```

The key evidence is the combination of:

- `CSV 1.7.0: UnsupportedOperatorGroup`
- `OperatorGroup.targetNamespaces: [openshift-adp]`
- `Subscription: ResolutionFailed / ConstraintsNotSatisfiable`
- `CSV 1.6.2: Replacing`
- No 1.7 operator pods, with the 1.6 operator still running.
