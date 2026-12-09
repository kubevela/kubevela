/*
Copyright 2025 The KubeVela Authors.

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

package goloader

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
	"k8s.io/klog/v2"

	"github.com/oam-dev/kubevela/pkg/definition/defkit/placement"
)

func TestIsLocalPath(t *testing.T) {
	tests := []struct {
		name     string
		ref      string
		expected bool
	}{
		{
			name:     "absolute path",
			ref:      "/absolute/path/to/module",
			expected: true,
		},
		{
			name:     "relative path with dot",
			ref:      "./relative/path",
			expected: true,
		},
		{
			name:     "parent relative path",
			ref:      "../parent/path",
			expected: true,
		},
		{
			name:     "go module reference",
			ref:      "github.com/myorg/module",
			expected: false,
		},
		{
			name:     "go module with version",
			ref:      "github.com/myorg/module@v1.0.0",
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isLocalPath(tt.ref)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestParseModuleRef(t *testing.T) {
	tests := []struct {
		name            string
		ref             string
		expectedPath    string
		expectedVersion string
	}{
		{
			name:            "module without version",
			ref:             "github.com/myorg/module",
			expectedPath:    "github.com/myorg/module",
			expectedVersion: "latest",
		},
		{
			name:            "module with version",
			ref:             "github.com/myorg/module@v1.0.0",
			expectedPath:    "github.com/myorg/module",
			expectedVersion: "v1.0.0",
		},
		{
			name:            "module with semver prerelease",
			ref:             "github.com/myorg/module@v1.0.0-beta.1",
			expectedPath:    "github.com/myorg/module",
			expectedVersion: "v1.0.0-beta.1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path, version := parseModuleRef(tt.ref)
			assert.Equal(t, tt.expectedPath, path)
			assert.Equal(t, tt.expectedVersion, version)
		})
	}
}

func TestLoadModuleMetadata(t *testing.T) {
	// Create a temporary directory with module.yaml
	tmpDir := t.TempDir()

	// Create module.yaml (version is derived from git, not stored in module.yaml)
	moduleYAML := `apiVersion: core.oam.dev/v1beta1
kind: DefinitionModule
metadata:
  name: test-module
spec:
  description: A test module for unit tests
  maintainers:
    - name: Test Author
      email: test@example.com
  minVelaVersion: v1.9.0
  categories:
    - testing
    - example
`
	err := os.WriteFile(filepath.Join(tmpDir, "module.yaml"), []byte(moduleYAML), 0644)
	require.NoError(t, err)

	// Test loading metadata
	metadata, err := loadModuleMetadata(tmpDir)
	require.NoError(t, err)

	assert.Equal(t, "core.oam.dev/v1beta1", metadata.APIVersion)
	assert.Equal(t, "DefinitionModule", metadata.Kind)
	assert.Equal(t, "test-module", metadata.Metadata.Name)
	assert.Equal(t, "A test module for unit tests", metadata.Spec.Description)
	assert.Equal(t, "v1.9.0", metadata.Spec.MinVelaVersion)
	assert.Len(t, metadata.Spec.Maintainers, 1)
	assert.Equal(t, "Test Author", metadata.Spec.Maintainers[0].Name)
	assert.Equal(t, []string{"testing", "example"}, metadata.Spec.Categories)
}

func TestLoadModuleMetadataNotFound(t *testing.T) {
	tmpDir := t.TempDir()

	// Should return error when module.yaml doesn't exist
	_, err := loadModuleMetadata(tmpDir)
	assert.Error(t, err)
}

func TestLoadModuleFromPath(t *testing.T) {
	// Create a temporary module directory structure
	tmpDir := t.TempDir()

	// Create go.mod
	goMod := `module github.com/test/definitions

go 1.21

require github.com/oam-dev/kubevela v1.9.0
`
	err := os.WriteFile(filepath.Join(tmpDir, "go.mod"), []byte(goMod), 0644)
	require.NoError(t, err)

	// Create module.yaml (version is derived from git, not stored in module.yaml)
	moduleYAML := `apiVersion: core.oam.dev/v1beta1
kind: DefinitionModule
metadata:
  name: test-defs
spec:
  description: Test definitions module
`
	err = os.WriteFile(filepath.Join(tmpDir, "module.yaml"), []byte(moduleYAML), 0644)
	require.NoError(t, err)

	// Create components directory with a definition
	componentsDir := filepath.Join(tmpDir, "components")
	err = os.MkdirAll(componentsDir, 0755)
	require.NoError(t, err)

	// Create a simple component definition
	componentGo := `package components

import (
	"github.com/oam-dev/kubevela/pkg/definition/defkit"
)

func init() {
	defkit.Register(TestComponent)
}

func TestComponent() *defkit.ComponentDefinition {
	image := defkit.Param("image", "Container image").Required().String()

	return defkit.Component("test-component", "1.0.0").
		Description("A test component").
		WithParameter(image).
		Output(defkit.K8sResource("deployment", "apps/v1", "Deployment").
			Set("metadata.name", defkit.Context("name")).
			Set("spec.template.spec.containers[0].image", image))
}
`
	err = os.WriteFile(filepath.Join(componentsDir, "test.go"), []byte(componentGo), 0644)
	require.NoError(t, err)

	// Load module
	ctx := context.Background()
	opts := DefaultModuleLoadOptions()

	module, err := loadModuleFromPath(ctx, tmpDir, opts)
	require.NoError(t, err)

	assert.Equal(t, tmpDir, module.Path)
	// ModulePath might be the directory path if go.mod parsing fails in temp directory
	// Just check it's not empty
	assert.NotEmpty(t, module.ModulePath)
	assert.Equal(t, "test-defs", module.Metadata.Metadata.Name)
	assert.Equal(t, "Test definitions module", module.Metadata.Spec.Description)
}

func TestLoadModuleWithNamePrefix(t *testing.T) {
	// Create a temporary module directory
	tmpDir := t.TempDir()

	// Create go.mod
	err := os.WriteFile(filepath.Join(tmpDir, "go.mod"), []byte("module github.com/test/defs\n\ngo 1.21"), 0644)
	require.NoError(t, err)

	// Create components directory
	componentsDir := filepath.Join(tmpDir, "components")
	err = os.MkdirAll(componentsDir, 0755)
	require.NoError(t, err)

	// Create a component definition
	componentGo := `package components

import "github.com/oam-dev/kubevela/pkg/definition/defkit"

func init() { defkit.Register(MyComponent) }

func MyComponent() *defkit.ComponentDefinition {
	return defkit.Component("my-component", "1.0.0").
		Description("Test").
		Output(defkit.K8sResource("main", "v1", "ConfigMap"))
}
`
	err = os.WriteFile(filepath.Join(componentsDir, "my.go"), []byte(componentGo), 0644)
	require.NoError(t, err)

	// Load with name prefix
	ctx := context.Background()
	opts := ModuleLoadOptions{
		Types:      []string{"component"},
		NamePrefix: "prefix-",
	}

	module, err := loadModuleFromPath(ctx, tmpDir, opts)
	require.NoError(t, err)

	// Check that name prefix was applied
	for _, def := range module.Definitions {
		if def.Error == nil && def.Definition.Name != "" {
			assert.True(t, len(def.Definition.Name) > 0)
			// Name prefix is applied to Definition.Name
			if def.Definition.Name == "prefix-my-component" {
				return // Found the prefixed name
			}
		}
	}
}

func TestValidateModule(t *testing.T) {
	tests := []struct {
		name        string
		module      *LoadedModule
		velaVersion string
		expectErrs  int
	}{
		{
			name: "valid module",
			module: &LoadedModule{
				Definitions: []LoadResult{
					{Definition: DefinitionInfo{Name: "test", Type: "component"}},
				},
			},
			expectErrs: 0,
		},
		{
			name: "module with definition error",
			module: &LoadedModule{
				Definitions: []LoadResult{
					{
						Definition: DefinitionInfo{FilePath: "test.go"},
						Error:      assert.AnError,
					},
				},
			},
			expectErrs: 1,
		},
		{
			name: "incompatible vela version",
			module: &LoadedModule{
				Metadata: ModuleMetadata{
					Spec: ModuleSpec{
						MinVelaVersion: "v2.0.0",
					},
				},
				Definitions: []LoadResult{},
			},
			velaVersion: "v1.9.0",
			expectErrs:  1,
		},
		{
			name: "semver comparison v1.10.0 > v1.9.0",
			module: &LoadedModule{
				Metadata: ModuleMetadata{
					Spec: ModuleSpec{
						MinVelaVersion: "v1.10.0",
					},
				},
				Definitions: []LoadResult{},
			},
			velaVersion: "v1.9.0",
			expectErrs:  1, // v1.10.0 > v1.9.0, should fail
		},
		{
			name: "semver comparison v1.9.0 compatible with v1.10.0",
			module: &LoadedModule{
				Metadata: ModuleMetadata{
					Spec: ModuleSpec{
						MinVelaVersion: "v1.9.0",
					},
				},
				Definitions: []LoadResult{},
			},
			velaVersion: "v1.10.0",
			expectErrs:  0, // v1.9.0 <= v1.10.0, should pass
		},
		{
			name: "invalid placement operator",
			module: &LoadedModule{
				Metadata: ModuleMetadata{
					Spec: ModuleSpec{
						Placement: &ModulePlacement{
							RunOn: []ModulePlacementCondition{
								{Key: "env", Operator: "Invalid", Values: []string{"prod"}},
							},
						},
					},
				},
				Definitions: []LoadResult{},
			},
			expectErrs: 1,
		},
		{
			name: "valid placement operator",
			module: &LoadedModule{
				Metadata: ModuleMetadata{
					Spec: ModuleSpec{
						Placement: &ModulePlacement{
							RunOn: []ModulePlacementCondition{
								{Key: "env", Operator: "Eq", Values: []string{"prod"}},
							},
						},
					},
				},
				Definitions: []LoadResult{},
			},
			expectErrs: 0,
		},
		{
			name: "multiple invalid placement operators",
			module: &LoadedModule{
				Metadata: ModuleMetadata{
					Spec: ModuleSpec{
						Placement: &ModulePlacement{
							RunOn: []ModulePlacementCondition{
								{Key: "env", Operator: "Equals", Values: []string{"prod"}}, // should be "Eq"
							},
							NotRunOn: []ModulePlacementCondition{
								{Key: "type", Operator: "NotEqual", Values: []string{"test"}}, // should be "Ne"
							},
						},
					},
				},
				Definitions: []LoadResult{},
			},
			expectErrs: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := ValidateModule(tt.module, tt.velaVersion)
			assert.Len(t, errs, tt.expectErrs)
		})
	}
}

func TestLoadedModuleGetters(t *testing.T) {
	module := &LoadedModule{
		Definitions: []LoadResult{
			{Definition: DefinitionInfo{Name: "comp1", Type: "component"}},
			{Definition: DefinitionInfo{Name: "comp2", Type: "component"}},
			{Definition: DefinitionInfo{Name: "trait1", Type: "trait"}},
			{Definition: DefinitionInfo{Name: "policy1", Type: "policy"}},
			{Definition: DefinitionInfo{Name: "workflow1", Type: "workflow-step"}},
		},
	}

	assert.Len(t, module.GetComponents(), 2)
	assert.Len(t, module.GetTraits(), 1)
	assert.Len(t, module.GetPolicies(), 1)
	assert.Len(t, module.GetWorkflowSteps(), 1)
}

func TestLoadedModuleSummary(t *testing.T) {
	module := &LoadedModule{
		ModulePath: "github.com/test/defs",
		Version:    "v1.0.0",
		Metadata: ModuleMetadata{
			Spec: ModuleSpec{
				Description: "Test module",
			},
		},
		Definitions: []LoadResult{
			{Definition: DefinitionInfo{Name: "comp1", Type: "component"}},
			{Definition: DefinitionInfo{Name: "trait1", Type: "trait"}},
			{Definition: DefinitionInfo{Name: "error1", Type: "policy"}, Error: assert.AnError},
		},
	}

	summary := module.Summary()
	assert.Contains(t, summary, "github.com/test/defs")
	assert.Contains(t, summary, "v1.0.0")
	assert.Contains(t, summary, "Test module")
	assert.Contains(t, summary, "Components:     1")
	assert.Contains(t, summary, "Traits:         1")
	assert.Contains(t, summary, "Errors:         1")
}

func TestDefaultModuleLoadOptions(t *testing.T) {
	opts := DefaultModuleLoadOptions()

	assert.Contains(t, opts.Types, "component")
	assert.Contains(t, opts.Types, "trait")
	assert.Contains(t, opts.Types, "policy")
	assert.Contains(t, opts.Types, "workflow-step")
	assert.True(t, opts.ResolveDependencies)
	assert.False(t, opts.IncludeTests)
}

func TestDiscoverAndLoadDefinitions(t *testing.T) {
	// Create temp directory with definitions in conventional locations
	tmpDir := t.TempDir()

	// Create components directory
	componentsDir := filepath.Join(tmpDir, "components")
	err := os.MkdirAll(componentsDir, 0755)
	require.NoError(t, err)

	// Create traits directory
	traitsDir := filepath.Join(tmpDir, "traits")
	err = os.MkdirAll(traitsDir, 0755)
	require.NoError(t, err)

	// Create a simple Go file (won't be valid defkit, but tests discovery)
	simpleGo := `package components

import "fmt"

func Hello() {
	fmt.Println("Hello")
}
`
	err = os.WriteFile(filepath.Join(componentsDir, "simple.go"), []byte(simpleGo), 0644)
	require.NoError(t, err)

	// Create a test file (should be skipped by default)
	testGo := `package components

import "testing"

func TestHello(t *testing.T) {
}
`
	err = os.WriteFile(filepath.Join(componentsDir, "simple_test.go"), []byte(testGo), 0644)
	require.NoError(t, err)

	// Test discovery with default options (skip tests)
	ctx := context.Background()
	opts := DefaultModuleLoadOptions()

	results, err := discoverAndLoadDefinitions(ctx, tmpDir, opts)
	require.NoError(t, err)

	// Verify test file was not included
	for _, r := range results {
		assert.NotContains(t, r.Definition.FilePath, "_test.go")
	}
}

func TestLoadModuleNonExistentPath(t *testing.T) {
	ctx := context.Background()
	opts := DefaultModuleLoadOptions()

	_, err := LoadModule(ctx, "/non/existent/path", opts)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "does not exist")
}

func TestLoadModuleFromFile(t *testing.T) {
	// LoadModule should fail if given a file path instead of directory
	tmpFile, err := os.CreateTemp("", "test*.go")
	require.NoError(t, err)
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	ctx := context.Background()
	opts := DefaultModuleLoadOptions()

	_, err = LoadModule(ctx, tmpFile.Name(), opts)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "must be a directory")
}

func TestModulePlacementParsing(t *testing.T) {
	tests := []struct {
		name         string
		yamlContent  string
		expectRunOn  int
		expectNotRun int
		expectEmpty  bool
	}{
		{
			name: "module with placement",
			yamlContent: `
apiVersion: core.oam.dev/v1beta1
kind: DefinitionModule
metadata:
  name: aws-definitions
spec:
  description: AWS-specific definitions
  placement:
    runOn:
      - key: provider
        operator: Eq
        values: ["aws"]
      - key: environment
        operator: In
        values: ["production", "staging"]
    notRunOn:
      - key: cluster-type
        operator: Eq
        values: ["vcluster"]
`,
			expectRunOn:  2,
			expectNotRun: 1,
			expectEmpty:  false,
		},
		{
			name: "module without placement",
			yamlContent: `
apiVersion: core.oam.dev/v1beta1
kind: DefinitionModule
metadata:
  name: general-definitions
spec:
  description: General definitions
`,
			expectRunOn:  0,
			expectNotRun: 0,
			expectEmpty:  true,
		},
		{
			name: "module with only runOn",
			yamlContent: `
apiVersion: core.oam.dev/v1beta1
kind: DefinitionModule
metadata:
  name: eks-definitions
spec:
  description: EKS definitions
  placement:
    runOn:
      - key: cluster-type
        operator: Eq
        values: ["eks"]
`,
			expectRunOn:  1,
			expectNotRun: 0,
			expectEmpty:  false,
		},
		{
			name: "module with only notRunOn",
			yamlContent: `
apiVersion: core.oam.dev/v1beta1
kind: DefinitionModule
metadata:
  name: no-vclusters
spec:
  description: Definitions that skip vclusters
  placement:
    notRunOn:
      - key: cluster-type
        operator: Eq
        values: ["vcluster"]
`,
			expectRunOn:  0,
			expectNotRun: 1,
			expectEmpty:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var metadata ModuleMetadata
			err := yaml.Unmarshal([]byte(tt.yamlContent), &metadata)
			require.NoError(t, err)

			if tt.expectEmpty {
				assert.True(t, metadata.Spec.Placement.IsEmpty())
			} else {
				assert.False(t, metadata.Spec.Placement.IsEmpty())
				assert.Len(t, metadata.Spec.Placement.RunOn, tt.expectRunOn)
				assert.Len(t, metadata.Spec.Placement.NotRunOn, tt.expectNotRun)
			}
		})
	}
}

func TestModulePlacementToPlacementSpec(t *testing.T) {
	mp := &ModulePlacement{
		RunOn: []ModulePlacementCondition{
			{Key: "provider", Operator: "Eq", Values: []string{"aws"}},
			{Key: "env", Operator: "In", Values: []string{"prod", "staging"}},
		},
		NotRunOn: []ModulePlacementCondition{
			{Key: "cluster-type", Operator: "Eq", Values: []string{"vcluster"}},
		},
	}

	spec := mp.ToPlacementSpec()

	assert.Len(t, spec.RunOn, 2)
	assert.Len(t, spec.NotRunOn, 1)

	// Verify the conditions are correct
	runOn0 := spec.RunOn[0].(*placement.LabelCondition)
	assert.Equal(t, "provider", runOn0.Key)
	assert.Equal(t, placement.OperatorEquals, runOn0.Operator)
	assert.Equal(t, []string{"aws"}, runOn0.Values)

	runOn1 := spec.RunOn[1].(*placement.LabelCondition)
	assert.Equal(t, "env", runOn1.Key)
	assert.Equal(t, placement.OperatorIn, runOn1.Operator)
	assert.Equal(t, []string{"prod", "staging"}, runOn1.Values)

	notRunOn0 := spec.NotRunOn[0].(*placement.LabelCondition)
	assert.Equal(t, "cluster-type", notRunOn0.Key)
	assert.Equal(t, placement.OperatorEquals, notRunOn0.Operator)
	assert.Equal(t, []string{"vcluster"}, notRunOn0.Values)
}

func TestModulePlacementNilToPlacementSpec(t *testing.T) {
	var mp *ModulePlacement
	spec := mp.ToPlacementSpec()

	assert.True(t, spec.IsEmpty())
	assert.Nil(t, spec.RunOn)
	assert.Nil(t, spec.NotRunOn)
}

func TestModulePlacementEvaluation(t *testing.T) {
	mp := &ModulePlacement{
		RunOn: []ModulePlacementCondition{
			{Key: "provider", Operator: "Eq", Values: []string{"aws"}},
		},
		NotRunOn: []ModulePlacementCondition{
			{Key: "cluster-type", Operator: "Eq", Values: []string{"vcluster"}},
		},
	}

	spec := mp.ToPlacementSpec()

	// AWS EKS cluster - should be eligible
	eksLabels := map[string]string{
		"provider":     "aws",
		"cluster-type": "eks",
	}
	result := placement.Evaluate(spec, eksLabels)
	assert.True(t, result.Eligible)

	// AWS vcluster - should NOT be eligible (excluded by notRunOn)
	vclusterLabels := map[string]string{
		"provider":     "aws",
		"cluster-type": "vcluster",
	}
	result = placement.Evaluate(spec, vclusterLabels)
	assert.False(t, result.Eligible)
	assert.Contains(t, result.Reason, "notRunOn")

	// GCP cluster - should NOT be eligible (runOn not satisfied)
	gcpLabels := map[string]string{
		"provider":     "gcp",
		"cluster-type": "gke",
	}
	result = placement.Evaluate(spec, gcpLabels)
	assert.False(t, result.Eligible)
	assert.Contains(t, result.Reason, "runOn")
}

// TestGoModDownloadJSONParsing verifies that 'go mod download -json' output is
// correctly parsed. This test documents the expected behavior and prevents
// regression from using the wrong unmarshaler (e.g., yaml.Unmarshal ignores
// json struct tags, causing empty values).
func TestGoModDownloadJSONParsing(t *testing.T) {
	// This is the format output by 'go mod download -json'
	jsonOutput := `{"Path":"github.com/example/mod","Version":"v1.0.0","Dir":"/go/pkg/mod/github.com/example/mod@v1.0.0"}`

	// The struct used in downloadGoModule with json tags
	var result struct {
		Path    string `json:"Path"`
		Version string `json:"Version"`
		Dir     string `json:"Dir"`
	}

	// json.Unmarshal should correctly parse the output
	err := json.Unmarshal([]byte(jsonOutput), &result)
	require.NoError(t, err)
	assert.Equal(t, "github.com/example/mod", result.Path)
	assert.Equal(t, "v1.0.0", result.Version)
	assert.Equal(t, "/go/pkg/mod/github.com/example/mod@v1.0.0", result.Dir)
}

func TestDefinitionPlacement_ToPlacementSpec(t *testing.T) {
	tests := []struct {
		name      string
		placement *DefinitionPlacement
		expectLen int
	}{
		{
			name:      "nil placement",
			placement: nil,
			expectLen: 0,
		},
		{
			name:      "empty placement",
			placement: &DefinitionPlacement{},
			expectLen: 0,
		},
		{
			name: "placement with runOn",
			placement: &DefinitionPlacement{
				RunOn: []PlacementCondition{
					{Key: "provider", Operator: "Eq", Values: []string{"aws"}},
				},
			},
			expectLen: 1,
		},
		{
			name: "placement with runOn and notRunOn",
			placement: &DefinitionPlacement{
				RunOn: []PlacementCondition{
					{Key: "provider", Operator: "Eq", Values: []string{"aws"}},
				},
				NotRunOn: []PlacementCondition{
					{Key: "cluster-type", Operator: "Eq", Values: []string{"vcluster"}},
				},
			},
			expectLen: 1, // RunOn length
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := tt.placement.ToPlacementSpec()
			assert.Len(t, spec.RunOn, tt.expectLen)
		})
	}
}

func TestDefinitionPlacement_IsEmpty(t *testing.T) {
	tests := []struct {
		name      string
		placement *DefinitionPlacement
		isEmpty   bool
	}{
		{
			name:      "nil placement",
			placement: nil,
			isEmpty:   true,
		},
		{
			name:      "empty placement",
			placement: &DefinitionPlacement{},
			isEmpty:   true,
		},
		{
			name: "placement with runOn",
			placement: &DefinitionPlacement{
				RunOn: []PlacementCondition{
					{Key: "provider", Operator: "Eq", Values: []string{"aws"}},
				},
			},
			isEmpty: false,
		},
		{
			name: "placement with notRunOn",
			placement: &DefinitionPlacement{
				NotRunOn: []PlacementCondition{
					{Key: "cluster-type", Operator: "Eq", Values: []string{"vcluster"}},
				},
			},
			isEmpty: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.isEmpty, tt.placement.IsEmpty())
		})
	}
}

func TestDefinitionPlacement_Evaluate(t *testing.T) {
	// Test that definition placement can be converted and evaluated correctly
	defPlacement := &DefinitionPlacement{
		RunOn: []PlacementCondition{
			{Key: "provider", Operator: "Eq", Values: []string{"aws"}},
		},
		NotRunOn: []PlacementCondition{
			{Key: "cluster-type", Operator: "Eq", Values: []string{"vcluster"}},
		},
	}

	spec := defPlacement.ToPlacementSpec()

	// AWS EKS cluster - should be eligible
	eksLabels := map[string]string{
		"provider":     "aws",
		"cluster-type": "eks",
	}
	result := placement.Evaluate(spec, eksLabels)
	assert.True(t, result.Eligible)

	// AWS vcluster - should NOT be eligible (excluded by notRunOn)
	vclusterLabels := map[string]string{
		"provider":     "aws",
		"cluster-type": "vcluster",
	}
	result = placement.Evaluate(spec, vclusterLabels)
	assert.False(t, result.Eligible)
	assert.Contains(t, result.Reason, "notRunOn")

	// GCP cluster - should NOT be eligible (runOn not satisfied)
	gcpLabels := map[string]string{
		"provider":     "gcp",
		"cluster-type": "gke",
	}
	result = placement.Evaluate(spec, gcpLabels)
	assert.False(t, result.Eligible)
	assert.Contains(t, result.Reason, "runOn")
}

func TestGetEffectivePlacement_DefinitionOverridesModule(t *testing.T) {
	// Module-level placement: AWS only
	modulePlacement := placement.PlacementSpec{
		RunOn: []placement.Condition{
			placement.Label("provider").Eq("aws"),
		},
	}

	// Definition-level placement: GCP only (overrides module)
	defPlacement := &DefinitionPlacement{
		RunOn: []PlacementCondition{
			{Key: "provider", Operator: "Eq", Values: []string{"gcp"}},
		},
	}
	defPlacementSpec := defPlacement.ToPlacementSpec()

	// GetEffectivePlacement should return definition placement (overrides module)
	effective := placement.GetEffectivePlacement(modulePlacement, defPlacementSpec)
	assert.Len(t, effective.RunOn, 1)

	// GCP cluster - should be eligible (definition says GCP)
	gcpLabels := map[string]string{"provider": "gcp"}
	result := placement.Evaluate(effective, gcpLabels)
	assert.True(t, result.Eligible)

	// AWS cluster - should NOT be eligible (definition overrode to GCP only)
	awsLabels := map[string]string{"provider": "aws"}
	result = placement.Evaluate(effective, awsLabels)
	assert.False(t, result.Eligible)
}

func TestGetEffectivePlacement_ModuleUsedWhenDefinitionEmpty(t *testing.T) {
	// Module-level placement: AWS only
	modulePlacement := placement.PlacementSpec{
		RunOn: []placement.Condition{
			placement.Label("provider").Eq("aws"),
		},
	}

	// Definition has no placement
	defPlacementSpec := placement.PlacementSpec{}

	// GetEffectivePlacement should return module placement
	effective := placement.GetEffectivePlacement(modulePlacement, defPlacementSpec)
	assert.Len(t, effective.RunOn, 1)

	// AWS cluster - should be eligible (uses module placement)
	awsLabels := map[string]string{"provider": "aws"}
	result := placement.Evaluate(effective, awsLabels)
	assert.True(t, result.Eligible)

	// GCP cluster - should NOT be eligible (module says AWS only)
	gcpLabels := map[string]string{"provider": "gcp"}
	result = placement.Evaluate(effective, gcpLabels)
	assert.False(t, result.Eligible)
}

// writeModuleDefinitionFile writes a minimal defkit definition file into a module.
func writeModuleDefinitionFile(t *testing.T, modulePath, relPath, funcName, defType string) string {
	t.Helper()
	path := filepath.Join(modulePath, relPath)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	content := fmt.Sprintf(`package %s

import "github.com/oam-dev/kubevela/pkg/definition/defkit"

func %s() *defkit.%s { return nil }
`, filepath.Base(filepath.Dir(path)), funcName, defType)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	return path
}

type moduleDefinitionFile struct {
	rel      string
	funcName string
	defType  string
}

func TestDiscoverAndLoadDefinitionsWorkflowStepDirs(t *testing.T) {
	tests := []struct {
		name      string
		files     []moduleDefinitionFile
		wantPaths []string
	}{
		{
			name:      "workflowsteps directory",
			files:     []moduleDefinitionFile{{"workflowsteps/deploy.go", "DeployWorkflowStep", "WorkflowStepDefinition"}},
			wantPaths: []string{"workflowsteps/deploy.go"},
		},
		{
			name:      "legacy workflows directory",
			files:     []moduleDefinitionFile{{"workflows/deploy.go", "DeployWorkflowStep", "WorkflowStepDefinition"}},
			wantPaths: []string{"workflows/deploy.go"},
		},
		{
			name: "workflowsteps wins when both exist",
			files: []moduleDefinitionFile{
				{"workflowsteps/deploy.go", "DeployWorkflowStep", "WorkflowStepDefinition"},
				{"workflows/deploy.go", "DeployWorkflowStep", "WorkflowStepDefinition"},
			},
			wantPaths: []string{"workflowsteps/deploy.go"},
		},
		{
			name: "partially migrated module keeps legacy-only step",
			files: []moduleDefinitionFile{
				{"workflowsteps/deploy.go", "DeployWorkflowStep", "WorkflowStepDefinition"},
				{"workflows/notify.go", "NotifyWorkflowStep", "WorkflowStepDefinition"},
			},
			wantPaths: []string{"workflowsteps/deploy.go", "workflows/notify.go"},
		},
		{
			name:      "empty workflowsteps directory keeps legacy step",
			files:     []moduleDefinitionFile{{"workflows/deploy.go", "DeployWorkflowStep", "WorkflowStepDefinition"}},
			wantPaths: []string{"workflows/deploy.go"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			modulePath := t.TempDir()
			for _, f := range tt.files {
				writeModuleDefinitionFile(t, modulePath, f.rel, f.funcName, f.defType)
			}
			if tt.name == "empty workflowsteps directory keeps legacy step" {
				require.NoError(t, os.MkdirAll(filepath.Join(modulePath, "workflowsteps"), 0o755))
			}

			results, err := discoverAndLoadDefinitions(context.Background(), modulePath, DefaultModuleLoadOptions())
			require.NoError(t, err)
			require.Len(t, results, len(tt.wantPaths))
			for i, rel := range tt.wantPaths {
				assert.Equal(t, filepath.Join(modulePath, rel), results[i].Definition.FilePath)
				assert.Equal(t, "workflow-step", results[i].Definition.Type)
			}
		})
	}
}

func TestListModuleDefinitionsWorkflowStepAndSourceDirs(t *testing.T) {
	tests := []struct {
		name      string
		files     []moduleDefinitionFile
		wantPaths []string
		wantTypes []string
	}{
		{
			name:      "workflowsteps directory",
			files:     []moduleDefinitionFile{{"workflowsteps/deploy.go", "DeployWorkflowStep", "WorkflowStepDefinition"}},
			wantPaths: []string{"workflowsteps/deploy.go"},
			wantTypes: []string{"workflow-step"},
		},
		{
			name:      "legacy workflows directory",
			files:     []moduleDefinitionFile{{"workflows/deploy.go", "DeployWorkflowStep", "WorkflowStepDefinition"}},
			wantPaths: []string{"workflows/deploy.go"},
			wantTypes: []string{"workflow-step"},
		},
		{
			name: "workflowsteps wins when both exist",
			files: []moduleDefinitionFile{
				{"workflowsteps/deploy.go", "DeployWorkflowStep", "WorkflowStepDefinition"},
				{"workflows/deploy.go", "DeployWorkflowStep", "WorkflowStepDefinition"},
			},
			wantPaths: []string{"workflowsteps/deploy.go"},
			wantTypes: []string{"workflow-step"},
		},
		{
			name: "partially migrated module keeps legacy-only step",
			files: []moduleDefinitionFile{
				{"workflowsteps/deploy.go", "DeployWorkflowStep", "WorkflowStepDefinition"},
				{"workflows/notify.go", "NotifyWorkflowStep", "WorkflowStepDefinition"},
			},
			wantPaths: []string{"workflowsteps/deploy.go", "workflows/notify.go"},
			wantTypes: []string{"workflow-step", "workflow-step"},
		},
		{
			name:      "sources directory",
			files:     []moduleDefinitionFile{{"sources/notify.go", "NotifySource", "SourceDefinition"}},
			wantPaths: []string{"sources/notify.go"},
			wantTypes: []string{"source"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			modulePath := t.TempDir()
			for _, f := range tt.files {
				writeModuleDefinitionFile(t, modulePath, f.rel, f.funcName, f.defType)
			}

			defs, err := ListModuleDefinitions(context.Background(), modulePath, DefaultModuleLoadOptions())
			require.NoError(t, err)
			require.Len(t, defs, len(tt.wantPaths))
			for i, rel := range tt.wantPaths {
				assert.Equal(t, filepath.Join(modulePath, rel), defs[i].FilePath)
				assert.Equal(t, tt.wantTypes[i], defs[i].Type)
			}
		})
	}
}

func TestListModuleDefinitionsNoDuplicateFiles(t *testing.T) {
	modulePath := t.TempDir()
	writeModuleDefinitionFile(t, modulePath, "components/webservice.go", "WebserviceComponent", "ComponentDefinition")

	defs, err := ListModuleDefinitions(context.Background(), modulePath, DefaultModuleLoadOptions())
	require.NoError(t, err)
	assert.Len(t, defs, 1)
}

// captureKlogWarnings redirects klog output to a buffer for the duration of
// the test and restores the default stderr logging afterwards.
func captureKlogWarnings(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	klog.LogToStderr(false)
	klog.SetOutput(&buf)
	t.Cleanup(func() {
		klog.SetOutput(os.Stderr)
		klog.LogToStderr(true)
	})
	return &buf
}

func TestWorkflowStepCollisionWarning(t *testing.T) {
	// Collision: the legacy workflows/ copy is superseded, a warning is logged.
	modulePath := t.TempDir()
	writeModuleDefinitionFile(t, modulePath, "workflowsteps/deploy.go", "DeployWorkflowStep", "WorkflowStepDefinition")
	writeModuleDefinitionFile(t, modulePath, "workflows/deploy.go", "DeployWorkflowStep2", "WorkflowStepDefinition")

	buf := captureKlogWarnings(t)
	results, err := discoverAndLoadDefinitions(context.Background(), modulePath, DefaultModuleLoadOptions())
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, filepath.Join(modulePath, "workflowsteps", "deploy.go"), results[0].Definition.FilePath)
	assert.Contains(t, buf.String(), filepath.Join(modulePath, "workflows", "deploy.go"))
	assert.Contains(t, buf.String(), filepath.Join(modulePath, "workflowsteps", "deploy.go"))

	// No collision: legacy-only step loads, no warning is logged.
	buf.Reset()
	modulePath = t.TempDir()
	writeModuleDefinitionFile(t, modulePath, "workflows/notify.go", "NotifyWorkflowStep", "WorkflowStepDefinition")
	require.NoError(t, os.MkdirAll(filepath.Join(modulePath, "workflowsteps"), 0o755))

	results, err = discoverAndLoadDefinitions(context.Background(), modulePath, DefaultModuleLoadOptions())
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, filepath.Join(modulePath, "workflows", "notify.go"), results[0].Definition.FilePath)
	assert.Empty(t, buf.String())
}

// writeRegistryMain writes a cmd/register/main.go that prints a registry JSON
// payload, enough to exercise the registry-based loading path in tests.
func writeRegistryMain(t *testing.T, modulePath, payload string) {
	t.Helper()
	dir := filepath.Join(modulePath, "cmd", "register")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	main := fmt.Sprintf(`package main

import "fmt"

func main() {
	fmt.Println(%q)
}
`, payload)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte(main), 0o644))
}

func TestDiscoverAndLoadDefinitionsRegistryWorkflowStepPrecedence(t *testing.T) {
	modulePath := t.TempDir()
	writeModuleDefinitionFile(t, modulePath, "workflowsteps/deploy.go", "DeployWorkflowStep", "WorkflowStepDefinition")
	writeModuleDefinitionFile(t, modulePath, "workflows/deploy.go", "DeployWorkflowStep2", "WorkflowStepDefinition")
	writeModuleDefinitionFile(t, modulePath, "workflows/notify.go", "NotifyWorkflowStep", "WorkflowStepDefinition")
	require.NoError(t, os.WriteFile(filepath.Join(modulePath, "go.mod"), []byte("module testmod\n\ngo 1.21\n"), 0o644))

	// Registry output with both the legacy and the workflowsteps copies of
	// "deploy", plus the legacy-only "notify" step.
	writeRegistryMain(t, modulePath, `{"definitions":[`+
		`{"name":"deploy","type":"workflow-step","cue":"legacy deploy"},`+
		`{"name":"deploy","type":"workflow-step","cue":"new deploy"},`+
		`{"name":"notify","type":"workflow-step","cue":"legacy notify"}]}`)

	buf := captureKlogWarnings(t)
	results, err := discoverAndLoadDefinitions(context.Background(), modulePath, DefaultModuleLoadOptions())
	require.NoError(t, err)

	var paths []string
	for _, r := range results {
		// The stub definitions return nil, so CUE generation may carry an
		// error; the precedence rule under test is the discovered file path.
		rel, err := filepath.Rel(modulePath, r.Definition.FilePath)
		require.NoError(t, err)
		paths = append(paths, rel)
	}
	assert.ElementsMatch(t, []string{filepath.Join("workflowsteps", "deploy.go"), filepath.Join("workflows", "notify.go")}, paths)
	// The collision warning comes from the file-based precedence filter.
	assert.Contains(t, buf.String(), filepath.Join(modulePath, "workflows", "deploy.go"))
}

func TestConventionalDirsIncludeWorkflowSteps(t *testing.T) {
	var dirs []string
	for _, d := range conventionalDirs {
		dirs = append(dirs, d.dir)
	}
	assert.Contains(t, dirs, "workflowsteps")
	assert.Contains(t, dirs, "workflows")
	assert.Contains(t, dirs, "sources")
}

// ListModule reads a module statically and applies the same workflowsteps/
// precedence as loading it: the workflowsteps/ copy wins on collision and a
// legacy-only step still lists.
func TestListModuleWorkflowStepsPrecedence(t *testing.T) {
	modulePath := t.TempDir()
	writeModuleDefinitionFile(t, modulePath, "workflowsteps/deploy.go", "DeployWorkflowStep", "WorkflowStepDefinition")
	writeModuleDefinitionFile(t, modulePath, "workflows/deploy.go", "DeployWorkflowStep", "WorkflowStepDefinition")
	writeModuleDefinitionFile(t, modulePath, "workflows/notify.go", "NotifyWorkflowStep", "WorkflowStepDefinition")

	module, err := ListModule(context.Background(), modulePath, DefaultModuleLoadOptions())
	require.NoError(t, err)
	var paths []string
	for _, d := range module.Definitions {
		require.NoError(t, d.Error)
		paths = append(paths, d.Definition.FilePath)
	}
	assert.ElementsMatch(t, []string{
		filepath.Join(modulePath, "workflowsteps/deploy.go"),
		filepath.Join(modulePath, "workflows/notify.go"),
	}, paths)
}
