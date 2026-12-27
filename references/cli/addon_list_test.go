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
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	common2 "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// An addon has one row per place it can come from, whatever its registry is called.
func TestListAddonsShowsAnEnabledAddonOnce(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/index.yaml") {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`apiVersion: v1
entries:
  fluxcd:
    - name: fluxcd
      urls:
        - fluxcd-1.0.0.tgz
      version: 1.0.0
generated: "0001-01-01T00:00:00Z"
`))
	}))
	defer server.Close()

	for _, tc := range []struct {
		name, registry, installedFrom string
		apps, want                    []string
	}{
		{"enabled from a registry", "custom", "custom", []string{"addon-fluxcd"}, []string{"fluxcd custom enabled (1.0.0)"}},
		{"enabled from a registry named local", "local", "local", []string{"addon-fluxcd"}, []string{"fluxcd local enabled (1.0.0)"}},
		{"enabled from a folder", "custom", "local", []string{"addon-fluxcd"}, []string{"fluxcd local enabled", "fluxcd custom -"}},
		{"enabled from a folder with Applications of its own", "custom", "local", []string{"addon-fluxcd", "crate-fluxcd", "fluxcd-extra", "fluxcd"},
			[]string{"fluxcd local enabled", "fluxcd custom -"}},
		{"enabled from a folder by KubeVela 1.1", "custom", "local", []string{"fluxcd"}, []string{"fluxcd local enabled", "fluxcd custom -"}},
		{"disabled, its crate left behind", "custom", "local", []string{"crate-fluxcd"}, []string{"fluxcd custom -"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			builder := fake.NewClientBuilder().WithScheme(common.Scheme)
			for _, name := range tc.apps {
				builder.WithObjects(&v1beta1.Application{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: types.DefaultKubeVelaNS, Labels: map[string]string{
						oam.LabelAddonName: "fluxcd", oam.LabelAddonVersion: "1.0.0", oam.LabelAddonRegistry: tc.installedFrom,
					}},
					Status: common2.AppStatus{Phase: common2.ApplicationRunning},
				})
			}
			clt := builder.Build()
			require.NoError(t, pkgaddon.NewRegistryDataStore(clt).AddRegistry(ctx,
				pkgaddon.Registry{Name: tc.registry, Helm: &pkgaddon.HelmSource{URL: server.URL}}))

			table, err := listAddons(ctx, clt, "")
			require.NoError(t, err)
			var got []string
			for _, row := range table.Rows[1:] {
				got = append(got, fmt.Sprintf("%v %v %v", row.Cells[0].Data, row.Cells[1].Data, row.Cells[4].Data))
			}
			assert.Equal(t, tc.want, got)
		})
	}
}
