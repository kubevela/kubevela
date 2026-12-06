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

package features

import (
	"testing"

	"k8s.io/apiserver/pkg/util/feature"
	"k8s.io/component-base/featuregate"
)

func TestEnableClusterInfrastructureIsOffAndAlpha(t *testing.T) {
	spec, ok := feature.DefaultMutableFeatureGate.GetAll()[EnableClusterInfrastructure]
	if !ok {
		t.Fatalf("%s is not registered on the default feature gate", EnableClusterInfrastructure)
	}
	if spec.Default {
		t.Errorf("%s defaults to on, want off", EnableClusterInfrastructure)
	}
	if spec.PreRelease != featuregate.Alpha {
		t.Errorf("%s stage = %s, want %s", EnableClusterInfrastructure, spec.PreRelease, featuregate.Alpha)
	}
	if feature.DefaultMutableFeatureGate.Enabled(EnableClusterInfrastructure) {
		t.Errorf("%s is enabled without being set", EnableClusterInfrastructure)
	}
}
