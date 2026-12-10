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

package chart_test

import (
	"encoding/base64"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"sigs.k8s.io/yaml"
)

// fakeCluster serves the chart's lookup calls from an in-memory cluster.
type fakeCluster struct {
	client dynamic.Interface
}

func (p fakeCluster) GetClientFor(apiVersion, kind string) (dynamic.NamespaceableResourceInterface, bool, error) {
	gv, err := schema.ParseGroupVersion(apiVersion)
	if err != nil {
		return nil, false, err
	}
	return p.client.Resource(gv.WithResource(strings.ToLower(kind) + "s")), kind != "APIService", nil
}

// renderUpgrade renders the chart as an upgrade of a cluster that holds live. It returns every rendered
// file by path; the cluster stays visible to lookup.
func renderUpgrade(values map[string]interface{}, live ...runtime.Object) map[string]string {
	chart, err := loader.Load(chartPath)
	Expect(err).NotTo(HaveOccurred())
	vals, err := chartutil.ToRenderValues(chart, values,
		chartutil.ReleaseOptions{Name: "kubevela", Namespace: ns, IsUpgrade: true}, chartutil.DefaultCapabilities)
	Expect(err).NotTo(HaveOccurred())
	scheme := runtime.NewScheme()
	Expect(corev1.AddToScheme(scheme)).To(Succeed())
	out, err := engine.RenderWithClientProvider(chart, vals, fakeCluster{client: dynamicfake.NewSimpleDynamicClient(scheme, live...)})
	Expect(err).NotTo(HaveOccurred())
	return out
}

func decode(doc string) []object {
	var objs []object
	for _, d := range strings.Split(doc, "\n---") {
		var o object
		Expect(yaml.Unmarshal([]byte(d), &o)).To(Succeed(), d)
		if o != nil && o.kind() != "" {
			objs = append(objs, o)
		}
	}
	return objs
}

func liveGatewayAPIService(caBundle string) runtime.Object {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apiregistration.k8s.io/v1",
		"kind":       "APIService",
		"metadata": map[string]interface{}{
			"name":        gatewayAPIService,
			"annotations": map[string]interface{}{"meta.helm.sh/release-name": "kubevela", "meta.helm.sh/release-namespace": ns},
			"labels":      map[string]interface{}{"app.kubernetes.io/managed-by": "Helm"},
		},
		"spec": map[string]interface{}{"caBundle": caBundle},
	}}
}

var _ = Describe("chart against a live cluster", func() {
	const gatewayManifest = "vela-core/templates/cluster-gateway/cluster-gateway.yaml"
	const certManifest = "vela-core/templates/cluster-gateway/serving-cert.yaml"

	selfManaged := map[string]interface{}{"multicluster": map[string]interface{}{"clusterGateway": map[string]interface{}{
		"manageServingCert": true}}}

	It("keeps a valid live caBundle by default, so an upgrade does not remove the one vela-core set (#7214)", func() {
		bundle := base64.StdEncoding.EncodeToString([]byte("-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"))
		out := renderUpgrade(nil, liveGatewayAPIService(bundle))
		svc := get(decode(out[gatewayManifest]), "APIService", "", gatewayAPIService)
		Expect(svc["spec"]).To(HaveKeyWithValue("caBundle", bundle))
		Expect(svc["spec"]).To(HaveKeyWithValue("insecureSkipTLSVerify", false))

		placeholder := renderUpgrade(nil, liveGatewayAPIService("Cg=="))
		Expect(get(decode(placeholder[gatewayManifest]), "APIService", "", gatewayAPIService)["spec"]).NotTo(HaveKey("caBundle"))
	})

	It("does not copy a caBundle that the live APIService carries with manageServingCert, so the gateway's own stays", func() {
		bundle := base64.StdEncoding.EncodeToString([]byte("-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"))
		out := renderUpgrade(selfManaged, liveGatewayAPIService(bundle))
		svc := get(decode(out[gatewayManifest]), "APIService", "", gatewayAPIService)
		Expect(svc["spec"]).NotTo(HaveKey("caBundle"))
		Expect(svc["spec"]).To(HaveKeyWithValue("insecureSkipTLSVerify", false))
	})

	It("keeps a valid live caBundle when cert-manager is on", func() {
		bundle := base64.StdEncoding.EncodeToString([]byte("-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"))
		out := renderUpgrade(map[string]interface{}{"multicluster": map[string]interface{}{"clusterGateway": map[string]interface{}{
			"secureTLS": map[string]interface{}{"certManager": map[string]interface{}{"enabled": true}}}}}, liveGatewayAPIService(bundle))
		svc := get(decode(out[gatewayManifest]), "APIService", "", gatewayAPIService)
		Expect(svc["spec"]).To(HaveKeyWithValue("caBundle", bundle))
	})

	It("never renders the TLS Secret by default: vela-core creates it, as before", func() {
		Expect(find(decode(renderUpgrade(nil)[certManifest]), "Secret", ns, gatewayTLSSecret)).To(BeNil())
	})

	It("renders the empty TLS Secret with manageServingCert only while it does not exist", func() {
		fresh := renderUpgrade(selfManaged)
		Expect(find(decode(fresh[certManifest]), "Secret", ns, gatewayTLSSecret)).NotTo(BeNil())

		existing := &corev1.Secret{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
			ObjectMeta: metav1.ObjectMeta{Name: gatewayTLSSecret, Namespace: ns},
			Data:       map[string][]byte{"ca": []byte("CA")},
		}
		upgraded := renderUpgrade(selfManaged, existing)
		Expect(find(decode(upgraded[certManifest]), "Secret", ns, gatewayTLSSecret)).To(BeNil())
	})

	DescribeTable("warns in the notes only when the values need a newer gateway than the default tag",
		func(gateway map[string]interface{}, want []string) {
			const notes = "vela-core/templates/NOTES.txt"
			values := func(tag string) map[string]interface{} {
				g := map[string]interface{}{}
				for k, v := range gateway {
					g[k] = v
				}
				if tag != "" {
					g["image"] = map[string]interface{}{"tag": tag}
				}
				return map[string]interface{}{"multicluster": map[string]interface{}{"clusterGateway": g}}
			}
			out := renderUpgrade(values(""))[notes]
			if len(want) == 0 {
				Expect(out).NotTo(ContainSubstring("multicluster.clusterGateway.image.tag"))
			} else {
				Expect(out).To(ContainSubstring("--set multicluster.clusterGateway.image.tag=<tag>"))
				for _, w := range want {
					Expect(out).To(ContainSubstring(w))
				}
			}
			Expect(renderUpgrade(values("v1.11.0"))[notes]).NotTo(ContainSubstring("multicluster.clusterGateway.image.tag"))
			if len(want) > 0 {
				Expect(renderUpgrade(values("v1.10.0-alpha.10"))[notes]).NotTo(ContainSubstring("multicluster.clusterGateway.image.tag"))
				Expect(renderUpgrade(values("v1.9.2"))[notes]).To(ContainSubstring("--set multicluster.clusterGateway.image.tag=<tag>"))
			}
		},
		Entry("default values", map[string]interface{}{}, nil),
		Entry("manageServingCert", map[string]interface{}{"manageServingCert": true}, []string{"--cluster-gateway-tls-secret"}),
		Entry("credential providers", map[string]interface{}{"credentialProviders": map[string]interface{}{"enabled": true}},
			[]string{"ClusterCredentialProviders"}),
	)
})
