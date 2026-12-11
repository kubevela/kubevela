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
	"context"
	"encoding/json"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"gomodules.xyz/jsonpatch/v2"
	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/spokecluster/credential"
)

// awsProviderSchema is the schema.json of the aws provider registration.
const awsProviderSchema = `{"type":"object","additionalProperties":false,
 "required":["clusterName","region","roleArn","externalId"],
 "properties":{
   "clusterName":{"type":"string","minLength":1},
   "region":{"type":"string","minLength":1},
   "roleArn":{"type":"string","pattern":"^arn:aws[a-z-]*:iam::[0-9]{12}:role/.+$"},
   "externalId":{"type":"string","minLength":1}}}`

// spokeClusterGVR mirrors v1beta1.SpokeClusterGVR as the metav1 type used on
// admission.Request.Resource.
var spokeClusterGVR = metav1.GroupVersionResource{
	Group:    v1beta1.SpokeClusterGVR.Group,
	Version:  v1beta1.SpokeClusterGVR.Version,
	Resource: v1beta1.SpokeClusterGVR.Resource,
}

// newSpokeClusterRequest marshals sc into an admission.Request with the given
// operation and the spokeclusters GVR, as the apiserver would send it.
func newSpokeClusterRequest(sc *v1beta1.SpokeCluster, op admissionv1.Operation) admission.Request {
	raw, err := json.Marshal(sc)
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	return admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Resource:  spokeClusterGVR,
		Operation: op,
		Object:    runtime.RawExtension{Raw: raw},
	}}
}

// patchValue looks up a jsonpatch operation by path (add or replace, either
// is a valid outcome depending on whether the field was present in the raw
// request) and returns its value.
func patchValue(patches []jsonpatch.Operation, path string) interface{} {
	for _, p := range patches {
		if p.Path == path {
			return p.Value
		}
	}
	Fail(fmt.Sprintf("no patch found for path %s (patches: %+v)", path, patches))
	return nil
}

