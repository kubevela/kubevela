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

package utils

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"k8s.io/klog/v2"

	"github.com/oam-dev/kubevela/apis/types"
)

// A definition whose one `if` reads 32 bools together gets a schema
// promptly, rather than hanging the definition controller.
func TestParameterSchemasFallBackPastTheGeneratorBudget(t *testing.T) {
	var b strings.Builder
	b.WriteString("parameter: {\n")
	terms := make([]string, 32)
	for i := range terms {
		fmt.Fprintf(&b, "\tb%d: bool\n", i)
		terms[i] = fmt.Sprintf("b%d", i)
	}
	fmt.Fprintf(&b, "\tif %s {x: string}\n}\n", strings.Join(terms, " && "))
	template := "output: {apiVersion: \"v1\", kind: \"ConfigMap\"}\n" + b.String()

	var logs bytes.Buffer
	klog.LogToStderr(false)
	klog.SetOutput(&logs)
	t.Cleanup(func() {
		klog.SetOutput(nil)
		klog.LogToStderr(true)
	})

	// Under a deadline, so a hang fails the test rather than stalling until the package timeout.
	type result struct {
		openAPI, ui []byte
		err         error
	}
	done := make(chan result, 1)
	go func() {
		openAPI, ui, err := getParameterSchemas(context.Background(), types.Capability{Name: "wide", CueTemplate: template})
		done <- result{openAPI, ui, err}
	}()
	var r result
	select {
	case r = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the schema of a wide definition took more than 10s")
	}
	openAPI, ui, err := r.openAPI, r.ui, r.err
	require.NoError(t, err)
	klog.Flush()
	// The definition keeps a schema but loses its conditions; the log says which and why.
	require.Contains(t, logs.String(), "flattened")
	require.Contains(t, logs.String(), `capability="wide"`)
	require.Contains(t, logs.String(), "exceeded its budget")
	// Past the budget the conditional field is listed as an optional property of
	// its declared type, beside the unconditional ones, rather than the encoder's
	// bare {"type":"object"}, which cannot read an unresolved if either.
	var got struct {
		Type       string                       `json:"type"`
		Properties map[string]map[string]string `json:"properties"`
		Required   []string                     `json:"required"`
	}
	require.NoError(t, json.Unmarshal(openAPI, &got))
	require.Equal(t, "object", got.Type)
	require.Equal(t, "string", got.Properties["x"]["type"])
	require.NotContains(t, got.Required, "x")
	for _, term := range terms {
		require.Equal(t, "boolean", got.Properties[term]["type"])
		require.Contains(t, got.Required, term)
	}
	require.NotEmpty(t, ui, "a generated schema has a UI schema")
}
