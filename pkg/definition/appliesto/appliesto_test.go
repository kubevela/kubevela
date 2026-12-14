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
		names      []string
		want       bool
	}{
		{"empty list applies to any component", nil, []string{"worker"}, true},
		{"listed definition", []string{"webservice"}, []string{"webservice"}, true},
		{"unlisted definition", []string{"webservice"}, []string{"worker"}, false},
		{"any entry may match", []string{"worker", "webservice"}, []string{"webservice"}, true},
		{"a listed parent counts", []string{"webservice"}, []string{"team-web", "webservice"}, true},
		{"a listed grandparent counts", []string{"webservice"}, []string{"team-web", "base-web", "webservice"}, true},
		{"unlisted chain", []string{"webservice"}, []string{"team-web", "base-web"}, false},
		{"the type as written counts when it resolved to another definition", []string{"oldweb"}, []string{"oldweb", "web-next"}, true},
		{"a parent pinned to a revision counts as the parent", []string{"webservice"}, []string{"team-web", "webservice@v3"}, true},
		{"a type pinned to a revision counts as its definition", []string{"webservice"}, []string{"webservice@v1"}, true},
		{"a crate entry matches the installed name", []string{"kit/v1/bucket"}, []string{"kit-v1-bucket"}, true},
		{"an installed-name entry matches a crate reference", []string{"kit-v1-bucket"}, []string{"kit/v1/bucket"}, true},
		{"a pinned crate reference counts as its definition", []string{"kit/v1/bucket"}, []string{"kit/v1/bucket@v2"}, true},
		{"a crate-form name anywhere in the names counts", []string{"kit-v1-base"}, []string{"team-bucket", "kit/v1/base"}, true},
		{"another crate line is another definition", []string{"kit/v1/bucket"}, []string{"kit/v2/bucket"}, false},
		{"a workload kind is not a component name", []string{"deployments.apps"}, []string{"webservice"}, false},
		{"names are matched whole", []string{"web"}, []string{"webservice"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, AllowsComponent(tc.components, tc.names...))
		})
	}
}
