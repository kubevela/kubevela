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

package utils

import (
	"testing"

	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/pkg/crate/naming"
)

func TestValidateDefinitionIdentityRefusesAnAPIVersionLabelOutsideACrate(t *testing.T) {
	meta := metav1.ObjectMeta{Name: "widget", Labels: map[string]string{naming.LabelAPIVersionKey: "v1"}}
	err := ValidateDefinitionIdentity(&meta, "", "")
	assert.EqualError(t, err, "label definition.oam.dev/crate-api-version is set but spec.crate is empty")
}
