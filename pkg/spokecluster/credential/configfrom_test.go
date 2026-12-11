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

package credential

import (
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

func configFromSpoke(inline string, sources ...v1beta1.ConfigSource) *v1beta1.SpokeCluster {
	p := &v1beta1.CredentialProviderCredential{Name: "aws", ConfigFrom: sources}
	if inline != "" {
		p.Config = &runtime.RawExtension{Raw: []byte(inline)}
	}
	return &v1beta1.SpokeCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "spoke", Namespace: "team-a"},
		Spec: v1beta1.SpokeClusterSpec{Credential: v1beta1.CredentialSpec{
			Type:               v1beta1.CredentialTypeCredentialProvider,
			CredentialProvider: p,
		}},
	}
}

func cmRef(name, key string) v1beta1.ConfigSource {
	return v1beta1.ConfigSource{ConfigMapRef: &v1beta1.ConfigKeyRef{Name: name, Key: key}}
}

func secretRef(name, key string) v1beta1.ConfigSource {
	return v1beta1.ConfigSource{SecretRef: &v1beta1.ConfigKeyRef{Name: name, Key: key}}
}

func configMap(namespace, name string, data map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}, Data: data}
}

func configSecret(namespace, name string, data map[string]string) *corev1.Secret {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}, Data: map[string][]byte{}}
	for k, v := range data {
		s.Data[k] = []byte(v)
	}
	return s
}

func readerWith(objs ...client.Object) client.Reader {
	return fake.NewClientBuilder().WithObjects(objs...).Build()
}

var _ = It("MergedConfigMergesInOrderThenInline", func() {
	t := GinkgoT()
	reader := readerWith(
		configMap("team-a", "account", map[string]string{
			// YAML, with a nested object and a list.
			"config": "region: us-east-1\nroleArn: arn:aws:iam::1:role/a\ntags:\n  team: a\n  env: dev\nzones: [a, b]\n",
		}),
		configSecret("team-a", "shared", map[string]string{
			"settings": `{"region":"us-west-2","tags":{"env":"prod"},"zones":["c"],"n":10000000000000001}`,
		}),
	)
	sc := configFromSpoke(`{"clusterName":"c1","tags":{"owner":"x&y"}}`,
		cmRef("account", "config"), secretRef("shared", "settings"))

	got, err := MergedConfig(context.Background(), reader, sc)
	require.NoError(t, err)
	require.Equal(t,
		`{"clusterName":"c1","n":10000000000000001,"region":"us-west-2","roleArn":"arn:aws:iam::1:role/a",`+
			`"tags":{"env":"prod","owner":"x\u0026y","team":"a"},"zones":["c"]}`,
		string(got))
})

var _ = It("MergedConfigInlineWinsAndReplacesObjectWithScalar", func() {
	t := GinkgoT()
	reader := readerWith(configMap("team-a", "account", map[string]string{"config": `{"a":{"b":1},"c":1}`}))
	sc := configFromSpoke(`{"a":"flat","c":2}`, cmRef("account", "config"))

	got, err := MergedConfig(context.Background(), reader, sc)
	require.NoError(t, err)
	require.Equal(t, `{"a":"flat","c":2}`, string(got))
})

var _ = It("MergedConfigDefaultsKeyAndAllowsNoInline", func() {
	t := GinkgoT()
	reader := readerWith(configMap("team-a", "account", map[string]string{"config": `{"region":"eu-west-1"}`}))
	sc := configFromSpoke("", cmRef("account", ""))

	got, err := MergedConfig(context.Background(), reader, sc)
	require.NoError(t, err)
	require.Equal(t, `{"region":"eu-west-1"}`, string(got))
})

var _ = It("MergedConfigWithoutConfigFromIsCanonicalInline", func() {
	t := GinkgoT()
	got, err := MergedConfig(context.Background(), readerWith(), configFromSpoke(`{ "b": 1, "a": 2 }`))
	require.NoError(t, err)
	require.Equal(t, `{"a":2,"b":1}`, string(got))
})

var _ = It("MergedConfigReportsMissingObjectOrKey", func() {
	t := GinkgoT()
	reader := readerWith(
		configMap("team-a", "account", map[string]string{"config": `{}`}),
		// Same name in another namespace: a reference never reaches it.
		configSecret("other", "shared", map[string]string{"config": `{}`}),
	)
	cases := map[string]struct {
		src  v1beta1.ConfigSource
		want ConfigRefNotFoundError
		msg  string
	}{
		"missing ConfigMap": {cmRef("nope", "config"),
			ConfigRefNotFoundError{Kind: "ConfigMap", Namespace: "team-a", Name: "nope", Key: "config"},
			`ConfigMap team-a/nope not found`},
		"missing key": {cmRef("account", "other"),
			ConfigRefNotFoundError{Kind: "ConfigMap", Namespace: "team-a", Name: "account", Key: "other", KeyMissing: true},
			`ConfigMap team-a/account has no key "other"`},
		"Secret only in another namespace": {secretRef("shared", "config"),
			ConfigRefNotFoundError{Kind: "Secret", Namespace: "team-a", Name: "shared", Key: "config"},
			`Secret team-a/shared not found`},
	}
	for name, tc := range cases {
		By(name, func() {
			_, err := MergedConfig(context.Background(), reader, configFromSpoke("", tc.src))
			var notFound *ConfigRefNotFoundError
			require.True(t, errors.As(err, &notFound), "got %v", err)
			require.Equal(t, tc.want, *notFound)
			require.Equal(t, tc.msg, err.Error())
		})
	}
})

var _ = It("MergedConfigRejectsAValueThatIsNotAnObject", func() {
	t := GinkgoT()
	const secretValue = "s3cr3t-value"
	reader := readerWith(configSecret("team-a", "shared", map[string]string{"config": secretValue + ": [unclosed"}),
		configMap("team-a", "list", map[string]string{"config": `[1,2]`}))
	for _, src := range []v1beta1.ConfigSource{secretRef("shared", "config"), cmRef("list", "config")} {
		_, err := MergedConfig(context.Background(), reader, configFromSpoke("", src))
		require.Error(t, err)
		var notFound *ConfigRefNotFoundError
		require.False(t, errors.As(err, &notFound))
		var invalid *ConfigValueError
		require.True(t, errors.As(err, &invalid), "a value that is not an object is a ConfigValueError")
		require.NotContains(t, err.Error(), secretValue, "a parse error must not echo the value")
	}
})

var _ = It("MergedConfigRejectsMultiDocumentYAML", func() {
	t := GinkgoT()
	reader := readerWith(
		configMap("team-a", "multi", map[string]string{"config": "a: 1\n---\nb: 2\n"}),
		// A leading separator, a comment-only document and a trailing separator are not extra documents.
		configMap("team-a", "framed", map[string]string{"config": "# header\n---\na: 1\n---\n"}),
	)
	_, err := MergedConfig(context.Background(), reader, configFromSpoke("", cmRef("multi", "config")))
	require.Error(t, err)
	require.Contains(t, err.Error(), "must hold a JSON or YAML object")

	got, err := MergedConfig(context.Background(), reader, configFromSpoke("", cmRef("framed", "config")))
	require.NoError(t, err)
	require.Equal(t, `{"a":1}`, string(got))
})