var _ = Describe("ValidatingHandler", func() {
	var handler *ValidatingHandler

	BeforeEach(func() {
		handler = &ValidatingHandler{Decoder: decoder, Client: fake.NewClientBuilder().WithScheme(testScheme).Build()}
	})

	It("allows a valid kubeconfig spoke on create", func() {
		req := newSpokeClusterRequest(validKubeconfigSpoke(), admissionv1.Create)
		resp := handler.Handle(context.Background(), req)
		gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
	})

	It("denies provision mode on create", func() {
		sc := validKubeconfigSpoke()
		sc.Spec.Mode = v1beta1.SpokeClusterModeProvision
		req := newSpokeClusterRequest(sc, admissionv1.Create)
		resp := handler.Handle(context.Background(), req)
		gomega.Expect(resp.Allowed).To(gomega.BeFalse())
	})

	It("bad-requests a mismatched resource GVR", func() {
		req := newSpokeClusterRequest(validKubeconfigSpoke(), admissionv1.Create)
		req.Resource = metav1.GroupVersionResource{Group: "core.oam.dev", Version: "v1beta1", Resource: "applications"}
		resp := handler.Handle(context.Background(), req)
		gomega.Expect(resp.Allowed).To(gomega.BeFalse())
	})

	It("admits delete without decoding", func() {
		req := newSpokeClusterRequest(validKubeconfigSpoke(), admissionv1.Delete)
		resp := handler.Handle(context.Background(), req)
		gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
	})

	It("denies a create that reuses another namespace's SpokeCluster name", func() {
		existing := validKubeconfigSpoke()
		existing.Namespace = "team-a"
		existing.Name = "shared-name"
		cli := fake.NewClientBuilder().WithScheme(testScheme).WithObjects(existing).Build()
		handler = &ValidatingHandler{Decoder: decoder, Client: cli}

		incoming := validKubeconfigSpoke()
		incoming.Namespace = "team-b"
		incoming.Name = "shared-name"
		req := newSpokeClusterRequest(incoming, admissionv1.Create)
		resp := handler.Handle(context.Background(), req)
		gomega.Expect(resp.Allowed).To(gomega.BeFalse())
		gomega.Expect(resp.Result.Message).To(gomega.ContainSubstring("unique cluster-wide"))
		gomega.Expect(resp.Result.Message).NotTo(gomega.ContainSubstring("team-a"),
			"the denial must not disclose the other SpokeCluster's namespace")
	})

	It("allows update of an existing SpokeCluster in its own namespace", func() {
		existing := validKubeconfigSpoke()
		cli := fake.NewClientBuilder().WithScheme(testScheme).WithObjects(existing).Build()
		handler = &ValidatingHandler{Decoder: decoder, Client: cli}

		req := newSpokeClusterRequest(existing, admissionv1.Update)
		resp := handler.Handle(context.Background(), req)
		gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
	})

	Context("provider config", func() {
		const gatewayNS = "vela-system"

		registration := func(name, provider, schema string) *corev1.Secret {
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      name,
					Namespace: gatewayNS,
					Labels:    map[string]string{credential.LabelKeyProviderRegistration: provider},
				},
				Data: map[string][]byte{
					"endpoint":         []byte("credential-provider-" + provider + "." + gatewayNS + ".svc:8443"),
					"protocolVersions": []byte("v1alpha1"),
					"capabilities":     []byte("credential,describe"),
				},
			}
			if schema != "" {
				secret.Data[credential.RegistrationKeySchema] = []byte(schema)
			}
			return secret
		}
		handlerWith := func(objs ...client.Object) *ValidatingHandler {
			return &ValidatingHandler{
				Decoder:          decoder,
				Client:           fake.NewClientBuilder().WithScheme(testScheme).WithObjects(objs...).Build(),
				GatewayNamespace: gatewayNS,
			}
		}
		handle := func(h *ValidatingHandler, sc *v1beta1.SpokeCluster) admission.Response {
			return h.Handle(context.Background(), newSpokeClusterRequest(sc, admissionv1.Create))
		}

		It("admits a provider spoke with a warning when the provider is not registered", func() {
			resp := handle(handlerWith(), validProviderSpoke())
			gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
			gomega.Expect(resp.Warnings).To(gomega.HaveLen(1))
			gomega.Expect(resp.Warnings[0]).To(gomega.ContainSubstring(`provider "aws" is not registered`))
			gomega.Expect(resp.Warnings[0]).To(gomega.ContainSubstring("ProviderNotRegistered"))
		})

		It("ignores a registration outside the gateway namespace", func() {
			elsewhere := registration("cluster-credential-provider-aws", "aws", awsProviderSchema)
			elsewhere.Namespace = "default"
			resp := handle(handlerWith(elsewhere), validProviderSpoke())
			gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
			gomega.Expect(resp.Warnings).To(gomega.HaveLen(1))
		})

		It("ignores a registration ConfigMap", func() {
			cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
				Name:      "cluster-credential-provider-aws",
				Namespace: gatewayNS,
				Labels:    map[string]string{credential.LabelKeyProviderRegistration: "aws"},
			}}
			resp := handle(handlerWith(cm), validProviderSpoke())
			gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
			gomega.Expect(resp.Warnings).To(gomega.HaveLen(1))
			gomega.Expect(resp.Warnings[0]).To(gomega.ContainSubstring(`provider "aws" is not registered`))
		})

		It("denies a provider spoke that breaks a CEL rule of the registered schema", func() {
			schema := `{"type":"object","properties":{"region":{"type":"string"}},
			 "x-kubernetes-validations":[{"rule":"self.region != 'us-gov-west-1'","message":"region not allowed"}]}`
			sc := validProviderSpoke()
			sc.Spec.Credential.CredentialProvider.Config = &runtime.RawExtension{Raw: []byte(`{"region":"us-gov-west-1"}`)}
			resp := handle(handlerWith(registration("cluster-credential-provider-aws", "aws", schema)), sc)
			gomega.Expect(resp.Allowed).To(gomega.BeFalse())
			gomega.Expect(resp.Result.Message).To(gomega.ContainSubstring("spec.credential.credentialProvider.config"))
			gomega.Expect(resp.Result.Message).To(gomega.ContainSubstring("region not allowed"))
		})

		It("admits a provider spoke whose config fits the registered schema, with no warning", func() {
			resp := handle(handlerWith(registration("cluster-credential-provider-aws", "aws", awsProviderSchema)), validProviderSpoke())
			gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
			gomega.Expect(resp.Warnings).To(gomega.BeEmpty())
		})

		It("denies a provider spoke whose config does not fit the registered schema", func() {
			sc := validProviderSpoke()
			sc.Spec.Credential.CredentialProvider.Config = &runtime.RawExtension{Raw: []byte(
				`{"clusterName":"spoke-b","region":"us-west-2","roleArn":"not-an-arn","externalId":"ext"}`)}
			resp := handle(handlerWith(registration("cluster-credential-provider-aws", "aws", awsProviderSchema)), sc)
			gomega.Expect(resp.Allowed).To(gomega.BeFalse())
			gomega.Expect(resp.Result.Message).To(gomega.ContainSubstring("spec.credential.credentialProvider.config"))
			gomega.Expect(resp.Result.Message).To(gomega.ContainSubstring(`does not match the schema of provider "aws"`))
			gomega.Expect(resp.Result.Message).To(gomega.ContainSubstring("roleArn"))
		})

		It("denies a provider spoke with a field the schema does not name", func() {
			sc := validProviderSpoke()
			sc.Spec.Credential.CredentialProvider.Config = &runtime.RawExtension{Raw: []byte(
				`{"clusterName":"spoke-b","region":"us-west-2","roleArn":"arn:aws:iam::222222222222:role/vela-spoke-b","externalId":"ext","extra":true}`)}
			resp := handle(handlerWith(registration("cluster-credential-provider-aws", "aws", awsProviderSchema)), sc)
			gomega.Expect(resp.Allowed).To(gomega.BeFalse())
			gomega.Expect(resp.Result.Message).To(gomega.ContainSubstring("extra"))
		})

		It("checks only the registration of the named provider", func() {
			sc := validProviderSpoke()
			sc.Spec.Credential.CredentialProvider.Name = "test"
			sc.Spec.Credential.CredentialProvider.Config = &runtime.RawExtension{Raw: []byte(`{"endpoint":"https://10.0.0.5:6443"}`)}
			resp := handle(handlerWith(
				registration("cluster-credential-provider-aws", "aws", awsProviderSchema),
				registration("cluster-credential-provider-test", "test", `{"type":"object","required":["endpoint"],"properties":{"endpoint":{"type":"string"}}}`),
			), sc)
			gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
			gomega.Expect(resp.Warnings).To(gomega.BeEmpty())
		})

		It("refuses an empty required field", func() {
			// The schema is all there is to go by: an empty external ID would assume
			// the role without the confused-deputy guard.
			h := handlerWith(registration("cluster-credential-provider-aws", "aws", awsProviderSchema))

			for _, field := range []string{"externalId", "clusterName", "region"} {
				config := map[string]string{
					"clusterName": "atmos-spoke-b", "region": "us-west-2",
					"roleArn": "arn:aws:iam::222222222222:role/vela-spoke-b", "externalId": "ext",
				}
				config[field] = ""
				raw, err := json.Marshal(config)
				gomega.Expect(err).NotTo(gomega.HaveOccurred())
				generic := validProviderSpoke()
				generic.Spec.Credential.CredentialProvider.Config = &runtime.RawExtension{Raw: raw}
				resp := handle(h, generic)
				gomega.Expect(resp.Allowed).To(gomega.BeFalse(), "empty %s must be refused", field)
				gomega.Expect(resp.Result.Message).To(gomega.ContainSubstring("spec.credential.credentialProvider.config"))
				gomega.Expect(resp.Result.Message).To(gomega.ContainSubstring(field))
			}
		})

		It("admits with a warning when two registrations claim the provider", func() {
			resp := handle(handlerWith(
				registration("cluster-credential-provider-aws", "aws", awsProviderSchema),
				registration("another-aws", "aws", awsProviderSchema),
			), validProviderSpoke())
			gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
			gomega.Expect(resp.Warnings).To(gomega.HaveLen(1))
			gomega.Expect(resp.Warnings[0]).To(gomega.ContainSubstring("has 2 registrations"))
			gomega.Expect(resp.Warnings[0]).To(gomega.ContainSubstring("another-aws"))
			gomega.Expect(resp.Warnings[0]).To(gomega.ContainSubstring("cluster-credential-provider-aws"))
		})

		It("admits with a warning when the registration has no usable schema", func() {
			for _, schema := range []string{"", "{", `{"type":"string"}`, `{"type":"object","x-kubernetes-validation":[{"rule":"false"}]}`} {
				resp := handle(handlerWith(registration("cluster-credential-provider-aws", "aws", schema)), validProviderSpoke())
				gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "schema %q: %+v", schema, resp.Result)
				gomega.Expect(resp.Warnings).To(gomega.HaveLen(1), "schema %q", schema)
				gomega.Expect(resp.Warnings[0]).To(gomega.ContainSubstring("was not checked at admission"))
			}
		})

		It("admits a configFrom spoke with a warning when a reference is missing", func() {
			sc := validProviderSpoke()
			sc.Spec.Credential.CredentialProvider.ConfigFrom = []v1beta1.ConfigSource{
				{ConfigMapRef: &v1beta1.ConfigKeyRef{Name: "shared", Key: "config"}},
			}
			resp := handle(handlerWith(registration("cluster-credential-provider-aws", "aws", awsProviderSchema)), sc)
			gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
			gomega.Expect(resp.Warnings).To(gomega.HaveLen(1))
			gomega.Expect(resp.Warnings[0]).To(gomega.ContainSubstring("shared"))
			gomega.Expect(resp.Warnings[0]).To(gomega.ContainSubstring("checked at reconcile"))
		})

		It("checks the config merged from configFrom against the schema", func() {
			shared := func(sc *v1beta1.SpokeCluster, config string) *corev1.ConfigMap {
				return &corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{Name: "shared", Namespace: sc.Namespace},
					Data:       map[string]string{"config": config},
				}
			}
			sc := validProviderSpoke()
			sc.Spec.Credential.CredentialProvider.Config = &runtime.RawExtension{Raw: []byte(`{"clusterName":"spoke-b"}`)}
			sc.Spec.Credential.CredentialProvider.ConfigFrom = []v1beta1.ConfigSource{
				{ConfigMapRef: &v1beta1.ConfigKeyRef{Name: "shared", Key: "config"}},
			}
			reg := registration("cluster-credential-provider-aws", "aws", awsProviderSchema)

			good := shared(sc, `{"region":"us-west-2","roleArn":"arn:aws:iam::222222222222:role/vela-spoke-b","externalId":"ext"}`)
			resp := handle(handlerWith(reg, good), sc)
			gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
			gomega.Expect(resp.Warnings).To(gomega.BeEmpty())

			bad := shared(sc, `{"region":"us-west-2","roleArn":"not-an-arn","externalId":"ext"}`)
			resp = handle(handlerWith(reg, bad), sc)
			gomega.Expect(resp.Allowed).To(gomega.BeFalse())
			gomega.Expect(resp.Result.Message).To(gomega.ContainSubstring("roleArn"))
		})

		Context("identity", func() {
			const schema = `{"type":"object","properties":{"clusterName":{"type":"string"},
			 "identity":{"type":"string","enum":["podIdentity","irsa"]}}}`
			withIdentities := func(identities string) *corev1.Secret {
				reg := registration("cluster-credential-provider-aws", "aws", schema)
				reg.Data["identities"] = []byte(identities)
				return reg
			}
			spokeAsking := func(config string) *v1beta1.SpokeCluster {
				sc := validProviderSpoke()
				sc.Spec.Credential.CredentialProvider.Config = &runtime.RawExtension{Raw: []byte(config)}
				return sc
			}

			It("admits with a warning a config that asks for an identity the registration does not list", func() {
				resp := handle(handlerWith(withIdentities("podIdentity")), spokeAsking(`{"clusterName":"spoke-b","identity":"irsa"}`))
				gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
				gomega.Expect(resp.Warnings).To(gomega.HaveLen(1))
				gomega.Expect(resp.Warnings[0]).To(gomega.ContainSubstring(`identity "irsa"`))
				gomega.Expect(resp.Warnings[0]).To(gomega.ContainSubstring("podIdentity"))
				gomega.Expect(resp.Warnings[0]).To(gomega.ContainSubstring("ConfigInvalid"))
			})

			It("warns about an identity that comes from configFrom", func() {
				sc := spokeAsking(`{"clusterName":"spoke-b"}`)
				sc.Spec.Credential.CredentialProvider.ConfigFrom = []v1beta1.ConfigSource{
					{ConfigMapRef: &v1beta1.ConfigKeyRef{Name: "shared", Key: "config"}},
				}
				shared := &corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{Name: "shared", Namespace: sc.Namespace},
					Data:       map[string]string{"config": `{"identity":"irsa"}`},
				}
				resp := handle(handlerWith(withIdentities("podIdentity"), shared), sc)
				gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
				gomega.Expect(resp.Warnings).To(gomega.HaveLen(1))
				gomega.Expect(resp.Warnings[0]).To(gomega.ContainSubstring(`identity "irsa"`))
			})

			It("does not warn for a listed identity, an unset identity, or a registration without identities", func() {
				listed := handle(handlerWith(withIdentities("podIdentity,irsa")), spokeAsking(`{"clusterName":"spoke-b","identity":"irsa"}`))
				gomega.Expect(listed.Allowed).To(gomega.BeTrue(), "response: %+v", listed.Result)
				gomega.Expect(listed.Warnings).To(gomega.BeEmpty())

				unset := handle(handlerWith(withIdentities("podIdentity")), spokeAsking(`{"clusterName":"spoke-b"}`))
				gomega.Expect(unset.Allowed).To(gomega.BeTrue(), "response: %+v", unset.Result)
				gomega.Expect(unset.Warnings).To(gomega.BeEmpty())

				unlisted := handle(handlerWith(registration("cluster-credential-provider-aws", "aws", schema)), spokeAsking(`{"clusterName":"spoke-b","identity":"irsa"}`))
				gomega.Expect(unlisted.Allowed).To(gomega.BeTrue(), "response: %+v", unlisted.Result)
				gomega.Expect(unlisted.Warnings).To(gomega.BeEmpty())
			})

			It("denies an identity outside the schema's enum before looking at the list", func() {
				resp := handle(handlerWith(withIdentities("podIdentity")), spokeAsking(`{"clusterName":"spoke-b","identity":"static"}`))
				gomega.Expect(resp.Allowed).To(gomega.BeFalse())
				gomega.Expect(resp.Result.Message).To(gomega.ContainSubstring("identity"))
			})
		})

		It("does not look up a registration for a kubeconfig spoke", func() {
			resp := handle(handlerWith(kubeconfigSecret(tokenKubeconfig)), validKubeconfigSpoke())
			gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
			gomega.Expect(resp.Warnings).To(gomega.BeEmpty())
		})
	})
})

