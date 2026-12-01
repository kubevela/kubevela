/*
Copyright 2021 The KubeVela Authors.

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

package crate

import (
	"fmt"
	"strings"

	"github.com/Masterminds/semver/v3"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/oam-dev/kubevela/pkg/crate/naming"
)

// validateCrateName rejects an empty crate name, naming the file it was
// read from.
func validateCrateName(name, path string) error {
	if name == "" {
		return fmt.Errorf("crate in %s must not be empty", path)
	}
	if errs := validation.IsDNS1123Label(name); len(errs) > 0 {
		return fmt.Errorf("crate name %q in %s is invalid: %s", name, path, strings.Join(errs, "; "))
	}
	return nil
}

// validateCrateVersion rejects a crate version that is missing or is not
// a valid, strict semver string (major.minor.patch, no leading "v", no
// coercion of partial versions like "v1" or "1.2"), naming the file it was
// read from.
func validateCrateVersion(version, path string) error {
	if _, err := semver.StrictNewVersion(version); err != nil {
		return fmt.Errorf("version %q in %s is not a valid semver: %w", version, path, err)
	}
	return nil
}

// validateAPIVersion rejects an apiVersion that does not match
// ^v\d+(alpha\d+|beta\d+)?$, naming the file it was read from.
func validateAPIVersion(apiVersion, path string) error {
	if !naming.IsValidAPIVersion(apiVersion) {
		return fmt.Errorf("apiVersion %q in %s is invalid, must match %s", apiVersion, path, naming.APIVersionPattern())
	}
	if len(apiVersion) > naming.MaxLabelValueLen {
		return fmt.Errorf("apiVersion %q in %s is too long: label values must be <= %d characters", apiVersion, path, naming.MaxLabelValueLen)
	}
	return nil
}

// validateDefinitionName rejects a rendered definition with empty
// metadata.name, naming the file it was rendered from.
func validateDefinitionName(def map[string]interface{}, path string) error {
	metadata, ok := def["metadata"].(map[string]interface{})
	if ok {
		if name, ok := metadata["name"].(string); ok && name != "" {
			if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
				return fmt.Errorf("definition rendered from %s has invalid metadata.name %q: %s", path, name, strings.Join(errs, "; "))
			}
			if len(name) > naming.MaxLabelValueLen {
				return fmt.Errorf("definition rendered from %s has metadata.name %q longer than %d characters; crate references use it as a label value", path, name, naming.MaxLabelValueLen)
			}
			return nil
		}
	}
	return fmt.Errorf("definition rendered from %s has an empty metadata.name", path)
}

// validateDefinitionsNotEmpty rejects a line whose definitions/ directory
// contains no files, naming the directory.
func validateDefinitionsNotEmpty(names []string, dirPath string) error {
	if len(names) == 0 {
		return fmt.Errorf("%s has no definitions", dirPath)
	}
	return nil
}

// validateLines rejects a crate that declares no API lines.
func validateLines(lines map[string]Line) error {
	if len(lines) == 0 {
		return fmt.Errorf("crate declares no API lines")
	}
	return nil
}

// ValidateSource rejects a module source without a valid name or an exact
// semver version, naming where it was read from. A range is refused: the
// crate version locks what it installs.
func ValidateSource(src Source, path string) error {
	if src.Name == "" {
		return fmt.Errorf("source.name in %s must not be empty", path)
	}
	if errs := validation.IsDNS1123Label(src.Name); len(errs) > 0 {
		return fmt.Errorf("source.name %q in %s is invalid: %s", src.Name, path, strings.Join(errs, "; "))
	}
	if src.Version == "" {
		return fmt.Errorf("source.version in %s must not be empty; a module is named at an exact version", path)
	}
	if err := validateCrateVersion(src.Version, path+" source"); err != nil {
		return fmt.Errorf("%w; a module is named at an exact version", err)
	}
	return nil
}
