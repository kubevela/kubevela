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

package v1beta1

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	k8sscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"
)

// splitYAMLDocuments splits a multi-document YAML file (separated by "---")
// into its individual document strings.
func splitYAMLDocuments(t GinkgoTInterface, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)

	var docs []string
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		if strings.TrimSpace(doc) != "" {
			docs = append(docs, doc)
		}
	}
	return docs
}

// Both envtest specs share one control plane. Starting a kube-apiserver and etcd
// takes the better part of a minute, and nothing either spec does needs isolation
// from the other: they use distinct object names inside one namespace.
//
// ContinueOnFailure because Ordered otherwise skips the remaining specs once one
// fails, and these two are independent. Without it a changed example document
// failing InstallAndApply would silently take the CEL rejection coverage with it.
var _ = Describe("SpokeClusterCRD envtest", Ordered, ContinueOnFailure, func() {
	var (
		testEnv   *envtest.Environment
		cfg       *rest.Config
		k8sClient client.Client
	)

	BeforeAll(func() {
		r := require.New(GinkgoT())
		if os.Getenv("KUBEBUILDER_ASSETS") == "" {
			Skip("KUBEBUILDER_ASSETS not set; skipping envtest specs")
		}

		testEnv = &envtest.Environment{
			ControlPlaneStartTimeout: 2 * time.Minute,
			ControlPlaneStopTimeout:  time.Minute,
			UseExistingCluster:       ptr.To(false),
			CRDDirectoryPaths:        []string{spokeClusterCRDPath},
		}

		var err error
		cfg, err = testEnv.Start()
		r.NoError(err, "envtest environment must start (requires KUBEBUILDER_ASSETS)")

		k8sClient, err = client.New(cfg, client.Options{Scheme: k8sscheme.Scheme})
		r.NoError(err)
		for _, ns := range []string{"vela-system", "team-a", "tenant-a"} {
			r.NoError(k8sClient.Create(context.Background(), &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{Name: ns},
			}))
		}
	})

	AfterAll(func() {
		if testEnv != nil {
			require.NoError(GinkgoT(), testEnv.Stop())
		}
	})

	// Installs the generated SpokeCluster CRD, applies both worked examples, and
	// retrieves them back (Requirement 1, criterion 1; Requirement 7, criterion 1).
	It("InstallAndApply", func() {
		t := GinkgoT()
		r := require.New(t)
		ctx := context.Background()

		// The installed CRD must be namespaced: kubectl get spokeclusters lists
		// within a namespace, not cluster-wide (Requirement 1, criterion 3).
		disco, err := discovery.NewDiscoveryClientForConfig(cfg)
		r.NoError(err)
		resources, err := disco.ServerResourcesForGroupVersion(SchemeGroupVersion.String())
		r.NoError(err)
		var found bool
		for _, res := range resources.APIResources {
			if res.Name == "spokeclusters" {
				found = true
				r.True(res.Namespaced, "spokeclusters must be namespaced")
			}
		}
		r.True(found, "spokeclusters resource must be registered with the API server")

		const dir = "../../../docs/examples/spokecluster-connect/"

		// Static kubeconfig example: the source Secrets plus the minimal
		// SpokeCluster that references the first of them.
		for _, doc := range splitYAMLDocuments(t, dir+"00-credential-secret-kubeconfig.yaml") {
			secret := &corev1.Secret{}
			r.NoError(yaml.Unmarshal([]byte(doc), secret))
			r.NoError(k8sClient.Create(ctx, secret))
		}

		kubeconfigDocs := splitYAMLDocuments(t, dir+"01-spokecluster-kubeconfig-minimal.yaml")
		r.Len(kubeconfigDocs, 1)
		kubeconfigCluster := &SpokeCluster{}
		r.NoError(yaml.Unmarshal([]byte(kubeconfigDocs[0]), kubeconfigCluster))
		r.NoError(k8sClient.Create(ctx, kubeconfigCluster))

		gotKubeconfig := &SpokeCluster{}
		r.NoError(k8sClient.Get(ctx, types.NamespacedName{Name: "spoke-minimal", Namespace: "team-a"}, gotKubeconfig))
		r.Equal(CredentialTypeKubeconfig, gotKubeconfig.Spec.Credential.Type)
		r.Equal("spoke-kubeconfig", gotKubeconfig.Spec.Credential.Kubeconfig.SecretRef.Name)

		// Provider examples: the two AWS spokes, and the fake provider used on k3d.
		// Their configs have different fields, and all must come back as written:
		// the schema keeps unknown fields under credentialProvider.config.
		for file, want := range map[string]struct {
			names           []string
			provider, field string
		}{
			"03-spokecluster-aws.yaml":               {[]string{"spoke-a", "spoke-b"}, "aws", "roleArn"},
			"90-spokecluster-provider-test-k3d.yaml": {[]string{"k3d-fake-spoke"}, "fake", "clusterName"},
		} {
			docs := splitYAMLDocuments(t, dir+file)
			r.Len(docs, len(want.names), file)
			for i, doc := range docs {
				providerCluster := &SpokeCluster{}
				r.NoError(yaml.Unmarshal([]byte(doc), providerCluster), file)
				r.NoError(k8sClient.Create(ctx, providerCluster), file)

				got := &SpokeCluster{}
				r.NoError(k8sClient.Get(ctx, types.NamespacedName{Name: want.names[i], Namespace: "vela-system"}, got), file)
				r.Equal(CredentialTypeCredentialProvider, got.Spec.Credential.Type)
				r.Equal(want.provider, got.Spec.Credential.CredentialProvider.Name)
				config := map[string]interface{}{}
				r.NoError(json.Unmarshal(got.Spec.Credential.CredentialProvider.Config.Raw, &config))
				r.Contains(config, want.field, "%s: credentialProvider.config must not be pruned", file)
			}
		}

		// kubectl get spokeclusters must list all of them, cluster-wide retrieval
		// within the namespace (Requirement 1, criterion 1).
		list := &SpokeClusterList{}
		r.NoError(k8sClient.List(ctx, list, client.InNamespace("vela-system")))
		r.Len(list.Items, 3)
	})

	// Every SpokeCluster in the examples must pass the CRD schema and CEL, and every
	// case in 08-invalid-examples.yaml that the API server itself enforces must fail.
	// Documents are sent as written (unstructured), so an unknown field is not
	// silently dropped. Dry-run, with a prefix so names never clash with InstallAndApply.
	It("ExamplesMatchTheCRD", func() {
		t := GinkgoT()
		r := require.New(t)
		ctx := context.Background()
		// Cases 7, 11 and 16 to 18 are refused by the webhook only.
		webhookOnly := map[string]bool{
			"invalid-cross-ns-secret":            true,
			"invalid-provider-config":            true,
			"invalid-setting-not-duration":       true,
			"invalid-setting-too-short":          true,
			"invalid-setting-negative-retention": true,
		}
		const dir = "../../../docs/examples/spokecluster-connect/"
		files, err := os.ReadDir(dir)
		r.NoError(err)
		var accepted, rejected int
		for _, f := range files {
			if !strings.HasSuffix(f.Name(), ".yaml") {
				continue
			}
			for _, doc := range splitYAMLDocuments(t, dir+f.Name()) {
				obj := &unstructured.Unstructured{}
				r.NoError(yaml.Unmarshal([]byte(doc), &obj.Object), f.Name())
				if obj.GetKind() != "SpokeCluster" {
					continue
				}
				name := obj.GetName()
				invalid := f.Name() == "08-invalid-examples.yaml"
				// Valid examples get a prefix so they cannot clash with the objects
				// InstallAndApply created. Invalid ones keep their names: cases 12
				// and 13 are about the name itself, and a prefix would make them valid.
				if !invalid {
					obj.SetName("example-" + name)
				}
				err := k8sClient.Create(ctx, obj, client.DryRunAll)
				if invalid && !webhookOnly[name] {
					r.Error(err, "%s: %s must be refused by the API server", f.Name(), name)
					rejected++
					continue
				}
				r.NoError(err, "%s: %s", f.Name(), name)
				accepted++
			}
		}
		r.Equal(13, rejected, "08-invalid-examples.yaml cases refused by the API server")
		r.Positive(accepted)
	})

	// The CEL rules have to be exercised against a real API server, because that is
	// the thing evaluating them. No webhook runs here, which is the point: with the
	// webhook off, or failing open while a fresh install waits for vela-cluster-core
	// to serve it, these rejections are what is enforced at apply time.
	It("CELRejectsInvalidSpecs", func() {
		t := GinkgoT()
		r := require.New(t)
		ctx := context.Background()

		kubeconfigArm := func() *KubeconfigCredential {
			return &KubeconfigCredential{SecretRef: SecretKeyRef{Name: "some-kubeconfig"}}
		}
		providerArm := func(name string) *CredentialProviderCredential {
			return &CredentialProviderCredential{Name: name, Config: &runtime.RawExtension{Raw: []byte(`{"anything":"goes"}`)}}
		}

		cases := []struct {
			name string
			want string
			spec SpokeClusterSpec
		}{
			{
				name: "arm-does-not-match-type",
				want: "when type is 'kubeconfig'",
				spec: SpokeClusterSpec{
					Mode:       SpokeClusterModeConnect,
					Credential: CredentialSpec{Type: CredentialTypeKubeconfig, CredentialProvider: providerArm("aws")},
				},
			},
			{
				name: "no-arm-at-all",
				want: "when type is 'credentialProvider'",
				spec: SpokeClusterSpec{
					Mode:       SpokeClusterModeConnect,
					Credential: CredentialSpec{Type: CredentialTypeCredentialProvider},
				},
			},
			{
				name: "two-arms-set",
				want: "credentialProvider must not be set",
				spec: SpokeClusterSpec{
					Mode: SpokeClusterModeConnect,
					Credential: CredentialSpec{
						Type: CredentialTypeKubeconfig, Kubeconfig: kubeconfigArm(), CredentialProvider: providerArm("aws"),
					},
				},
			},
			{
				name: "provider-type-with-another-arm",
				want: "when type is 'credentialProvider'",
				spec: SpokeClusterSpec{
					Mode: SpokeClusterModeConnect,
					Credential: CredentialSpec{
						Type: CredentialTypeCredentialProvider, CredentialProvider: providerArm("aws"), Kubeconfig: kubeconfigArm(),
					},
				},
			},
			{
				name: "removed-type-aws",
				want: "spec.credential.type",
				spec: SpokeClusterSpec{
					Mode:       SpokeClusterModeConnect,
					Credential: CredentialSpec{Type: CredentialType("aws"), CredentialProvider: providerArm("aws")},
				},
			},
			{
				name: "provider-name-not-a-dns-label",
				want: "spec.credential.credentialProvider.name",
				spec: SpokeClusterSpec{
					Mode:       SpokeClusterModeConnect,
					Credential: CredentialSpec{Type: CredentialTypeCredentialProvider, CredentialProvider: providerArm("AWS_East")},
				},
			},
			{
				name: "provider-name-empty",
				want: "spec.credential.credentialProvider.name",
				spec: SpokeClusterSpec{
					Mode:       SpokeClusterModeConnect,
					Credential: CredentialSpec{Type: CredentialTypeCredentialProvider, CredentialProvider: providerArm("")},
				},
			},
			{
				name: "provider-name-kubeconfig-is-reserved",
				want: "kubeconfig is reserved",
				spec: SpokeClusterSpec{
					Mode:       SpokeClusterModeConnect,
					Credential: CredentialSpec{Type: CredentialTypeCredentialProvider, CredentialProvider: providerArm("kubeconfig")},
				},
			},
			{
				name: "provider-config-not-an-object",
				want: "spec.credential.credentialProvider.config",
				spec: SpokeClusterSpec{
					Mode: SpokeClusterModeConnect,
					Credential: CredentialSpec{Type: CredentialTypeCredentialProvider, CredentialProvider: &CredentialProviderCredential{
						Name: "aws", Config: &runtime.RawExtension{Raw: []byte(`"a string"`)},
					}},
				},
			},
			{
				name: "config-source-with-both-refs",
				want: "exactly one of configMapRef and secretRef",
				spec: SpokeClusterSpec{
					Mode: SpokeClusterModeConnect,
					Credential: CredentialSpec{Type: CredentialTypeCredentialProvider, CredentialProvider: &CredentialProviderCredential{
						Name: "aws", ConfigFrom: []ConfigSource{{ConfigMapRef: &ConfigKeyRef{Name: "a"}, SecretRef: &ConfigKeyRef{Name: "b"}}},
					}},
				},
			},
			{
				name: "config-source-with-no-ref",
				want: "exactly one of configMapRef and secretRef",
				spec: SpokeClusterSpec{
					Mode: SpokeClusterModeConnect,
					Credential: CredentialSpec{Type: CredentialTypeCredentialProvider, CredentialProvider: &CredentialProviderCredential{
						Name: "aws", ConfigFrom: []ConfigSource{{}},
					}},
				},
			},
			{
				name: "phase-2-provisioning-in-connect-mode",
				want: "infraProvisioning is not supported in connect mode",
				spec: SpokeClusterSpec{
					Mode:              SpokeClusterModeConnect,
					Credential:        CredentialSpec{Type: CredentialTypeKubeconfig, Kubeconfig: kubeconfigArm()},
					InfraProvisioning: &InfraProvisioning{BlueprintRef: &BlueprintReference{Name: "infra"}},
				},
			},
		}

		for _, tc := range cases {
			By(tc.name, func() {
				err := k8sClient.Create(ctx, &SpokeCluster{
					ObjectMeta: metav1.ObjectMeta{Name: tc.name, Namespace: "vela-system"},
					Spec:       tc.spec,
				})
				r.Error(err, "the API server must refuse %s with no webhook running", tc.name)
				r.Contains(err.Error(), tc.want, "the rejection has to name what is wrong")
			})
		}

		By("refusing a name reserved for a credential provider registration", func() {
			err := k8sClient.Create(ctx, &SpokeCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "cluster-credential-provider-aws", Namespace: "vela-system"},
				Spec: SpokeClusterSpec{
					Mode:       SpokeClusterModeConnect,
					Credential: CredentialSpec{Type: CredentialTypeKubeconfig, Kubeconfig: kubeconfigArm()},
				},
			})
			r.Error(err, "the API server must refuse a SpokeCluster named after a provider registration")
			r.Contains(err.Error(), "reserved for credential provider registrations")
		})

		By("bounding configFrom", func() {
			tooMany := make([]ConfigSource, 17)
			for i := range tooMany {
				tooMany[i] = ConfigSource{ConfigMapRef: &ConfigKeyRef{Name: fmt.Sprintf("cm-%d", i)}}
			}
			long := strings.Repeat("a", 254)
			for name, sources := range map[string][]ConfigSource{
				"too-many-sources": tooMany,
				"long-ref-name":    {{ConfigMapRef: &ConfigKeyRef{Name: long}}},
				"long-ref-key":     {{SecretRef: &ConfigKeyRef{Name: "team", Key: long}}},
			} {
				err := k8sClient.Create(ctx, &SpokeCluster{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "vela-system"},
					Spec: SpokeClusterSpec{
						Mode: SpokeClusterModeConnect,
						Credential: CredentialSpec{Type: CredentialTypeCredentialProvider, CredentialProvider: &CredentialProviderCredential{
							Name: "aws", ConfigFrom: sources,
						}},
					},
				})
				r.Error(err, "the API server must refuse %s", name)
				r.Contains(err.Error(), "spec.credential.credentialProvider.configFrom", name)
			}
		})

		By("admitting a provider spoke with a custom name and a config the CRD knows nothing about", func() {
			r.NoError(k8sClient.Create(ctx, &SpokeCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "custom-provider", Namespace: "vela-system"},
				Spec: SpokeClusterSpec{
					Mode:       SpokeClusterModeConnect,
					Credential: CredentialSpec{Type: CredentialTypeCredentialProvider, CredentialProvider: providerArm("my-cloud-2")},
				},
			}))
		})

		By("admitting a provider spoke with only configFrom, defaulting the key", func() {
			sc := &SpokeCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "config-from-only", Namespace: "vela-system"},
				Spec: SpokeClusterSpec{
					Mode: SpokeClusterModeConnect,
					Credential: CredentialSpec{Type: CredentialTypeCredentialProvider, CredentialProvider: &CredentialProviderCredential{
						Name:       "aws",
						ConfigFrom: []ConfigSource{{ConfigMapRef: &ConfigKeyRef{Name: "shared"}}, {SecretRef: &ConfigKeyRef{Name: "team", Key: "aws"}}},
					}},
				},
			}
			r.NoError(k8sClient.Create(ctx, sc))
			sources := sc.Spec.Credential.CredentialProvider.ConfigFrom
			r.Equal("config", sources[0].ConfigMapRef.Key)
			r.Equal("aws", sources[1].SecretRef.Key)
		})

		By("still admitting the Phase 2 stubs that are deliberately accepted", func() {
			// blueprintRef and rolloutStrategyRef are inert in Phase 1 but accepted, so
			// GitOps can land the Phase 2 shape early. Only infraProvisioning is refused.
			r.NoError(k8sClient.Create(ctx, &SpokeCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "accepted-stubs", Namespace: "vela-system"},
				Spec: SpokeClusterSpec{
					Mode:               SpokeClusterModeConnect,
					Credential:         CredentialSpec{Type: CredentialTypeKubeconfig, Kubeconfig: kubeconfigArm()},
					BlueprintRef:       &BlueprintReference{Name: "blueprint"},
					RolloutStrategyRef: &BlueprintReference{Name: "rollout"},
				},
			}))
		})
	})
})