// kubeconfigSecret is the Secret validKubeconfigSpoke refers to, holding the
// given kubeconfig at the default key.
func kubeconfigSecret(kubeconfig string) *corev1.Secret {
	sc := validKubeconfigSpoke()
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: sc.Spec.Credential.Kubeconfig.SecretRef.Name, Namespace: sc.Namespace},
		Data:       map[string][]byte{credential.DefaultKubeconfigSecretKey: []byte(kubeconfig)},
	}
}

// userKubeconfig is a kubeconfig whose user carries the given fields, already
// indented.
func userKubeconfig(userFields string) string {
	return `apiVersion: v1
kind: Config
current-context: spoke
clusters:
- name: spoke
  cluster:
    server: https://spoke.example.com:6443
    certificate-authority-data: Y2FkYXRh
users:
- name: spoke
  user:
` + userFields + `contexts:
- name: spoke
  context:
    cluster: spoke
    user: spoke
`
}

var tokenKubeconfig = userKubeconfig("    token: static-token\n")

var _ = Describe("ValidatingHandler kubeconfig credential", func() {
	handle := func(sc *v1beta1.SpokeCluster, objs ...client.Object) admission.Response {
		h := &ValidatingHandler{Decoder: decoder, Client: fake.NewClientBuilder().WithScheme(testScheme).WithObjects(objs...).Build()}
		return h.Handle(context.Background(), newSpokeClusterRequest(sc, admissionv1.Create))
	}

	It("admits an embedded token with no warning", func() {
		resp := handle(validKubeconfigSpoke(), kubeconfigSecret(tokenKubeconfig))
		gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
		gomega.Expect(resp.Warnings).To(gomega.BeEmpty())
	})

	It("reads the key the secretRef names", func() {
		sc := validKubeconfigSpoke()
		sc.Spec.Credential.Kubeconfig.SecretRef.Key = "value"
		secret := kubeconfigSecret(tokenKubeconfig)
		secret.Data = map[string][]byte{"value": secret.Data[credential.DefaultKubeconfigSecretKey]}
		resp := handle(sc, secret)
		gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
		gomega.Expect(resp.Warnings).To(gomega.BeEmpty())
	})

	DescribeTable("denies a kubeconfig without an embedded credential",
		func(userFields string, want string) {
			resp := handle(validKubeconfigSpoke(), kubeconfigSecret(userKubeconfig(userFields)))
			gomega.Expect(resp.Allowed).To(gomega.BeFalse())
			gomega.Expect(resp.Result.Message).To(gomega.ContainSubstring("spec.credential.kubeconfig.secretRef"))
			gomega.Expect(resp.Result.Message).To(gomega.ContainSubstring(want))
			gomega.Expect(resp.Result.Message).NotTo(gomega.ContainSubstring("static-token"))
		},
		Entry("exec block naming a cloud helper",
			"    exec:\n      apiVersion: client.authentication.k8s.io/v1beta1\n      command: aws\n",
			`use credential type "credentialProvider" with provider "aws" instead`),
		Entry("exec block next to an embedded token",
			"    token: static-token\n    exec:\n      apiVersion: client.authentication.k8s.io/v1beta1\n      command: gke-gcloud-auth-plugin\n",
			`use credential type "credentialProvider" with provider "gcp" instead`),
		Entry("pasted EKS token", "    token: k8s-aws-v1.static-token\n", `with provider "aws" instead`),
		Entry("no credential", "    username: admin\n", "has no embedded token or client cert/key"),
	)

	Context("on update", func() {
		update := func(old, sc *v1beta1.SpokeCluster, objs ...client.Object) admission.Response {
			h := &ValidatingHandler{Decoder: decoder, Client: fake.NewClientBuilder().WithScheme(testScheme).WithObjects(objs...).Build()}
			req := newSpokeClusterRequest(sc, admissionv1.Update)
			raw, err := json.Marshal(old)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			req.OldObject = runtime.RawExtension{Raw: raw}
			return h.Handle(context.Background(), req)
		}
		execSecret := func() *corev1.Secret {
			return kubeconfigSecret(userKubeconfig("    exec:\n      apiVersion: client.authentication.k8s.io/v1beta1\n      command: aws\n"))
		}

		It("does not check again when the credential is unchanged, so a finalizer can be released", func() {
			old := validKubeconfigSpoke()
			old.Finalizers = []string{"spokecluster.core.oam.dev/finalizer"}
			resp := update(old, validKubeconfigSpoke(), execSecret())
			gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
		})

		// What an object stored with the removed aws arm reads back as once the CRD is
		// replaced: the arm is pruned, type aws is kept.
		storedAWSSpoke := func() *v1beta1.SpokeCluster {
			sc := validKubeconfigSpoke()
			sc.Spec.Credential = v1beta1.CredentialSpec{Type: v1beta1.CredentialType("aws")}
			sc.Finalizers = []string{"spokecluster.core.oam.dev/finalizer"}
			return sc
		}

		It("admits a metadata-only update of a stored object that no longer validates", func() {
			sc := storedAWSSpoke()
			sc.Finalizers = nil
			resp := update(storedAWSSpoke(), sc)
			gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
		})

		It("still validates a stored object that no longer validates when its spec changes", func() {
			sc := storedAWSSpoke()
			sc.Spec.ProbeIntervalSeconds = 60
			resp := update(storedAWSSpoke(), sc)
			gomega.Expect(resp.Allowed).To(gomega.BeFalse())
			gomega.Expect(resp.Result.Message).To(gomega.ContainSubstring("spec.credential.type"))
		})

		It("checks when the credential changes", func() {
			old := validKubeconfigSpoke()
			old.Spec.Credential.Kubeconfig.SecretRef.Name = "previous"
			resp := update(old, validKubeconfigSpoke(), execSecret())
			gomega.Expect(resp.Allowed).To(gomega.BeFalse())
			gomega.Expect(resp.Result.Message).To(gomega.ContainSubstring(`with provider "aws" instead`))
		})
	})

	It("admits with a warning when the Secret does not exist yet", func() {
		resp := handle(validKubeconfigSpoke())
		gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
		gomega.Expect(resp.Warnings).To(gomega.HaveLen(1))
		gomega.Expect(resp.Warnings[0]).To(gomega.ContainSubstring(`kubeconfig Secret vela-system/prod-us-east-1-kubeconfig does not exist yet`))
	})

	It("admits with a warning when the Secret has no data at the key", func() {
		secret := kubeconfigSecret(tokenKubeconfig)
		secret.Data = map[string][]byte{"other": []byte("x")}
		resp := handle(validKubeconfigSpoke(), secret)
		gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
		gomega.Expect(resp.Warnings).To(gomega.HaveLen(1))
		gomega.Expect(resp.Warnings[0]).To(gomega.ContainSubstring(`has no data at key "kubeconfig"`))
	})
})

