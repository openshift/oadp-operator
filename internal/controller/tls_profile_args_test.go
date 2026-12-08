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
	"reflect"
	"testing"

	configv1 "github.com/openshift/api/config/v1"
)

func TestBuildTLSProfileArgs(t *testing.T) {
	tests := []struct {
		name string
		spec configv1.TLSProfileSpec
		want []string
	}{
		{
			name: "empty spec yields no args",
			spec: configv1.TLSProfileSpec{},
			want: nil,
		},
		{
			name: "full spec yields all three flags",
			spec: configv1.TLSProfileSpec{
				MinTLSVersion: configv1.VersionTLS12,
				Ciphers:       []string{"ECDHE-RSA-AES128-GCM-SHA256", "ECDHE-RSA-AES256-GCM-SHA384"},
				Groups:        []configv1.TLSGroup{configv1.TLSGroupX25519MLKEM768, configv1.TLSGroupX25519},
			},
			want: []string{
				"--tls-min-version=VersionTLS12",
				"--tls-cipher-suites=ECDHE-RSA-AES128-GCM-SHA256,ECDHE-RSA-AES256-GCM-SHA384",
				"--tls-curve-preferences=X25519MLKEM768,X25519",
			},
		},
		{
			name: "min version only",
			spec: configv1.TLSProfileSpec{MinTLSVersion: configv1.VersionTLS13},
			want: []string{"--tls-min-version=VersionTLS13"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := buildTLSProfileArgs(tt.spec); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("buildTLSProfileArgs() = %v, want %v", got, tt.want)
			}
		})
	}
}
