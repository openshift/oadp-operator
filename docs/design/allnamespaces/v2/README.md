# AllNamespaces install mode — v2 design draft

This directory contains a from-scratch slim design document for the 1.7
AllNamespaces work. The existing [allnamespaces-multitenancy-design.md](../allnamespaces-multitenancy-design.md)
is preserved verbatim for review-thread continuity; **this** is the design
readers should read.

> **Not yet merged.** This draft lives on the same branch as the review it
> responds to. The existing document remains the reference of record until
> this one is promoted.

## Start here

| If you want to read… | Go to |
|---|---|
| The design | [allnamespaces-design.md](allnamespaces-design.md) |
| Why dual-mode is required and what OLM/OLMv1 constrain | [background.md](background.md) |
| The tenant trust model and CVE-2026-133354 | [tenant-trust-model.md](tenant-trust-model.md) |
| How to migrate several OADP installs into one operator | [multi-install-migration.md](multi-install-migration.md) |
| Vocabulary | [glossary.md](glossary.md) |
| The user guide for the tenant allowlist | `docs/config/tenant_namespace_allowlist.md` (implementation branch) |
| OLM wiring details | [install-mode-wiring.md](../install-mode-wiring.md) |
| Upgrade failure analysis | [upgrade-failure-analysis.md](../upgrade-failure-analysis.md) |

## What this draft changes relative to the existing document

- Design statements are invariants, not status reports — no validation dates,
  no "not yet implemented" disclaimers; open items live in §6 of the design.
- CVE-2026-133354 (role aggregation) is factored into
  [tenant-trust-model.md](tenant-trust-model.md); the design carries only the
  normative rules that fall out of it.
- The multi-install migration is a runbook in
  [multi-install-migration.md](multi-install-migration.md), not part of the
  design's spine.
- The glossary is [glossary.md](glossary.md), not an appendix welded to the
  design.
- Security content is grouped in one place and the CVE-2026-133354 analysis is
  self-contained.
