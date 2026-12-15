# OLMv1 Transition Timeline

_Status: Draft — 2026-12-04_

This document is a public-safe timeline of the OLMv1 transition and OADP's position in it.
It focuses on release milestones and deliberately does not cover customer migration mechanics; those are a separate TBD study.
See [AllNamespaces install mode and multi-tenant DPA support](allnamespaces-multitenancy-design.md) for the 1.7 design.

## Scope and assumptions

- OADP 1.6 is already released and is the fixed baseline: OLMv0, OwnNamespace only.
- OADP 1.7 ships the dual-mode CSV: OwnNamespace + AllNamespaces. Customers upgrade from 1.6 under OwnNamespace and then switch to AllNamespaces on 1.7.
- OADP 1.7 does not ship an AllNamespaces-only CSV. That path would prevent a seamless upgrade from 1.6.
- OADP is planned to switch to OLMv1 in the OpenShift 5.2 release.
- OLMv0 deprecation timing and the OLMv1 default date need a primary source; the 5.2 entry is a planning assumption, not a confirmed claim.
- The timeline is release-gated, not calendar-dated; exact dates are subject to change.

## Platform milestones

```mermaid
flowchart LR
    A["OCP 4.18<br/><b>OLMv1 core APIs GA</b><br/>ClusterExtension install / update / uninstall"]
    B["OCP 4.21<br/><b>Webhooks</b>"]
    C["OCP 5.0<br/><b>Cluster-admin scope</b><br/>ServiceAccount deprecated"]
    D["OCP 5.1<br/><b>OLMv1 Tech Preview removal</b><br/>Single/OwnNamespace integration removed"]
    E["OCP 5.2<br/><b>OLMv1 default (planned)</b><br/>OLMv0 deprecation needs confirmation"]
    A --> B --> C --> D --> E
    classDef gate fill:#e8f0fe,stroke:#4285f4,stroke-width:2px,color:#1a1a1a
    class A,B,C,D,E gate
```

OLMv1 core APIs are GA from 4.18; OLMv1 is described as GA in OCP 4.19 documentation.
The 5.1 release removes the OLMv1 Tech Preview Single/OwnNamespace integration; OLMv0 still supports install modes.
The 5.2 row is a planning assumption for OLMv1 becoming the default and OLMv0 being deprecated; verify it against the target release.

## OADP release lane

```mermaid
flowchart LR
    A["OADP 1.6<br/><b>Released</b><br/>OLMv0<br/>OwnNamespace only"]
    B["OADP 1.7<br/><b>Dual-mode</b><br/>OLMv0<br/>OwnNamespace + AllNamespaces"]
    C["OCP 5.2 release<br/><b>OLMv1</b><br/>AllNamespaces topology"]
    A -->|"upgrade under OwnNamespace"| B
    B -->|"switch to AllNamespaces on 1.7"| C
    classDef released fill:#d4edda,stroke:#28a745,color:#1a1a1a
    classDef primary fill:#fff3cd,stroke:#b8860b,color:#1a1a1a
    classDef future fill:#e8f0fe,stroke:#4285f4,color:#1a1a1a
    class A released
    class B primary
    class C future
```

Lanes are ordered by release, not to scale.
1.6 is the released baseline; 1.7 is the dual-mode OLMv0 release; the planned 5.2 release moves OADP to OLMv1.
Customers upgrade from 1.6 under OwnNamespace, switch to AllNamespaces on 1.7, and then move to OLMv1 when that transition is decided.

## Milestone table

Current OADP baseline: 1.6, OLMv0, OwnNamespace only.

| Release | OLM platform change | OADP position |
|---|---|---|
| 4.18 | OLMv1 core APIs GA: `ClusterExtension` install, update, uninstall | — |
| 4.21 | Webhooks | — |
| 5.0 | Cluster-admin scope; `spec.serviceAccount` deprecated | No OADP release change; 1.6 remains the baseline |
| 5.1 | OLMv1 Tech Preview Single/OwnNamespace integration removed | 1.7 target (OLMv0). Dual-mode: OwnNamespace + AllNamespaces. |
| 5.2 | OLMv1 default (planned); OLMv0 deprecation needs confirmation | OADP switches to OLMv1 |

## What this timeline does not decide

- How customers move from 1.7 OwnNamespace to AllNamespaces: OperatorGroup switch or reinstall.
- The exact OLMv1 default and OLMv0 deprecation dates.
- Exact release dates.

## Notes

- OLMv1 has no user-selectable install mode: every `ClusterExtension` is cluster-scoped at the default.
- "AllNamespaces" is OLMv0 vocabulary for the topology OLMv1 imposes by default.
- The CSV still matters under OLMv1: `installModes` are validated, and
  `permissions`/`clusterPermissions` are rendered into RBAC for the workload
  ServiceAccount. CSV-declared ServiceAccounts are created in the install
  namespace.
- OLMv1 sets `olm.targetNamespaces` on the Deployment; AllNamespaces resolves
  to `""`, not unset.
- The 1.7 migration study owns the customer-facing upgrade and install-mode switch details.
- See [Install-Mode Wiring](../install-mode-wiring.md) for the OwnNamespace, AllNamespaces, and OLMv1 component diagrams.

## References

- [AllNamespaces install mode and multi-tenant DPA support](allnamespaces-multitenancy-design.md)
- [Announcing OLM v1](https://www.redhat.com/en/blog/announcing-olm-v1-next-generation-operator-lifecycle-management)
- [OLMv1 design decisions](https://operator-framework.github.io/operator-controller/project/olmv1_design_decisions/)
- [OLMv1 limitations](https://operator-framework.github.io/operator-controller/project/olmv1_limitations/)
- [OLM OperatorGroup design](https://github.com/operator-framework/operator-lifecycle-manager/blob/master/doc/design/operatorgroups.md)
- [OLM OperatorGroup documentation](https://olm.operatorframework.io/docs/concepts/crds/operatorgroup)