var _ = Describe("MutatingHandler", func() {
	It("defaults secretRef.key and returns it as a JSON patch", func() {
		handler := &MutatingHandler{Decoder: decoder}

		sc := validKubeconfigSpoke()
		sc.Spec.Credential.Kubeconfig.SecretRef.Key = ""

		req := newSpokeClusterRequest(sc, admissionv1.Create)
		resp := handler.Handle(context.Background(), req)

		gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
		gomega.Expect(patchValue(resp.Patches, "/spec/credential/kubeconfig/secretRef/key")).To(gomega.Equal(credential.DefaultKubeconfigSecretKey))

		// mode, probe knobs, and deletionPolicy are left to the CRD schema
		// defaults, so the mutating webhook must not patch them.
		for _, p := range resp.Patches {
			gomega.Expect(p.Path).NotTo(gomega.BeElementOf(
				"/spec/mode", "/spec/probeIntervalSeconds", "/spec/probeTimeoutSeconds", "/spec/deletionPolicy"))
		}
	})

	It("returns no patch for a kubeconfig arm without secretRef", func() {
		handler := &MutatingHandler{Decoder: decoder}

		// A patch for secretRef.key would name a parent the request does not have, so
		// the apiserver could not apply it. With no patch, the schema reports the
		// missing secretRef itself.
		raw := []byte(`{"apiVersion":"core.oam.dev/v1beta1","kind":"SpokeCluster",` +
			`"metadata":{"name":"sc","namespace":"default"},` +
			`"spec":{"credential":{"type":"kubeconfig","kubeconfig":{}}}}`)
		req := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			Resource:  spokeClusterGVR,
			Operation: admissionv1.Create,
			Object:    runtime.RawExtension{Raw: raw},
		}}

		resp := handler.Handle(context.Background(), req)

		gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
		gomega.Expect(resp.Patches).To(gomega.BeEmpty())
	})

	It("preserves an explicitly set zero-value field instead of stripping it", func() {
		handler := &MutatingHandler{Decoder: decoder}

		// probeIntervalSeconds: 0 is explicitly set in the raw request. It is
		// invalid (schema minimum is 10) and must reach schema validation intact,
		// not be silently stripped by the mutating webhook (which would let schema
		// defaulting mask it). Built as raw JSON because the struct's omitempty tag
		// drops the zero before it could reach the handler.
		raw := []byte(`{"apiVersion":"core.oam.dev/v1beta1","kind":"SpokeCluster",` +
			`"metadata":{"name":"sc","namespace":"default"},` +
			`"spec":{"probeIntervalSeconds":0,"credential":{"type":"kubeconfig",` +
			`"kubeconfig":{"secretRef":{"name":"n"}}}}}`)
		req := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			Resource:  spokeClusterGVR,
			Operation: admissionv1.Create,
			Object:    runtime.RawExtension{Raw: raw},
		}}

		resp := handler.Handle(context.Background(), req)

		gomega.Expect(resp.Allowed).To(gomega.BeTrue(), "response: %+v", resp.Result)
		// The key is still defaulted...
		gomega.Expect(patchValue(resp.Patches, "/spec/credential/kubeconfig/secretRef/key")).To(gomega.Equal(credential.DefaultKubeconfigSecretKey))
		// ...but probeIntervalSeconds is never touched, so the explicit 0 survives
		// for the apiserver's schema minimum to reject.
		for _, p := range resp.Patches {
			gomega.Expect(p.Path).NotTo(gomega.Equal("/spec/probeIntervalSeconds"),
				"mutating webhook must not strip an explicitly set probeIntervalSeconds")
		}
	})
})
