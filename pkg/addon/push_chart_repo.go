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

package addon

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	cm "github.com/chartmuseum/helm-push/pkg/chartmuseum"

	"github.com/oam-dev/kubevela/pkg/registry/component"
)

// chartMuseumTimeout is how long one upload may take, in seconds, matching
// vela addon push's default.
const chartMuseumTimeout = 30

// PushChartRepository uploads a packaged chart archive to a ChartMuseum Helm
// chart repository as name at version, the way vela addon push does. force
// overwrites a version the repository already holds, where it allows that. A
// repository stored with the cm:// scheme is reached over HTTPS.
func PushChartRepository(_ context.Context, reg Registry, name, version string, archive []byte, force bool) error {
	src := reg.ChartRepositorySource()
	if src == nil {
		return fmt.Errorf("registry %q is not a Helm chart repository", reg.Name)
	}
	username, password := src.Credential()
	client, err := cm.NewClient(
		cm.URL(component.ChartRepositoryURL(src.URL)),
		cm.Username(username),
		cm.Password(password),
		cm.InsecureSkipVerify(src.InsecureSkipTLS),
		cm.Timeout(chartMuseumTimeout),
	)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "crate-push-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	file := filepath.Join(tmp, name+"-"+version+".tgz")
	if err := os.WriteFile(file, archive, 0o600); err != nil {
		return err
	}
	resp, err := client.UploadChartPackage(file, force)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == 201 || resp.StatusCode == 202 {
		return nil
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	return getChartMuseumError(body, resp.StatusCode)
}
