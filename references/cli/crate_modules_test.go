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
	"testing"

	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client"

	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// sourcedCrate is a crate whose only line names a module.
var sourcedCrate = map[string]string{
	"_crate.cue":      "crate: \"kit\"\nversion: \"1.0.0\"\n",
	"v1/_version.cue": "apiVersion: \"v1\"\nsource: {name: \"kit-defs\", version: \"2.3.0\"}\n",
}

func TestModuleFetcherOfflineNamesTheFlag(t *testing.T) {
	_, err := moduleFetcher(true, nil)(context.Background(), pkgcrate.Source{Name: "kit-defs", Version: "2.3.0"})
	require.ErrorIs(t, err, errOffline)
}

func TestModuleFetcherReachesTheClusterOnlyToFetch(t *testing.T) {
	boom := errors.New("no cluster")
	reached := 0
	fetch := moduleFetcher(false, func() (client.Client, error) { reached++; return nil, boom })
	require.Equal(t, 0, reached)
	_, err := fetch(context.Background(), pkgcrate.Source{Name: "kit-defs", Version: "2.3.0"})
	require.ErrorIs(t, err, boom)
}

func TestDefinitionTestOfflineRefusesALineModule(t *testing.T) {
	dir := writeFiles(t, sourcedCrate)
	cmd := NewDefinitionTestCommand()
	initCommand(cmd)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{dir, "--offline"})
	require.Error(t, cmd.Execute())
	require.Contains(t, out.String(), "crate kit line v1: fetch module kit-defs@2.3.0: --offline fetches no modules")
}

func TestAddonPackageOfflineRefusesALineModule(t *testing.T) {
	files := map[string]string{
		"metadata.yaml": "name: kit\nversion: 1.0.0\n",
		"template.cue":  "output: {apiVersion: \"core.oam.dev/v1beta1\", kind: \"Application\", spec: components: []}\n",
	}
	for k, v := range sourcedCrate {
		files["crates/kit/"+k] = v
	}
	cmd := NewAddonPackageCommand(common.Args{})
	cmd.SetArgs([]string{writeFiles(t, files), "--offline"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	require.ErrorContains(t, cmd.Execute(), "fetch module kit-defs@2.3.0: --offline fetches no modules")
}
