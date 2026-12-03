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

package addon

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	k8stypes "k8s.io/apimachinery/pkg/types"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

var _ = Describe("LoadInstallPackage", func() {
	It("reads the package enabling would install, and installs nothing", func() {
		s := setupMockServer()
		defer s.Close()
		r := Registry{Name: "load_test", Helm: &HelmSource{URL: s.URL}}

		pkg, err := LoadInstallPackage(ctx, k8sClient, r, nil, "bar", "1.0.0")
		Expect(err).Should(BeNil())
		Expect(pkg.Name).Should(Equal("bar"))
		Expect(pkg.Version).Should(Equal("v1.0.0"))

		latest, err := LoadInstallPackage(ctx, k8sClient, r, nil, "bar", "")
		Expect(err).Should(BeNil())
		Expect(latest.Version).Should(Equal("v2.0.0"))

		app := v1beta1.Application{}
		Expect(k8sClient.Get(ctx, k8stypes.NamespacedName{Namespace: types.DefaultKubeVelaNS, Name: "addon-bar"}, &app)).Should(util.NotFoundMatcher{})
	})
})
