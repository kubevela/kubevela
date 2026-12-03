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

package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/helmregistry"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

var _ = Describe("vela helm registry", func() {
	var (
		ctx  context.Context
		cli  client.Client
		args common.Args
	)

	run := func(stdin string, argv ...string) (string, error) {
		cmd := NewHelmCommand(args, "7", cmdutil.IOStreams{})
		out := &bytes.Buffer{}
		cmd.SetOut(out)
		cmd.SetErr(out)
		cmd.SetIn(strings.NewReader(stdin))
		cmd.SetArgs(argv)
		cmd.SetContext(ctx)
		err := cmd.Execute()
		return out.String(), err
	}
	secret := func(name string) (*corev1.Secret, error) {
		s := &corev1.Secret{}
		return s, cli.Get(ctx, client.ObjectKey{Namespace: types.DefaultKubeVelaNS, Name: name}, s)
	}

	BeforeEach(func() {
		ctx = context.Background()
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		cli = fake.NewClientBuilder().WithScheme(scheme).Build()
		args = common.Args{}
		args.SetClient(cli)
	})

	Context("with an entry that cannot be read", func() {
		BeforeEach(func() {
			_, err := run("", "registry", "add", "zot", "oci://zot.local:5000/charts", "--username", "u", "--password", "p", "--all-namespaces")
			Expect(err).NotTo(HaveOccurred())
			cm := &corev1.ConfigMap{}
			Expect(cli.Get(ctx, client.ObjectKey{Namespace: types.DefaultKubeVelaNS, Name: helmregistry.ConfigMapName}, cm)).To(Succeed())
			cm.Data["broken"] = "{"
			Expect(cli.Update(ctx, cm)).To(Succeed())
		})

		It("lists the other registries and names the broken one", func() {
			out, err := run("", "registry", "list")
			Expect(err).To(MatchError(ContainSubstring(`helm registry "broken"`)))
			Expect(out).To(ContainSubstring("oci://zot.local:5000/charts"))
		})

		It("still adds and deletes other registries", func() {
			_, err := run("", "registry", "add", "jfrog", "oci://acme.jfrog.io/helm", "--username", "u", "--password", "p", "--namespaces", "team-a")
			Expect(err).NotTo(HaveOccurred())
			_, err = run("", "registry", "delete", "zot")
			Expect(err).NotTo(HaveOccurred())
			_, err = helmregistry.Get(ctx, cli, "zot")
			Expect(err).To(MatchError(ContainSubstring(`helm registry "zot" not found`)))
			_, err = secret("helm-registry-zot")
			Expect(err).NotTo(HaveOccurred(), "kept while the unreadable entry might reference it")
		})

		It("deletes the broken entry", func() {
			out, err := run("", "registry", "delete", "broken")
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(ContainSubstring("Helm registry broken deleted"))
			registries, err := helmregistry.List(ctx, cli)
			Expect(err).NotTo(HaveOccurred())
			Expect(registries).To(HaveLen(1))
		})

		It("replaces the broken entry when it is added again", func() {
			_, err := run("", "registry", "add", "broken", "oci://fixed.example.com/charts", "--username", "u", "--password", "p", "--all-namespaces")
			Expect(err).NotTo(HaveOccurred())
			r, err := helmregistry.Get(ctx, cli, "broken")
			Expect(err).NotTo(HaveOccurred())
			Expect(r.URL).To(Equal("oci://fixed.example.com/charts"))
		})

		It("keeps a Secret that the broken entry might still use", func() {
			Expect(cli.Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: types.DefaultKubeVelaNS, Name: "helm-registry-other", Labels: map[string]string{helmRegistryOwnerLabel: "other"}},
			})).To(Succeed())
			Expect(cleanupOwnedSecret(ctx, cli, "other", "helm-registry-other", "other")).To(Succeed())
			_, err := secret("helm-registry-other")
			Expect(err).NotTo(HaveOccurred(), "the unreadable entry could reference it")
		})
	})

	It("adds a registry with a password from stdin, creating an owned Secret", func() {
		out, err := run("s3cret\n", "registry", "add", "jfrog", "oci://acme.jfrog.io/helm",
			"--username", "ci", "--password-stdin", "--namespaces", "team-a,team-b")
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring("Helm registry jfrog added for team-a,team-b"))

		r, err := helmregistry.Get(ctx, cli, "jfrog")
		Expect(err).NotTo(HaveOccurred())
		Expect(*r).To(Equal(helmregistry.Registry{
			Name: "jfrog", URL: "oci://acme.jfrog.io/helm", Secret: "helm-registry-jfrog",
			Namespaces: []string{"team-a", "team-b"},
		}))
		s, err := secret("helm-registry-jfrog")
		Expect(err).NotTo(HaveOccurred())
		Expect(s.Type).To(Equal(corev1.SecretTypeOpaque))
		Expect(s.Labels).To(HaveKeyWithValue(helmRegistryOwnerLabel, "jfrog"))
		Expect(s.StringData).To(Equal(map[string]string{"username": "ci", "password": "s3cret"}))
	})

	It("writes the TLS and plain HTTP options into the Secret", func() {
		_, err := run("", "registry", "add", "zot", "oci://zot.local:5000/charts",
			"--username", "u", "--password", "p", "--all-namespaces", "--plain-http", "--insecure-skip-tls-verify")
		Expect(err).NotTo(HaveOccurred())
		s, err := secret("helm-registry-zot")
		Expect(err).NotTo(HaveOccurred())
		Expect(s.StringData).To(HaveKeyWithValue("insecurePlainHTTP", "true"))
		Expect(s.StringData).To(HaveKeyWithValue("insecureSkipTLS", "true"))
	})

	It("replaces a registry and its owned Secret on re-add", func() {
		_, err := run("", "registry", "add", "jfrog", "oci://acme.jfrog.io/helm", "--username", "u", "--password", "old", "--all-namespaces")
		Expect(err).NotTo(HaveOccurred())
		_, err = run("", "registry", "add", "jfrog", "oci://acme.jfrog.io/helm2", "--username", "u", "--password", "new", "--namespaces", "team-a")
		Expect(err).NotTo(HaveOccurred())
		r, err := helmregistry.Get(ctx, cli, "jfrog")
		Expect(err).NotTo(HaveOccurred())
		Expect(r.URL).To(Equal("oci://acme.jfrog.io/helm2"))
		s, err := secret("helm-registry-jfrog")
		Expect(err).NotTo(HaveOccurred())
		Expect(s.StringData).To(HaveKeyWithValue("password", "new"))
	})

	It("uses an existing Secret and never deletes it", func() {
		Expect(cli.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: types.DefaultKubeVelaNS, Name: "my-creds"},
			Type:       corev1.SecretTypeDockerConfigJson,
			Data:       map[string][]byte{".dockerconfigjson": []byte(`{"auths":{}}`)},
		})).To(Succeed())
		_, err := run("", "registry", "add", "charts", "https://charts.example.com", "--secret", "my-creds", "--all-namespaces")
		Expect(err).NotTo(HaveOccurred())

		out, err := run("", "registry", "list")
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(MatchRegexp(`charts\s+https://charts.example.com\s+\*\s+my-creds`))

		out, err = run("", "registry", "delete", "charts")
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring("Helm registry charts deleted"))
		_, err = secret("my-creds")
		Expect(err).NotTo(HaveOccurred(), "a Secret the user created must survive delete")
		_, err = helmregistry.Get(ctx, cli, "charts")
		Expect(err).To(HaveOccurred())
	})

	It("deletes the Secret it created", func() {
		_, err := run("", "registry", "add", "jfrog", "oci://acme.jfrog.io/helm", "--username", "u", "--password", "p", "--all-namespaces")
		Expect(err).NotTo(HaveOccurred())
		_, err = run("", "registry", "delete", "jfrog")
		Expect(err).NotTo(HaveOccurred())
		_, err = secret("helm-registry-jfrog")
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})

	It("refuses to take over a Secret it did not create", func() {
		Expect(cli.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: types.DefaultKubeVelaNS, Name: "helm-registry-jfrog"},
		})).To(Succeed())
		_, err := run("", "registry", "add", "jfrog", "oci://acme.jfrog.io/helm", "--username", "u", "--password", "p", "--all-namespaces")
		Expect(err).To(MatchError(ContainSubstring("was not created for Helm registry")))
	})

	DescribeTable("rejects",
		func(msg string, argv ...string) {
			_, err := run("", append([]string{"registry", "add"}, argv...)...)
			Expect(err).To(MatchError(ContainSubstring(msg)))
			registries, listErr := helmregistry.List(ctx, cli)
			Expect(listErr).NotTo(HaveOccurred())
			Expect(registries).To(BeEmpty(), "nothing is stored when add fails")
		},
		Entry("no namespace scope", "--namespaces ns1,ns2 or --all-namespaces",
			"jfrog", "oci://acme.jfrog.io/helm", "--username", "u", "--password", "p"),
		Entry("both scopes", "cannot be used together",
			"jfrog", "oci://acme.jfrog.io/helm", "--username", "u", "--password", "p", "--all-namespaces", "--namespaces", "a"),
		Entry("no credentials", "pass --username with --password",
			"jfrog", "oci://acme.jfrog.io/helm", "--all-namespaces"),
		Entry("a secret and a username", "--secret cannot be used with",
			"jfrog", "oci://acme.jfrog.io/helm", "--secret", "s", "--username", "u", "--all-namespaces"),
		Entry("TLS options with a user Secret", "set them in your Secret instead",
			"jfrog", "oci://acme.jfrog.io/helm", "--secret", "s", "--plain-http", "--all-namespaces"),
		Entry("a Secret that does not exist", "reading Secret",
			"jfrog", "oci://acme.jfrog.io/helm", "--secret", "missing", "--all-namespaces"),
		Entry("an unsupported URL", "must use oci://",
			"jfrog", "ftp://acme.jfrog.io/helm", "--username", "u", "--password", "p", "--all-namespaces"),
		Entry("a bad name", "invalid registry name",
			"Bad_Name", "oci://acme.jfrog.io/helm", "--username", "u", "--password", "p", "--all-namespaces"),
		Entry("a missing URL", "must specify the registry name and URL", "jfrog"),
	)

	It("refuses an empty password from stdin and an empty name on delete", func() {
		_, err := run("\n", "registry", "add", "jfrog", "oci://acme.jfrog.io/helm", "--username", "u", "--password-stdin", "--all-namespaces")
		Expect(err).To(MatchError(ContainSubstring("password read from stdin is empty")))
		_, err = run("", "registry", "delete", " ")
		Expect(err).To(MatchError(ContainSubstring("must specify the registry name")))
	})

	Context("when the API server fails", func() {
		boom := errors.New("boom")
		useClient := func(funcs interceptor.Funcs, objs ...client.Object) {
			scheme := runtime.NewScheme()
			Expect(corev1.AddToScheme(scheme)).To(Succeed())
			cli = fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithInterceptorFuncs(funcs).Build()
			args = common.Args{}
			args.SetClient(cli)
		}
		isSecret := func(obj client.Object) bool { _, ok := obj.(*corev1.Secret); return ok }
		isConfigMap := func(obj client.Object) bool { _, ok := obj.(*corev1.ConfigMap); return ok }

		It("reports a failed Secret read on add", func() {
			useClient(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if isSecret(obj) {
					return boom
				}
				return c.Get(ctx, key, obj, opts...)
			}})
			_, err := run("", "registry", "add", "jfrog", "oci://acme.jfrog.io/helm", "--username", "u", "--password", "p", "--all-namespaces")
			Expect(err).To(MatchError(boom))
		})

		It("reports a failed registry write on add", func() {
			useClient(interceptor.Funcs{Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if isConfigMap(obj) {
					return boom
				}
				return c.Create(ctx, obj, opts...)
			}})
			_, err := run("", "registry", "add", "jfrog", "oci://acme.jfrog.io/helm", "--username", "u", "--password", "p", "--all-namespaces")
			Expect(err).To(MatchError(boom))
		})

		It("reports a failed list", func() {
			useClient(interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
				return boom
			}})
			_, err := run("", "registry", "list")
			Expect(err).To(MatchError(ContainSubstring("boom")))
		})

		It("reports a failed Secret read or delete on delete", func() {
			cm := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Namespace: types.DefaultKubeVelaNS, Name: helmregistry.ConfigMapName},
				Data:       map[string]string{"jfrog": `{"url":"oci://acme.jfrog.io/helm","secret":"helm-registry-jfrog","namespaces":["*"]}`},
			}
			owned := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
				Namespace: types.DefaultKubeVelaNS, Name: "helm-registry-jfrog",
				Labels: map[string]string{helmRegistryOwnerLabel: "jfrog"},
			}}
			useClient(interceptor.Funcs{Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
				return boom
			}}, cm.DeepCopy(), owned)
			_, err := run("", "registry", "delete", "jfrog")
			Expect(err).To(MatchError(ContainSubstring("deleting credentials Secret")))

			useClient(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if isSecret(obj) {
					return boom
				}
				return c.Get(ctx, key, obj, opts...)
			}}, cm.DeepCopy())
			_, err = run("", "registry", "delete", "jfrog")
			Expect(err).To(MatchError(boom))
		})
	})

	It("refuses --secret pointing at a Secret another registry owns", func() {
		_, err := run("", "registry", "add", "a", "oci://a.example.com", "--username", "u", "--password", "p", "--all-namespaces")
		Expect(err).NotTo(HaveOccurred())
		_, err = run("", "registry", "add", "b", "oci://b.example.com", "--secret", "helm-registry-a", "--all-namespaces")
		Expect(err).To(MatchError(ContainSubstring(`belongs to Helm registry "a"`)))
	})

	It("keeps a Secret that another registry still references", func() {
		Expect(cli.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Namespace: types.DefaultKubeVelaNS, Name: "helm-registry-a", Labels: map[string]string{helmRegistryOwnerLabel: "a"},
		}})).To(Succeed())
		for _, r := range []helmregistry.Registry{
			{Name: "a", URL: "oci://a.example.com", Secret: "helm-registry-a", Namespaces: []string{"*"}},
			{Name: "b", URL: "oci://b.example.com", Secret: "helm-registry-a", Namespaces: []string{"*"}},
		} {
			Expect(helmregistry.Put(ctx, cli, r)).To(Succeed())
		}
		_, err := run("", "registry", "delete", "a")
		Expect(err).NotTo(HaveOccurred())
		_, err = secret("helm-registry-a")
		Expect(err).NotTo(HaveOccurred(), "registry b still uses it")
	})

	It("removes the old owned Secret when a registry switches to --secret", func() {
		_, err := run("", "registry", "add", "a", "oci://a.example.com", "--username", "u", "--password", "p", "--all-namespaces")
		Expect(err).NotTo(HaveOccurred())
		Expect(cli.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: types.DefaultKubeVelaNS, Name: "mine"}})).To(Succeed())
		_, err = run("", "registry", "add", "a", "oci://a.example.com", "--secret", "mine", "--all-namespaces")
		Expect(err).NotTo(HaveOccurred())
		_, err = secret("helm-registry-a")
		Expect(apierrors.IsNotFound(err)).To(BeTrue(), "the Secret the command created is no longer used")
	})

	It("can retry a delete whose Secret cleanup failed", func() {
		_, err := run("", "registry", "add", "a", "oci://a.example.com", "--username", "u", "--password", "p", "--all-namespaces")
		Expect(err).NotTo(HaveOccurred())
		failOnce := true
		wrapped := interceptor.NewClient(cli.(client.WithWatch), interceptor.Funcs{Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if failOnce {
				failOnce = false
				return errors.New("boom")
			}
			return c.Delete(ctx, obj, opts...)
		}})
		args = common.Args{}
		args.SetClient(wrapped)
		_, err = run("", "registry", "delete", "a")
		Expect(err).To(HaveOccurred())
		_, err = run("", "registry", "delete", "a")
		Expect(err).NotTo(HaveOccurred(), "the registry is still there to retry")
		_, err = secret("helm-registry-a")
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})

	It("uses the IOStreams it is given", func() {
		in := strings.NewReader("s3cret\n")
		out := &bytes.Buffer{}
		cmd := NewHelmCommand(args, "7", cmdutil.IOStreams{In: in, Out: out, ErrOut: out})
		cmd.SetArgs([]string{"registry", "add", "a", "oci://a.example.com", "--username", "u", "--password-stdin", "--all-namespaces"})
		cmd.SetContext(ctx)
		Expect(cmd.Execute()).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Helm registry a added"))
	})

	It("stops when the previous registry cannot be read, instead of losing track of its Secret", func() {
		_, err := run("", "registry", "add", "a", "oci://a.example.com", "--username", "u", "--password", "p", "--all-namespaces")
		Expect(err).NotTo(HaveOccurred())
		Expect(cli.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: types.DefaultKubeVelaNS, Name: "mine"}})).To(Succeed())
		reads := 0
		wrapped := interceptor.NewClient(cli.(client.WithWatch), interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*corev1.ConfigMap); ok {
				reads++
				if reads == 1 {
					return errors.New("transient")
				}
			}
			return c.Get(ctx, key, obj, opts...)
		}})
		args = common.Args{}
		args.SetClient(wrapped)
		_, err = run("", "registry", "add", "a", "oci://a.example.com", "--secret", "mine", "--all-namespaces")
		Expect(err).To(MatchError(ContainSubstring("transient")))
		r, err := helmregistry.Get(ctx, cli, "a")
		Expect(err).NotTo(HaveOccurred())
		Expect(r.Secret).To(Equal("helm-registry-a"), "nothing was replaced")
	})

	It("does not rotate the Secret when the previous registry cannot be read", func() {
		_, err := run("", "registry", "add", "a", "oci://a.example.com", "--username", "u", "--password", "old", "--all-namespaces")
		Expect(err).NotTo(HaveOccurred())
		wrapped := interceptor.NewClient(cli.(client.WithWatch), interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*corev1.ConfigMap); ok {
				return errors.New("transient")
			}
			return c.Get(ctx, key, obj, opts...)
		}})
		args = common.Args{}
		args.SetClient(wrapped)
		_, err = run("", "registry", "add", "a", "oci://a.example.com", "--username", "u", "--password", "new", "--all-namespaces")
		Expect(err).To(MatchError(ContainSubstring("transient")))
		s, err := secret("helm-registry-a")
		Expect(err).NotTo(HaveOccurred())
		Expect(s.StringData).To(HaveKeyWithValue("password", "old"), "the Secret the registry uses is unchanged")
	})

	It("keeps a Secret the registry references again after a concurrent re-add", func() {
		Expect(cli.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Namespace: types.DefaultKubeVelaNS, Name: "helm-registry-a", Labels: map[string]string{helmRegistryOwnerLabel: "a"},
		}})).To(Succeed())
		// The current registry a references its owned Secret: a slower add that
		// saw an older value must not delete it.
		Expect(helmregistry.Put(ctx, cli, helmregistry.Registry{Name: "a", URL: "oci://a.example.com", Secret: "helm-registry-a", Namespaces: []string{"*"}})).To(Succeed())
		Expect(cleanupOwnedSecret(ctx, cli, "a", "helm-registry-a", "")).To(Succeed())
		_, err := secret("helm-registry-a")
		Expect(err).NotTo(HaveOccurred())
	})

	It("reports a registry that does not exist on delete", func() {
		_, err := run("", "registry", "delete", "nope")
		Expect(err).To(MatchError(ContainSubstring(`helm registry "nope" not found`)))
	})
})
