/*
Copyright 2021.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"strings"

	configv1 "github.com/openshift/api/config/v1"
)

// buildTLSProfileArgs serializes a cluster TLSSecurityProfile spec into the
// --tls-min-version / --tls-cipher-suites / --tls-curve-preferences flags that
// OADP-managed operands accept. The values are the profile's own field values so
// the operand can reassemble them into a TLSProfileSpec. Returns nil when the
// profile carries no settings.
func buildTLSProfileArgs(spec configv1.TLSProfileSpec) []string {
	var args []string
	if spec.MinTLSVersion != "" {
		args = append(args, "--tls-min-version="+string(spec.MinTLSVersion))
	}
	if len(spec.Ciphers) > 0 {
		args = append(args, "--tls-cipher-suites="+strings.Join(spec.Ciphers, ","))
	}
	if len(spec.Groups) > 0 {
		groups := make([]string, 0, len(spec.Groups))
		for _, g := range spec.Groups {
			groups = append(groups, string(g))
		}
		args = append(args, "--tls-curve-preferences="+strings.Join(groups, ","))
	}
	return args
}

// tlsProfileArgs serializes the cluster TLS security profile snapshot (resolved
// once at startup) into operand flags. Using the fixed snapshot avoids a
// per-reconcile APIServer GET and cannot transiently strip flags on a read error;
// the operator is restarted by the profile watcher when the cluster profile
// changes. Returns nil when the profile carries no settings.
func (r *DataProtectionApplicationReconciler) tlsProfileArgs() []string {
	return buildTLSProfileArgs(r.ClusterTLSProfile)
}
