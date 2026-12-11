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
	. "github.com/onsi/ginkgo/v2"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

var _ = It("ProviderRefForProviderArm", func() {
	t := GinkgoT()
	ref, err := ProviderRefFor(v1beta1.CredentialSpec{
		Type: v1beta1.CredentialTypeCredentialProvider,
		CredentialProvider: &v1beta1.CredentialProviderCredential{
			Name: "test",
			// Unsorted, spaced, with a number and the characters json.Marshal escapes.
			Config: &runtime.RawExtension{Raw: []byte(`{ "z": 1, "a": {"n": 10000000000000001, "b": "<x&y>"} }`)},
		},
	})
	require.NoError(t, err)
	require.Equal(t, "test", ref.Name)
	// Byte for byte what cluster-gateway's schema.Canonicalize (json.Marshal) writes.
	require.Equal(t, `{"a":{"b":"\u003cx\u0026y\u003e","n":10000000000000001},"z":1}`, string(ref.Config))
})

// The vectors of cluster-gateway's schema.Canonicalize tests: both sides must write the
// same bytes for the same config, or the schema check differs between them.
var _ = It("ProviderRefForMatchesClusterGatewayCanonicalVectors", func() {
	t := GinkgoT()
	vectors := map[string]string{
		`{"b":1,"a":{"d":2,"c":3}}`:                          `{"a":{"c":3,"d":2},"b":1}`,
		"{ \"b\" : 1,\n  \"a\" : { \"d\": 2, \"c\": 3 } }\n": `{"a":{"c":3,"d":2},"b":1}`,
		`{"n":123456789012345678901}`:                        `{"n":123456789012345678901}`,
	}
	for in, want := range vectors {
		ref, err := ProviderRefFor(v1beta1.CredentialSpec{
			Type: v1beta1.CredentialTypeCredentialProvider,
			CredentialProvider: &v1beta1.CredentialProviderCredential{
				Name:   "test",
				Config: &runtime.RawExtension{Raw: []byte(in)},
			},
		})
		require.NoError(t, err, in)
		require.Equal(t, want, string(ref.Config), in)
	}
})

var _ = It("ProviderRefForNoConfigIsEmptyObject", func() {
	t := GinkgoT()
	ref, err := ProviderRefFor(v1beta1.CredentialSpec{
		Type:               v1beta1.CredentialTypeCredentialProvider,
		CredentialProvider: &v1beta1.CredentialProviderCredential{Name: "aws"},
	})
	require.NoError(t, err)
	require.Equal(t, "{}", string(ref.Config))
})

var _ = It("ProviderRefForKubeconfigType", func() {
	t := GinkgoT()
	ref, err := ProviderRefFor(v1beta1.CredentialSpec{Type: v1beta1.CredentialTypeKubeconfig})
	require.NoError(t, err)
	require.Nil(t, ref)
})

var _ = It("ProviderRefForRejectsBadInput", func() {
	t := GinkgoT()
	arm := func(raw string) *v1beta1.CredentialProviderCredential {
		return &v1beta1.CredentialProviderCredential{Name: "aws", Config: &runtime.RawExtension{Raw: []byte(raw)}}
	}
	cases := map[string]v1beta1.CredentialSpec{
		"missing provider arm": {Type: v1beta1.CredentialTypeCredentialProvider},
		"empty name": {Type: v1beta1.CredentialTypeCredentialProvider,
			CredentialProvider: &v1beta1.CredentialProviderCredential{Config: &runtime.RawExtension{Raw: []byte(`{}`)}}},
		"config is null":     {Type: v1beta1.CredentialTypeCredentialProvider, CredentialProvider: arm(`null`)},
		"config is a list":   {Type: v1beta1.CredentialTypeCredentialProvider, CredentialProvider: arm(`[1]`)},
		"config is a string": {Type: v1beta1.CredentialTypeCredentialProvider, CredentialProvider: arm(`"x"`)},
		// dec.More() is false before a closing bracket, so these slipped past the old check.
		"trailing brace":            {Type: v1beta1.CredentialTypeCredentialProvider, CredentialProvider: arm(`{"a":1}}`)},
		"trailing bracket":          {Type: v1beta1.CredentialTypeCredentialProvider, CredentialProvider: arm(`{"a":1}]`)},
		"second object after brace": {Type: v1beta1.CredentialTypeCredentialProvider, CredentialProvider: arm(`{"a":1}}{"b":2}`)},
		"second object":             {Type: v1beta1.CredentialTypeCredentialProvider, CredentialProvider: arm(`{"a":1} {"b":2}`)},
	}
	for name, cred := range cases {
		By(name, func() {
			ref, err := ProviderRefFor(cred)
			require.Error(t, err)
			require.Nil(t, ref)
		})
	}
})

var _ = It("ProviderNameForDisplay", func() {
	t := GinkgoT()
	require.Equal(t, "kubeconfig", ProviderName(v1beta1.CredentialSpec{Type: v1beta1.CredentialTypeKubeconfig}))
	require.Equal(t, "aws", ProviderName(v1beta1.CredentialSpec{
		Type:               v1beta1.CredentialTypeCredentialProvider,
		CredentialProvider: &v1beta1.CredentialProviderCredential{Name: "aws"},
	}))
})
