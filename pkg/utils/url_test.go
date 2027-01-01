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

package utils

import (
	"fmt"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseEndpoint(t *testing.T) {
	testCases := []struct {
		Input    string
		Output   string
		HasError bool
	}{{
		Input:  "127.0.0.1",
		Output: "https://127.0.0.1:443",
	}, {
		Input:  "http://127.0.0.1",
		Output: "http://127.0.0.1:80",
	}, {
		Input:  "127.0.0.1:6443",
		Output: "https://127.0.0.1:6443",
	}, {
		Input:  "127.0.0.1:80",
		Output: "http://127.0.0.1:80",
	}, {
		Input:  "localhost",
		Output: "https://localhost:443",
	}, {
		Input:  "https://worker-control-plane:6443",
		Output: "https://worker-control-plane:6443",
	}, {
		Input:  "https://rancher.example.com/k8s/clusters/c-m-abc",
		Output: "https://rancher.example.com:443/k8s/clusters/c-m-abc",
	}, {
		Input:  "https://rancher.example.com:8443/k8s/clusters/c-m-abc",
		Output: "https://rancher.example.com:8443/k8s/clusters/c-m-abc",
	}, {
		Input:  "https://[fd00::1]",
		Output: "https://[fd00::1]:443",
	}, {
		Input:  "https://[fd00::1]:6443/k8s/clusters/c-m-abc",
		Output: "https://[fd00::1]:6443/k8s/clusters/c-m-abc",
	}, {
		Input:  "http://rancher.example.com/k8s/clusters/c-m-abc",
		Output: "http://rancher.example.com:80/k8s/clusters/c-m-abc",
	}, {
		Input:    "ftp://127.0.0.1",
		HasError: true,
	}, {
		Input:    "invalid url",
		HasError: true,
	}}
	r := require.New(t)
	for _, testCase := range testCases {
		output, err := ParseAPIServerEndpoint(testCase.Input)
		if testCase.HasError {
			r.Error(err)
			continue
		}
		r.NoError(err)
		r.Equal(testCase.Output, output)
	}
}

func TestIsValidURL(t *testing.T) {
	type args struct {
		strURL string
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{
			name: "empty url should valid error",
			args: args{
				strURL: "",
			},
			want: false,
		},
		{
			name: "invalid url format should valid error",
			args: args{
				strURL: "invalid url",
			},
			want: false,
		},
		{
			name: "invalid scheme should valid error",
			args: args{
				strURL: "http://",
			},
			want: false,
		},
		{
			name: "invalid host should valid error",
			args: args{
				strURL: "http:// :8080",
			},
			want: false,
		},
		{
			name: "normal url should valid",
			args: args{
				strURL: "http://localhost:8080",
			},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equalf(t, tt.want, IsValidURL(tt.args.strURL), "IsValidURL(%v)", tt.args.strURL)
		})
	}
}

func TestJoinURL(t *testing.T) {
	testcase := []struct {
		baseURL     string
		subPath     string
		expectedUrl string
		err         error
	}{
		{
			baseURL:     "https://www.kubevela.com",
			subPath:     "index.yaml",
			expectedUrl: "https://www.kubevela.com/index.yaml",
			err:         nil,
		},
		{
			baseURL:     "http://www.kubevela.com",
			subPath:     "index.yaml",
			expectedUrl: "http://www.kubevela.com/index.yaml",
			err:         nil,
		},
		{
			baseURL:     "0x7f:",
			subPath:     "index.yaml",
			expectedUrl: "",
			err:         &url.Error{Op: "parse", URL: "0x7f:", Err: fmt.Errorf("first path segment in URL cannot contain colon")},
		},
	}

	for _, tc := range testcase {
		url, err := JoinURL(tc.baseURL, tc.subPath)
		assert.Equal(t, tc.expectedUrl, url)
		assert.Equal(t, tc.err, err)
	}
}

func TestRedactURLUserinfo(t *testing.T) {
	for in, want := range map[string]string{
		"list tags of https://git:s3cret@git.example.com/team.git: authentication required": "list tags of https://git.example.com/team.git: authentication required",
		"get https://tok3n@charts.example.com/index.yaml: 401":                              "get https://charts.example.com/index.yaml: 401",
		`Get "http://u:p@a.example.com/x" and cm://v:w@b.example.com`:                       `Get "http://a.example.com/x" and cm://b.example.com`,
		"https://git.example.com/team.git":                                                  "https://git.example.com/team.git",
		"clone https://user:p@ss@git.example.com/team.git failed":                           "clone https://git.example.com/team.git failed",
		"mail ops@example.com about git@github.com:org/repo.git":                            "mail ops@example.com about git@github.com:org/repo.git",
		"fetch https://bot:ab/cd@git.example.com/org/repo.git: 403":                         "fetch https://git.example.com/org/repo.git: 403",
		"fetch https://bot:a?b#c@git.example.com/org/repo.git":                              "fetch https://git.example.com/org/repo.git",
		"pull oci://bot:p/w@ghcr.io/org/kit@sha256:abc failed":                              "pull oci://ghcr.io/org/kit@sha256:abc failed",
		"https://host.example.com:8443/org/repo@v1":                                         "https://host.example.com:8443/org/repo@v1",
		"oci://ghcr.io/org/kit@sha256:abc":                                                  "oci://ghcr.io/org/kit@sha256:abc",
		"fetch https://bot:123/x@git.example.com/org/repo.git":                              "fetch https://git.example.com/org/repo.git",
		"https://[2001:db8::1]/repo@v1":                                                     "https://[2001:db8::1]/repo@v1",
		"https://a.example.com/x?next=https://u:p@b.example.com/y":                          "https://a.example.com/x?next=https://b.example.com/y",
		"https://u:p@a.example.com/x?next=https://v:q@b.example.com/y":                      "https://a.example.com/x?next=https://b.example.com/y",
		"https://a.example.com:8443/x?next=https://u:p@b.example.com/y":                     "https://a.example.com:8443/x?next=https://b.example.com/y",
		"https://user:pa/ss://x@evil.example.com/repo":                                      "https://evil.example.com/repo",
		"fetch https://bot:123/x@registry:5000/repo":                                        "fetch https://registry:5000/repo",
		"https://registry:5000/org/repo@v1":                                                 "https://registry:5000/org/repo@v1",
	} {
		assert.Equal(t, want, RedactURLUserinfo(in), in)
	}
}

func TestRedactRegistryURL(t *testing.T) {
	for in, want := range map[string]string{
		"kituser:s3cret@oci.example.com/crates":            "oci.example.com/crates",
		"tok3n@oci.example.com/crates":                     "oci.example.com/crates",
		"oci://kituser:s3cret@oci.example.com/crates":      "oci://oci.example.com/crates",
		"https://git:tok3n@github.com/org/team":            "https://github.com/org/team",
		"oci.example.com/crates":                           "oci.example.com/crates",
		"oci.example.com/crates/kit@sha256:abc":            "oci.example.com/crates/kit@sha256:abc",
		"oci://kituser:s3cret/pass@oci.example.com/crates": "oci://oci.example.com/crates",
		"kituser:s3cret/pass@oci.example.com/crates":       "oci.example.com/crates",
		"kituser:pa://ss@oci.example.com/crates":           "oci.example.com/crates",
		"oci://oci.example.com/crates/kit@sha256:abc":      "oci://oci.example.com/crates/kit@sha256:abc",
		"": "",
	} {
		assert.Equal(t, want, RedactRegistryURL(in), in)
	}
}
