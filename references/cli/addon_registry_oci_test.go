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
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

func TestAddOCIRegistryWithUnverifiedGHCRCatalog(t *testing.T) {
	const (
		registryName = "ghcr-test"
		endpoint     = "oci://ghcr.io/example-owner/addons"
		warning      = "catalog access could not be verified"
	)
	unverified := fmt.Errorf("GHCR denied access: %w", pkgaddon.ErrGHCRCatalogUnverified)
	credentialFailure := errors.New("registry credentials rejected")
	transportFailure := errors.New("registry connection timed out")
	saveFailure := errors.New("registry could not be saved")
	for _, tc := range []struct {
		name        string
		flags       []string
		listErr     error
		saveErr     error
		wantErr     error
		wantHint    bool
		wantWarning bool
	}{
		{
			name:     "unverified registry fails by default",
			listErr:  unverified,
			wantErr:  pkgaddon.ErrGHCRCatalogUnverified,
			wantHint: true,
		},
		{
			name:        "opt-in saves an unverified registry and warns",
			flags:       []string{"--allow-unverified"},
			listErr:     unverified,
			wantWarning: true,
		},
		{
			name:    "opt-in does not warn when saving fails",
			flags:   []string{"--allow-unverified"},
			listErr: unverified,
			saveErr: saveFailure,
			wantErr: saveFailure,
		},
		{
			name:    "opt-in preserves failures with explicit credentials",
			flags:   []string{"--allow-unverified", "--username=fixture-user", "--password=fixture-password"},
			listErr: unverified,
			wantErr: pkgaddon.ErrGHCRCatalogUnverified,
		},
		{
			name:    "opt-in does not bypass a credential rejection",
			flags:   []string{"--allow-unverified"},
			listErr: credentialFailure,
			wantErr: credentialFailure,
		},
		{
			name:    "opt-in does not bypass a transport failure",
			flags:   []string{"--allow-unverified"},
			listErr: transportFailure,
			wantErr: transportFailure,
		},
		{
			name:    "confirmed absence is saved without an opt-in",
			listErr: fmt.Errorf("no catalog: %w", pkgaddon.ErrOCICatalogAbsent),
		},
		{
			name: "a readable catalog is still accepted",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			clientBuilder := fake.NewClientBuilder().WithScheme(common.Scheme)
			if tc.saveErr != nil {
				clientBuilder.WithInterceptorFuncs(interceptor.Funcs{
					Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
						return tc.saveErr
					},
				})
			}
			k8sClient := clientBuilder.Build()
			datastore := pkgaddon.NewRegistryDataStore(k8sClient)
			args := common.Args{}
			args.SetClient(k8sClient)
			var stderr bytes.Buffer
			cmd := newAddAddonRegistryCommand(args, cmdutil.IOStreams{ErrOut: &stderr}, func(pkgaddon.VersionedRegistry) error {
				return tc.listErr
			})
			cmd.SilenceUsage = true
			cmd.SilenceErrors = true
			cmd.SetArgs(append([]string{registryName, "--type=oci", "--endpoint=" + endpoint}, tc.flags...))

			err := cmd.Execute()
			saved, readErr := datastore.GetRegistry(ctx, registryName)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				require.True(t, apierrors.IsNotFound(readErr), "expected no persisted registry, got %v", readErr)
				assert.Equal(t, tc.wantHint, strings.Contains(err.Error(), "--allow-unverified"))
			} else {
				require.NoError(t, err)
				require.NoError(t, readErr)
				require.NotNil(t, saved.Helm)
				assert.Equal(t, endpoint, saved.Helm.URL)
			}
			if tc.wantWarning {
				assert.Contains(t, stderr.String(), warning)
			} else {
				assert.Empty(t, stderr.String())
			}
		})
	}
}
