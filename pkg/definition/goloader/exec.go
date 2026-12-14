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
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// credentialEnvPrefixes and credentialEnvNames name environment variables
// that carry cluster, cloud or source-host credentials, or locate the
// in-cluster API server. Definition code has no use for them, so they are
// withheld from the programs built from a definition module (the build
// itself, which runs none of the module's code, still sees them so private
// modules resolve). Everything else (PATH, HOME, GO*, proxies, git and SSH
// settings, CGO/CC) is passed through.
var credentialEnvPrefixes = []string{
	"AWS_",
	"AZURE_",
	"ARM_", // Azure Resource Manager (terraform azurerm)
	"GOOGLE_",
	"GCLOUD_",
	"CLOUDSDK_",
	"ALIBABA_CLOUD_",
	"ALICLOUD_",
	"TENCENTCLOUD_",
	"HUAWEICLOUD_",
	"IBMCLOUD_",
	"DIGITALOCEAN_",
	"OCI_CLI_",
	"VAULT_",
	"OS_",                 // OpenStack
	"HCLOUD_",             // Hetzner Cloud
	"LINODE_",             // Linode
	"SCW_",                // Scaleway
	"CLOUDFLARE_",         // Cloudflare
	"TF_VAR_",             // Terraform input variables, often secrets
	"TF_TOKEN_",           // Terraform registry tokens
	"GH_",                 // GitHub CLI (GH_TOKEN, GH_ENTERPRISE_TOKEN)
	"GITLAB_",             // GitLab tokens
	"KUBERNETES_SERVICE_", // in-cluster API server address (client-go rest.InClusterConfig)
	"KUBERNETES_PORT",
}

var credentialEnvNames = map[string]bool{
	"KUBECONFIG":              true,
	"GITHUB_TOKEN":            true,
	"GITHUB_PAT":              true,
	"GITHUB_ENTERPRISE_TOKEN": true,
	"CI_JOB_TOKEN":            true,
	"BITBUCKET_TOKEN":         true,
	"NPM_TOKEN":               true,
	"DOCKER_AUTH_CONFIG":      true,
}

// moduleCodeEnv returns env without cluster and cloud credentials, for a
// program that runs definition module code. KUBECONFIG is pointed at the
// null device so that client-go does not fall back to ~/.kube/config, and
// without KUBERNETES_SERVICE_HOST/PORT client-go does not fall back to a
// pod's service account either.
func moduleCodeEnv(env []string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		key := name
		if runtime.GOOS == "windows" {
			key = strings.ToUpper(name)
		}
		if credentialEnvNames[key] {
			continue
		}
		drop := false
		for _, p := range credentialEnvPrefixes {
			if strings.HasPrefix(key, p) {
				drop = true
				break
			}
		}
		if !drop {
			out = append(out, kv)
		}
	}
	return append(out, "KUBECONFIG="+os.DevNull)
}

// runModuleProgram builds the Go program target (a file or package path,
// relative to dir) and runs it in dir. Building needs the caller's full
// environment (private module credentials, GOAUTH helpers) but runs none
// of the module's code; the built program, which runs the module's init
// functions and definition constructors, gets moduleCodeEnv instead.
// Errors are reported as "<prefix>: <stderr>: <err>", as `go run` was.
func runModuleProgram(dir, target, prefix string, extraEnv ...string) (string, error) {
	binDir, err := os.MkdirTemp("", "vela-def-bin-*")
	if err != nil {
		return "", fmt.Errorf("failed to create build directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(binDir) }()
	bin := filepath.Join(binDir, "generator")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}

	var stderr bytes.Buffer
	buildCmd := exec.Command("go", "build", "-o", bin, target) //nolint:gosec // G204: target is a generated program or the module's cmd/register
	buildCmd.Dir = dir
	buildCmd.Env = append(os.Environ(), extraEnv...)
	buildCmd.Stderr = &stderr
	if err := buildCmd.Run(); err != nil {
		return "", fmt.Errorf("%s: %s: %w", prefix, stderr.String(), err)
	}

	var stdout bytes.Buffer
	stderr.Reset()
	runCmd := exec.Command(bin) //nolint:gosec // G204: bin was just built from the module
	runCmd.Dir = dir
	runCmd.Env = append(moduleCodeEnv(os.Environ()), extraEnv...)
	runCmd.Stdout = &stdout
	runCmd.Stderr = &stderr
	if err := runCmd.Run(); err != nil {
		return "", fmt.Errorf("%s: %s: %w", prefix, stderr.String(), err)
	}
	return stdout.String(), nil
}
