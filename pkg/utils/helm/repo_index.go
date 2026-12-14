/*
Copyright 2023 The KubeVela Authors.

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

package helm

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	helmrepo "helm.sh/helm/v3/pkg/repo"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	"github.com/oam-dev/kubevela/version"
)

// IndexYaml is the index.yaml of helm repo
const IndexYaml = "index.yaml"

// repoIndexTimeout bounds one repository index fetch, from the dial to the last body byte. The
// caller's context can end it sooner.
const repoIndexTimeout = 2 * time.Minute

// maxRepoIndexBytes is the largest index.yaml LoadRepoIndex reads. The largest public indexes
// (bitnami's before it was trimmed) ran to some 20 MiB; 64 MiB leaves room for those while an
// endless or oversized body can no longer exhaust the memory of the process validating it. A var
// so tests can lower it.
var maxRepoIndexBytes int64 = 64 << 20

// LoadRepoIndex load helm repo index.
//
// The fetch runs in vela-core (config validation, addon upgrade checks) as well as in the CLI, so
// it goes through the same outbound HTTP guard as every other controller fetch: the deny list, the
// metadata, link-local and (by policy) loopback and private refusals, and the redirect checks all
// apply, the caller's context and repoIndexTimeout bound it, and the body is capped at
// maxRepoIndexBytes.
func LoadRepoIndex(ctx context.Context, u string, cred *RepoCredential) (*helmrepo.IndexFile, error) {
	indexURL, err := repoIndexURL(u)
	if err != nil {
		return nil, err
	}

	data, err := loadData(ctx, indexURL, cred)
	if err != nil {
		return nil, err
	}

	indexFile, err := loadIndex(data)
	if err != nil {
		return nil, err
	}

	return indexFile, nil
}

// repoIndexURL returns the index.yaml URL of the repository at u. The index name is joined to
// the URL's path, so a query or fragment in u stays a query or fragment rather than swallowing
// the index name and pointing the request at another path, and an escaped path (a%2Fb) keeps
// its escaping. Only http and https are accepted.
func repoIndexURL(u string) (string, error) {
	parsed, err := url.Parse(u)
	if err != nil {
		return "", err
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
	default:
		return "", fmt.Errorf("helm repository URL must use http or https, got %q", parsed.Scheme)
	}
	if parsed.Host == "" {
		return "", fmt.Errorf("helm repository URL %q has no host", parsed.Redacted())
	}
	parsed = parsed.JoinPath(IndexYaml)
	parsed.Fragment = ""
	return parsed.String(), nil
}

func loadData(ctx context.Context, u string, cred *RepoCredential) ([]byte, error) {
	if cred == nil {
		cred = &RepoCredential{}
	}
	ctx, cancel := context.WithTimeout(ctx, repoIndexTimeout)
	defer cancel()

	// Verify the server's certificate unless the caller opted out explicitly. The credentials
	// below go to whichever server completes the handshake, so an unverified one could be anyone
	// on the path.
	skipTLS := cred.InsecureSkipTLSVerify != nil && *cred.InsecureSkipTLSVerify
	opts := &common.HTTPOption{
		Username:        cred.Username,
		Password:        cred.Password,
		CaFile:          cred.CAFile,
		CertFile:        cred.CertFile,
		KeyFile:         cred.KeyFile,
		InsecureSkipTLS: skipTLS,
		UserAgent:       types.KubeVelaName + "/" + version.GitRevision,
	}
	resp, err := common.HTTPGetResponse(ctx, u, opts)
	if err != nil {
		return nil, err
	}
	//nolint:errcheck
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("fetching the helm repository index: HTTP %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxRepoIndexBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxRepoIndexBytes {
		return nil, fmt.Errorf("the helm repository index is larger than %d bytes", maxRepoIndexBytes)
	}
	return data, nil
}

// loadIndex loads an index file and does minimal validity checking.
//
// This will fail if API Version is not set (ErrNoAPIVersion) or if the unmarshal fails.
func loadIndex(data []byte) (*helmrepo.IndexFile, error) {
	i := &helmrepo.IndexFile{}
	if err := yaml.Unmarshal(data, i); err != nil {
		return i, err
	}
	i.SortEntries()
	if i.APIVersion == "" {
		return i, helmrepo.ErrNoAPIVersion
	}
	return i, nil
}
