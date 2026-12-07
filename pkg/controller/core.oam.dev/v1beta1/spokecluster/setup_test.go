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

package spokecluster

import (
	"net/http"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/client-go/rest"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	oamctrl "github.com/oam-dev/kubevela/pkg/controller/core.oam.dev"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

var _ = Describe("Setup", func() {
	It("registers nothing when EnableClusterInfrastructure is off", func() {
		featuregatetesting.SetFeatureGateDuringTest(GinkgoT(), utilfeature.DefaultFeatureGate,
			features.EnableClusterInfrastructure, false)
		// A nil manager panics on first use, so success proves Setup touched nothing.
		Expect(Setup(nil, oamctrl.Args{}, DefaultCredentialCacheTTL, 5*time.Minute)).To(Succeed())
	})

	It("registers the controller when EnableClusterInfrastructure is on", func() {
		featuregatetesting.SetFeatureGateDuringTest(GinkgoT(), utilfeature.DefaultFeatureGate,
			features.EnableClusterInfrastructure, true)
		// With a static REST mapper nothing dials the API server until the manager
		// starts, so no server is needed.
		mgr, err := ctrl.NewManager(&rest.Config{Host: "https://127.0.0.1:1"}, ctrl.Options{
			Scheme:  common.Scheme,
			Metrics: metricsserver.Options{BindAddress: "0"},
			MapperProvider: func(*rest.Config, *http.Client) (meta.RESTMapper, error) {
				mapper := meta.NewDefaultRESTMapper(nil)
				mapper.Add(v1beta1.SpokeClusterGroupVersionKind, meta.RESTScopeNamespace)
				mapper.Add(corev1.SchemeGroupVersion.WithKind("ConfigMap"), meta.RESTScopeNamespace)
				mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
				return mapper, nil
			},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(Setup(mgr, oamctrl.Args{ConcurrentReconciles: 1}, DefaultCredentialCacheTTL, 5*time.Minute)).To(Succeed())
		// The manager refuses to register the same field index twice, which shows
		// the first call registered with it.
		Expect(Setup(mgr, oamctrl.Args{ConcurrentReconciles: 1}, DefaultCredentialCacheTTL, 5*time.Minute)).
			To(MatchError(ContainSubstring("indexer conflict")))
	})
})
