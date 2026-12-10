/*
Copyright 2026 The KubeVela Authors.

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

package appliesto

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/oam-dev/kubevela/apis/types"
)

func TestAllows(t *testing.T) {
	const (
		webservice = "deployments.apps"
		ingress    = "ingresses.networking.k8s.io"
		noWorkload = ""
	)

	cases := []struct {
		name     string
		rules    []string
		workload string
		want     bool
	}{
		{"empty list applies to anything", nil, webservice, true},
		{"wildcard", []string{"*"}, webservice, true},
		{"workload match", []string{"deployments.apps"}, webservice, true},
		{"workload miss", []string{"statefulsets.apps"}, webservice, false},
		{"any entry may match", []string{"statefulsets.apps", "deployments.apps"}, webservice, true},
		{"group wildcard match", []string{"*.apps"}, webservice, true},
		{"group wildcard miss", []string{"*.batch"}, webservice, false},
		{"group wildcard does not match a nested group suffix", []string{"*.k8s.io"}, ingress, false},
		{"group wildcard matches a nested group exactly", []string{"*.networking.k8s.io"}, ingress, true},
		{"a component name is not a workload", []string{"webservice"}, webservice, false},
		{"version suffix is ignored", []string{"deployments.apps/v1"}, webservice, true},
		{"version suffix on a miss", []string{"statefulsets.apps/v1"}, webservice, false},
		{"no workload: workload form is not checked", []string{"cronjobs.batch"}, noWorkload, true},
		{"no workload: group wildcard is not checked", []string{"*.apps"}, noWorkload, true},
		{"no workload: core group workload is not checked", []string{"pods"}, noWorkload, true},
		{"autodetect: workload form is not checked", []string{"cronjobs.batch"}, types.AutoDetectWorkloadDefinition, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, Allows(tc.rules, tc.workload))
		})
	}
}

func TestAllowsComponent(t *testing.T) {
	cases := []struct {
		name       string
		components []string
		definition string
		ancestors  []string
		want       bool
	}{
		{"empty list applies to any component", nil, "worker", nil, true},
		{"listed definition", []string{"webservice"}, "webservice", nil, true},
		{"unlisted definition", []string{"webservice"}, "worker", nil, false},
		{"any entry may match", []string{"worker", "webservice"}, "webservice", nil, true},
		{"a listed parent counts", []string{"webservice"}, "team-web", []string{"webservice"}, true},
		{"a listed grandparent counts", []string{"webservice"}, "team-web", []string{"base-web", "webservice"}, true},
		{"unlisted chain", []string{"webservice"}, "team-web", []string{"base-web"}, false},
		{"a parent pinned to a revision counts as the parent", []string{"webservice"}, "team-web", []string{"webservice@v3"}, true},
		{"an @vN suffix on the definition name is ignored too", []string{"webservice"}, "webservice@v1", nil, true},
		{"a workload kind is not a component name", []string{"deployments.apps"}, "webservice", nil, false},
		{"names are matched whole", []string{"web"}, "webservice", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, AllowsComponent(tc.components, tc.definition, tc.ancestors))
		})
	}
}
