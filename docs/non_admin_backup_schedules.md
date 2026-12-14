# Non-Admin Backup Schedules

## Brief Description

`NonAdminSchedule` lets a non-admin (tenant) user schedule recurring backups of their own namespace without a cluster administrator creating a Velero `Schedule` for them.

The tenant creates a `NonAdminSchedule` in their own namespace. The Non Admin Controller (NAC) validates it and creates a backing Velero `Schedule` in the OADP namespace. Velero runs the schedule, and each generated backup is surfaced back to the tenant as a `NonAdminBackup` in their namespace, so the existing non-admin backup and restore flows apply to scheduled runs too.

## Prerequisites

* The non-admin feature is enabled in the DPA (`spec.nonAdmin.enable: true`).
* The `nonadminschedules` CRD is installed (ships with the operator).
* A namespace the tenant owns, and optionally a `NonAdminBackupStorageLocation` (NABSL) in that namespace if the tenant backs up to its own storage.

## Additional Documentation

* Design: [docs/design/nonadmin-schedule_design.md](design/nonadmin-schedule_design.md)
* Admin backup schedules: [docs/backup_schedules.md](backup_schedules.md)
* Upstream Velero Schedule: https://velero.io/docs/main/api-types/schedule/

## Example NonAdminSchedule CR

Create this in the tenant namespace:

```yaml
apiVersion: oadp.openshift.io/v1alpha1
kind: NonAdminSchedule
metadata:
  name: nightly
  namespace: tenant-a
spec:
  schedule: "0 2 * * *"          # standard cron, daily at 02:00
  paused: false
  template:
    backupSpec:
      ttl: 720h0m0s              # retain each run for 30 days
      storageLocation: tenant-bsl   # a NonAdminBackupStorageLocation in this namespace; omit to use the default BSL
      defaultVolumesToFsBackup: true
```

### Spec fields

* `schedule`: a standard Velero cron expression that defines when backups run.
* `paused`: set to `true` to stop future runs, `false` to resume.
* `skipImmediately`: set to `true` to tell Velero to skip a backup that is due immediately (a catch-up run) when the schedule is new or resumed. This follows Velero's `Schedule` skipImmediately semantics; it does not skip an arbitrary future scheduled run. It is an edge trigger, and NAC resets it after submitting the request to the backing Velero `Schedule`.
* `template.backupSpec`: the Velero `BackupSpec` used for every run. The same restrictions as `NonAdminBackup` apply:
  * `includedNamespaces` is forced to your own namespace. You cannot schedule a backup of another tenant's namespace.
  * `storageLocation` must name a `NonAdminBackupStorageLocation` in your own namespace. Omit it to use the cluster default backup storage location.
  * Cluster-scoped resource escalation is not allowed.

## How scheduled runs appear

Each time the schedule fires, Velero creates a backup and NAC creates a matching `NonAdminBackup` in your namespace:

```
oc get nonadminbackup -n tenant-a
```

The `NonAdminSchedule` status reports the backing schedule state, the next calculated run, the latest run, and the five most recent runs:

```
oc get nonadminschedule nightly -n tenant-a -o yaml
```

## Pausing, resuming, and skipping

* Pause or resume future runs by setting `spec.paused`.
* Skip the immediately-due run by setting `spec.skipImmediately: true`.

## Restoring from a scheduled run

A scheduled run is an ordinary `NonAdminBackup`, so restore it with a `NonAdminRestore` that references the run's `NonAdminBackup` name:

```yaml
apiVersion: oadp.openshift.io/v1alpha1
kind: NonAdminRestore
metadata:
  name: restore-nightly
  namespace: tenant-a
spec:
  restoreSpec:
    backupName: <nonadminbackup-name-of-the-run>
```

## Retention and deletion

* Velero retains each run for its `ttl`. When a run expires and Velero removes its backup, the matching `NonAdminBackup` is cleaned up automatically.
* Deleting the `NonAdminSchedule` stops future runs (the backing Velero `Schedule` is removed) but keeps already-created backups and their `NonAdminBackup` objects until their `ttl` expires.
* To delete a specific run's data, set `spec.deleteBackup: true` on its `NonAdminBackup`. That creates a Velero `DeleteBackupRequest` and removes the backup data from object storage. Deleting only the `NonAdminBackup` object removes the record but not necessarily the stored data.

## Tenant isolation

* You can only schedule backups of your own namespace.
* You can only use a `NonAdminBackupStorageLocation` in your own namespace. A reference to another tenant's NABSL is rejected.
* Backups are stored under your NABSL's bucket and prefix, so other tenants cannot read them.
