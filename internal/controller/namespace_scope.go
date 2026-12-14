package controller

// isOperatorNamespace reports whether namespace is the namespace the operator
// is installed in.
//
// DataProtectionApplication, DataProtectionTest and CloudStorage objects are
// only trusted in the operator namespace. OLMv0 aggregates these CRDs into the
// built-in admin/edit roles, so namespace admins and editors can create them
// anywhere. The manager cache is already scoped to the operator namespace;
// reconcilers call this as well so they stay safe if the cache scope changes.
// An empty operatorNamespace never matches.
func isOperatorNamespace(namespace, operatorNamespace string) bool {
	return operatorNamespace != "" && namespace == operatorNamespace
}

// snapshotTestNamespaceAllowed reports whether a DataProtectionTest in
// dptNamespace may snapshot a PVC in pvcNamespace.
//
// A DataProtectionTest in the operator namespace is created by a cluster admin
// and may test PVCs in any namespace; that is its intended use. A
// DataProtectionTest anywhere else may only test PVCs in its own namespace, so
// it can never be used to create VolumeSnapshots in namespaces its creator
// cannot access.
func snapshotTestNamespaceAllowed(dptNamespace, pvcNamespace, operatorNamespace string) bool {
	if isOperatorNamespace(dptNamespace, operatorNamespace) {
		return true
	}
	return pvcNamespace == dptNamespace
}
