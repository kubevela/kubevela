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

package helm

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type ownerCtxKey struct{}

// A release Secret's owner is looked up on the render's context, so a cancelled render stops it.
func TestReleaseOwnersAreLookedUpOnTheCallersContext(t *testing.T) {
	ns := "rel-ns"
	secret := func() *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Name: "sh.helm.release.v1.r.v1", Namespace: ns,
			Labels: map[string]string{"owner": "helm", "name": "r",
				"app.oam.dev/name": "other", "app.oam.dev/namespace": ns, "app.oam.dev/component": "db"},
		}}
	}
	velaCtx := &ContextParams{AppName: "app", AppNamespace: ns, Name: "comp"}
	ctx := context.WithValue(context.Background(), ownerCtxKey{}, "render")

	for name, call := range map[string]func(p *Provider){
		"label":  func(p *Provider) { p.labelReleaseSecrets(ctx, ns, "r", velaCtx) },
		"delete": func(p *Provider) { _ = p.deleteReleaseSecretsDirect(ctx, ns, "r", velaCtx) },
	} {
		t.Run(name, func(t *testing.T) {
			p, _ := providerWithFakeClientset(secret())
			var got []any
			p.ownerAppExists = func(c context.Context, _, _ string) (bool, error) {
				got = append(got, c.Value(ownerCtxKey{}))
				return true, nil
			}
			call(p)
			require.NotEmpty(t, got, "the owner was looked up")
			for _, v := range got {
				require.Equal(t, "render", v)
			}
		})
	}
}
