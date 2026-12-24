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

package schema

import (
	"context"
	"errors"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/require"
)

func TestDescribeParameters(t *testing.T) {
	params, required, sch, warning, err := DescribeParameters(context.Background(), "parameter: {image: string, replicas: *1 | int, host?: string}")
	require.NoError(t, err)
	require.Empty(t, warning)
	require.Equal(t, []string{"image"}, required, "a field with a default need not be supplied")
	require.NotNil(t, sch)
	require.Contains(t, params["properties"], "host")

	params, required, _, _, err = DescribeParameters(context.Background(), " ")
	require.NoError(t, err)
	require.Empty(t, params)
	require.Empty(t, required)
}

func TestEncoderWarning(t *testing.T) {
	withParams := &openapi3.Schema{Properties: openapi3.Schemas{"a": openapi3.NewStringSchema().NewRef()}}

	warning := encoderWarning(errors.New("parameter.a: unsupported shape\nat line 3"), withParams)
	require.Contains(t, warning, "CUE's OpenAPI encoder")
	require.Contains(t, warning, "parameter.a: unsupported shape")
	require.Contains(t, warning, "list size limits may be missing")
	require.NotContains(t, warning, "\n", "one line, whatever the error")

	require.Contains(t, encoderWarning(nil, withParams), "it produced no schema")
	require.Empty(t, encoderWarning(errors.New("x"), &openapi3.Schema{}), "no parameters, no limits to lose")
}
