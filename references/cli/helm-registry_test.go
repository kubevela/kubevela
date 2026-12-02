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
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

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

	It("reports a registry that does not exist on delete", func() {
		_, err := run("", "registry", "delete", "nope")
		Expect(err).To(MatchError(ContainSubstring(`helm registry "nope" not found`)))
	})
})
