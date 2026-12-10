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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apiserver/pkg/util/feature"
	"k8s.io/component-base/featuregate"
)

var _ = Describe("EnableClusterInfrastructure feature gate", func() {
	It("is registered, off by default, alpha, and not enabled unless set", func() {
		spec, ok := feature.DefaultMutableFeatureGate.GetAll()[EnableClusterInfrastructure]
		Expect(ok).To(BeTrue(), "%s is not registered on the default feature gate", EnableClusterInfrastructure)
		Expect(spec.Default).To(BeFalse(), "%s defaults to on, want off", EnableClusterInfrastructure)
		Expect(spec.PreRelease).To(Equal(featuregate.Alpha), "%s stage, want %s", EnableClusterInfrastructure, featuregate.Alpha)
		Expect(feature.DefaultMutableFeatureGate.Enabled(EnableClusterInfrastructure)).To(BeFalse(),
			"%s is enabled without being set", EnableClusterInfrastructure)
	})
})
