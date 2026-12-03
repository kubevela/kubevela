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

package component

import (
	"context"
	"strings"

	"github.com/pkg/errors"
)

// ociChartTagLister lists a repository's tags over a chosen transport. It
// mirrors ListOCITagsWithTransport rather than ociTagLister because a push
// target's transport comes from its own URL scheme, not from a caller flag.
type ociChartTagLister func(ctx context.Context, repoRef, host, username, password string, plainHTTP bool) ([]string, error)

// chartTagLister lists a repository's tags. It is a package variable so tests
// can substitute a fake; production always uses ListOCITagsWithTransport.
var chartTagLister ociChartTagLister = func(ctx context.Context, repoRef, host, username, password string, plainHTTP bool) ([]string, error) {
	if plainHTTP {
		return ListOCITagsWithPlainHTTP(ctx, repoRef, host, username, password)
	}
	return ListOCITags(ctx, repoRef, host, username, password)
}

// ociTagListerForTest swaps the package tag lister and returns a function that
// restores it. It exists for tests in this package only.
func ociTagListerForTest(fn ociChartTagLister) func() {
	previous := chartTagLister
	chartTagLister = fn
	return func() { chartTagLister = previous }
}

// ociURLIsPlainHTTP reports whether a registry URL asks for plain HTTP. The
// push path has no --use-http flag to consult (unlike PushCmd), so the
// transport is taken from the URL's own scheme: an in-process test registry
// configured as "http://..." is reached over HTTP, and everything else keeps
// TLS. A TLS registry port-forwarded to localhost is therefore never
// silently downgraded.
func ociURLIsPlainHTTP(rawURL string) bool {
	return strings.HasPrefix(strings.ToLower(rawURL), "http://")
}

// OCIChartRef returns the full OCI reference a crate chart publishes to,
// "<host>[/<prefix>]/<name>:<tag>". It is exported so a caller can print the
// target before pushing.
func OCIChartRef(reg Registry, name, tag string) (string, error) {
	oci := reg.OCIChartSource()
	if oci == nil {
		return "", errors.Errorf("registry %q is not an OCI registry", reg.Name)
	}
	repoRef, _ := OCIRepoRef(oci.URL, name)
	return repoRef + ":" + tag, nil
}

// PushOCIChart pushes a packaged Helm chart archive to reg as name:version.
// It is the push counterpart of PullOCIChartFiles and uses the same reference
// construction and the same authenticated Helm registry client, so a crate
// published here is pulled by the crate fetch unchanged.
func PushOCIChart(ctx context.Context, reg Registry, name, version string, archive []byte) error {
	oci := reg.OCIChartSource()
	if oci == nil {
		return errors.Errorf("registry %q is not an OCI registry", reg.Name)
	}
	repoRef, host := OCIRepoRef(oci.URL, name)
	ref := repoRef + ":" + version
	_, err := AwaitOCICall(ctx, func() (struct{}, error) {
		client, err := NewOCIClientWithPlainHTTP(host, oci.Username, oci.Token, ociURLIsPlainHTTP(oci.URL))
		if err != nil {
			return struct{}{}, err
		}
		if _, err := client.Push(archive, ref); err != nil {
			return struct{}{}, errors.Wrapf(err, "failed to push chart %s", ref)
		}
		return struct{}{}, nil
	})
	return err
}

// OCIChartTagExists reports whether tag is already published for name in reg.
// A repository that does not exist yet is reported as "no such tag" rather
// than an error: the first publish of a crate is exactly that case.
func OCIChartTagExists(ctx context.Context, reg Registry, name, tag string) (bool, error) {
	oci := reg.OCIChartSource()
	if oci == nil {
		return false, errors.Errorf("registry %q is not an OCI registry", reg.Name)
	}
	repoRef, host := OCIRepoRef(oci.URL, name)
	tags, err := chartTagLister(ctx, repoRef, host, oci.Username, oci.Token, ociURLIsPlainHTTP(oci.URL))
	if err != nil {
		if IsOCIRepositoryNotFound(err) {
			return false, nil
		}
		return false, errors.Wrapf(err, "failed to list tags for %s", repoRef)
	}
	for _, published := range tags {
		if published == tag {
			return true, nil
		}
	}
	return false, nil
}

// ListOCIChartTags lists the semver tags name is published under in reg. A
// repository that does not exist yet lists none.
func ListOCIChartTags(ctx context.Context, reg Registry, name string) ([]string, error) {
	oci := reg.OCIChartSource()
	if oci == nil {
		return nil, errors.Errorf("registry %q is not an OCI registry", reg.Name)
	}
	repoRef, host := OCIRepoRef(oci.URL, name)
	tags, err := chartTagLister(ctx, repoRef, host, oci.Username, oci.Token, ociURLIsPlainHTTP(oci.URL))
	if err != nil {
		if IsOCIRepositoryNotFound(err) {
			return nil, nil
		}
		return nil, errors.Wrapf(err, "failed to list tags for %s", repoRef)
	}
	return tags, nil
}

// IsOCIRepositoryNotFound reports whether err is a registry's "this repository
// does not exist" answer. ECR reports RepositoryNotFoundException; the
// distribution API reports NAME_UNKNOWN. On a push, ECR answers the blob upload
// for a missing repository with a bare 404 and no error body, so a 404 on the
// upload endpoint is the only sign there is.
func IsOCIRepositoryNotFound(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "/blobs/uploads/") && strings.Contains(msg, "404") {
		return true
	}
	for _, marker := range []string{"name_unknown", "name unknown", "repositorynotfoundexception", "repository not found"} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// IsOCITagImmutable reports whether err is the registry refusing to move an
// existing tag. On ECR this is the repository's IMMUTABLE tag mutability
// setting, which no client flag can override.
func IsOCITagImmutable(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "imagetagalreadyexistsexception") || strings.Contains(msg, "tag is immutable") || strings.Contains(msg, "repository is immutable")
}
