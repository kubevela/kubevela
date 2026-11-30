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
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"
)

// kubectl get on a definition a crate can install shows its crate and line.
func TestDefinitionCRDsPrintCrateAndLine(t *testing.T) {
	for _, plural := range []string{"componentdefinitions", "traitdefinitions", "policydefinitions", "workflowstepdefinitions", "sourcedefinitions"} {
		t.Run(plural, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "..", "..", "charts", "vela-core", "crds", "core.oam.dev_"+plural+".yaml"))
			require.NoError(t, err)
			var crd apiextensionsv1.CustomResourceDefinition
			require.NoError(t, yaml.Unmarshal(raw, &crd))
			for _, v := range crd.Spec.Versions {
				if !v.Served {
					continue
				}
				columns := map[string]string{}
				for _, c := range v.AdditionalPrinterColumns {
					columns[c.Name] = c.JSONPath
				}
				assert.Equal(t, ".spec.crate", columns["CRATE"], v.Name)
				assert.Equal(t, ".spec.apiVersion", columns["LINE"], v.Name)
				assert.Equal(t, ".metadata.creationTimestamp", columns["AGE"], v.Name)
			}
		})
	}
}
