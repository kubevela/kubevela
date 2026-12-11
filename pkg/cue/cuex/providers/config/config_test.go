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

package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/klog/v2"

	"github.com/oam-dev/kubevela/pkg/utils/registries/registriestest"
)

func TestImageRegistry(t *testing.T) {
	ctx := context.Background()
	host := registriestest.NewServer(t, "guest", "guest")
	testCases := []struct {
		name             string
		validationParams *ImageRegistryParams
		expectResult     bool
	}{
		{
			name: "Should authenticate with correct credential",
			validationParams: &ImageRegistryParams{
				Params: ImageRegistryVars{
					Registry: host,
					Auth: struct {
						Username string `json:"username"`
						Password string `json:"password"`
						Email    string `json:"email"`
					}{
						Username: "guest", Password: "guest",
					},
					Insecure: true,
					UseHTTP:  false,
				},
			},
			expectResult: true,
		},
		{
			name: "Shouldn't authenticate with incorrect credentials",
			validationParams: &ImageRegistryParams{
				Params: ImageRegistryVars{
					Registry: host,
					Auth: struct {
						Username string `json:"username"`
						Password string `json:"password"`
						Email    string `json:"email"`
					}{
						Username: "foo", Password: "bar",
					},
					Insecure: true,
					UseHTTP:  false,
				},
			},
			expectResult: false,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			_v, err := ImageRegistry(ctx, testCase.validationParams)
			require.NoError(t, err)
			require.Equal(t, testCase.expectResult, _v.Returns.Result)
		})
	}
}

func TestImageRegistryMessage(t *testing.T) {
	const body = "internal-service-body-marker"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	params := &ImageRegistryParams{Params: ImageRegistryVars{Registry: host, Insecure: true}}
	v, err := ImageRegistry(context.Background(), params)
	require.NoError(t, err)
	require.False(t, v.Returns.Result)
	require.NotContains(t, v.Returns.Message, body, "what the registry answered is not handed back to the config's author")
	require.Contains(t, v.Returns.Message, "HTTP 500")
}

func TestImageRegistryLogsNoPassword(t *testing.T) {
	const password = "pa55w0rd-marker"
	var logged bytes.Buffer
	klog.LogToStderr(false)
	klog.SetOutput(&logged)
	t.Cleanup(func() {
		klog.SetOutput(io.Discard)
		klog.LogToStderr(true)
	})
	host := registriestest.NewServer(t, "guest", "guest")
	params := &ImageRegistryParams{Params: ImageRegistryVars{Registry: host, Insecure: true}}
	params.Params.Auth.Username = "someone"
	params.Params.Auth.Password = password
	params.Params.Auth.Email = "someone@example.com"
	v, err := ImageRegistry(context.Background(), params)
	require.NoError(t, err)
	require.False(t, v.Returns.Result, "precondition: the sign-in fails, so the failure is logged")
	klog.Flush()
	require.Contains(t, logged.String(), "validate image-registry")
	require.Contains(t, logged.String(), host)
	require.NotContains(t, logged.String(), password)
	require.NotContains(t, v.Returns.Message, password)
}

func TestHelmRepository(t *testing.T) {
	ctx := context.Background()
	svr := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = fmt.Fprintf(writer, "corrupted")
	}))
	defer svr.Close()
	testCases := []struct {
		name             string
		validationParams *HelmRepositoryParams
		expectResult     bool
	}{
		{
			name: "Should authenticate with correct credential",
			validationParams: &HelmRepositoryParams{
				Params: HelmRepositoryVars{
					URL: "https://kubevela.github.io/charts",
				},
			},
			expectResult: true,
		},
		{
			name: "Shouldn't authenticate with incorrect helm repo URL",
			validationParams: &HelmRepositoryParams{
				Params: HelmRepositoryVars{
					URL: svr.URL,
				},
			},
			expectResult: false,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			_v, err := HelmRepository(ctx, testCase.validationParams)
			require.NoError(t, err)
			require.Equal(t, testCase.expectResult, _v.Returns.Result)
		})
	}
}

// A repository URL's password stays out of the validation log line.
func TestRedactedURL(t *testing.T) {
	got := redactedURL("https://ci:hunter2@charts.example.com/stable")
	if strings.Contains(got, "hunter2") || !strings.Contains(got, "charts.example.com/stable") {
		t.Fatalf("redactedURL kept the password or lost the location: %q", got)
	}
	got = redactedURL("https://ci:hunter2@charts.example.com/stable?token=s3cret#frag")
	if strings.Contains(got, "ci") && strings.Contains(got, "@") || strings.Contains(got, "s3cret") || strings.Contains(got, "frag") {
		t.Fatalf("redactedURL kept userinfo, query or fragment: %q", got)
	}
	if got := redactedURL("https:/ci%3Ahunter2%40charts.example.com/stable"); strings.Contains(got, "hunter2") {
		t.Fatalf("redactedURL kept percent-encoded userinfo in a host-less URL: %q", got)
	}
	if got := redactedURL("https:/ci:hunter2@charts.example.com/stable"); strings.Contains(got, "hunter2") {
		t.Fatalf("redactedURL kept userinfo parsed into the path: %q", got)
	}
	if got := redactedURL("https:ci:hunter2@charts.example.com/stable"); strings.Contains(got, "hunter2") {
		t.Fatalf("redactedURL kept an opaque URL's userinfo: %q", got)
	}
	if got := redactedURL("://bad"); got != "<unparsable URL>" {
		t.Fatalf("redactedURL(%q) = %q", "://bad", got)
	}
}

// A failed request's error names the URL it asked for; the log gets it without credentials.
func TestRedactedErr(t *testing.T) {
	err := &url.Error{Op: "Get", URL: "https://ci:hunter2@charts.example.com/index.yaml?token=s3cret", Err: errors.New("connection refused")}
	got := redactedErr(fmt.Errorf("validating: %w", err))
	if strings.Contains(got, "hunter2") || strings.Contains(got, "s3cret") || !strings.Contains(got, "connection refused") {
		t.Fatalf("redactedErr = %q", got)
	}
	got = redactedErr(fmt.Errorf("helm repository URL %q has no host", "https://x/?apikey=s3cret&q=1#frag"))
	if strings.Contains(got, "s3cret") || strings.Contains(got, "frag") || !strings.Contains(got, "has no host") {
		t.Fatalf("redactedErr kept a URL's query in a plain error: %q", got)
	}
	got = redactedErr(errors.New("dial https://ci:hunter2@charts.example.com/x failed"))
	if strings.Contains(got, "hunter2") || !strings.Contains(got, "charts.example.com/x") {
		t.Fatalf("redactedErr kept userinfo in a plain error: %q", got)
	}
	if got := redactedErr(errors.New("plain")); got != "plain" {
		t.Fatalf("redactedErr(plain) = %q", got)
	}
}

// A registry given with userinfo and no scheme is still logged without it.
func TestRegistryForLog(t *testing.T) {
	for in, want := range map[string]string{
		"registry.example.com":                    "registry.example.com",
		"ci:hunter2@registry.example.com":         "registry.example.com",
		"https://ci:hunter2@registry.example.com": "registry.example.com",
		"registry.example.com/team":               "registry.example.com/team",
		"registry.example.com?token=s3cret#frag":  "registry.example.com",
	} {
		if got := registryForLog(in); got != want {
			t.Errorf("registryForLog(%q) = %q, want %q", in, got, want)
		}
	}
}
