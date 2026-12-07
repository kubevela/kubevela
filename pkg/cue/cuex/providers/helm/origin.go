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

package helm

import (
	neturl "net/url"

	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// redactURL returns u without userinfo, query or fragment, for logs and errors.
func redactURL(u string) string {
	parsed, err := neturl.Parse(u)
	// An opaque URL (https:user:pass@host) keeps its userinfo in Opaque, which clearing User
	// does not touch.
	if err != nil || parsed.Opaque != "" {
		return "<unparsable URL>"
	}
	// With no host (https:/user:pass@host/x, its userinfo percent-encoded or not) what
	// follows the scheme is parsed into the path. A repository or chart URL needs a host, so
	// one without is not echoed at all.
	if parsed.Host == "" {
		return "<unparsable URL>"
	}
	parsed.User, parsed.RawQuery, parsed.Fragment = nil, "", ""
	return parsed.String()
}

// withoutIdentity returns opts without the credentials that identify the
// client, for a request to another origin. Trust settings stay.
func withoutIdentity(opts *common.HTTPOption) *common.HTTPOption {
	if opts == nil {
		return nil
	}
	c := *opts
	c.Username, c.Password, c.BearerToken, c.CertFile, c.KeyFile = "", "", "", "", ""
	return &c
}

// schemeOf returns rawURL's scheme, or "" when it does not parse.
func schemeOf(rawURL string) string {
	u, err := neturl.Parse(rawURL)
	if err != nil {
		return ""
	}
	return u.Scheme
}
