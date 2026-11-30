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

package application

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// A bare name for a crate-backed definition is refused for what it is, a
// reference to rewrite, not as a definition that could not be read.
func TestABareNameForACrateBackedDefinitionIsRefusedPlainly(t *testing.T) {
	h := handlerWith(crateDef("team-a", "cert-manager", "v1", "issuer", false))

	errs := h.ValidateAbstractTypes(context.Background(), appNaming("team-a", "issuer"))
	require.Len(t, errs, 1)
	require.Equal(t,
		`spec.components[0].type: Invalid value: "issuer": no definition named "issuer"; `+
			`crate-backed definitions of that name: cert-manager/v1/issuer; use {crate}/{apiVersion}/{name} (Form 3)`,
		errs[0].Error())
}
