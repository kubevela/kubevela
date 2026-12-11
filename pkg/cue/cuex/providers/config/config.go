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
	"context"
	_ "embed"
	"errors"
	"net/url"
	"regexp"
	"strings"

	"github.com/oam-dev/kubevela/pkg/utils/helm"
	"github.com/oam-dev/kubevela/pkg/utils/registries"

	"github.com/kubevela/pkg/cue/cuex/providers"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/util/runtime"
	"k8s.io/klog/v2"
)

// ImageRegistryVars is the vars for image registry validation
type ImageRegistryVars struct {
	Registry string `json:"registry"`
	Auth     struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Email    string `json:"email"`
	} `json:"auth"`
	Insecure bool `json:"insecure"`
	UseHTTP  bool `json:"useHTTP"`
}

// HelmRepositoryVars is the vars for helm repository validation
type HelmRepositoryVars struct {
	URL      string `json:"url"`
	Username string `json:"username"`
	Password string `json:"password"`
	CAFile   string `json:"caFile"`
	// InsecureSkipTLSVerify turns certificate verification off; off by default.
	InsecureSkipTLSVerify bool `json:"insecureSkipTLSVerify,omitempty"`
}

// ResponseVars is the returns for resource
type ResponseVars struct {
	Result  bool   `json:"result"`
	Message string `json:"message"`
}

// ImageRegistryParams is the params for image registry
type ImageRegistryParams providers.Params[ImageRegistryVars]

// HelmRepositoryParams is the params for helm repository
type HelmRepositoryParams providers.Params[HelmRepositoryVars]

// ValidationReturns returned struct for http response
type ValidationReturns providers.Returns[ResponseVars]

// ImageRegistry .
func ImageRegistry(ctx context.Context, validationParams *ImageRegistryParams) (*ValidationReturns, error) {
	params := validationParams.Params
	imageRegistry := &registries.ImageRegistry{
		Registry: params.Registry,
		Auth:     params.Auth,
		Insecure: params.Insecure,
		UseHTTP:  params.Insecure,
	}
	registryHelper := registries.NewRegistryHelper()
	var message string
	ok, err := registryHelper.Auth(ctx, imageRegistry)
	if err != nil {
		// The message goes back to whoever wrote the config (a step's status, an admission
		// denial, the Config's status): say which registry and what status it answered, never
		// the body of its answer, which comes from wherever the config pointed the validator.
		message = registries.DescribeAuthError(params.Registry, err)
		// Not the whole registry: its Auth carries the password.
		klog.Warningf("validate image-registry %q failed, err: %s", registryForLog(imageRegistry.Registry), redactedErr(err))
	}
	return &ValidationReturns{
		Returns: ResponseVars{
			Result:  ok,
			Message: message,
		},
	}, nil
}

// HelmRepository .
func HelmRepository(ctx context.Context, validationParams *HelmRepositoryParams) (*ValidationReturns, error) {
	params := validationParams.Params
	helmRepository := &helm.Repository{
		URL:                   params.URL,
		Username:              params.Username,
		Password:              params.Password,
		CAFile:                params.CAFile,
		InsecureSkipTLSVerify: params.InsecureSkipTLSVerify,
	}
	helmHelper := helm.NewHelper()
	var message string
	ok, err := helmHelper.ValidateRepo(ctx, helmRepository)
	if err != nil {
		message = err.Error()
		// The URL may carry basic-auth userinfo; log it without.
		klog.Warningf("validate helm-repository url %q failed, err: %s", redactedURL(helmRepository.URL), redactedErr(err))
	}
	return &ValidationReturns{
		Returns: ResponseVars{
			Result:  ok,
			Message: message,
		},
	}, nil
}

// ProviderName .
const ProviderName = "config"

//go:embed config.cue
var template string

// Package .
var Package = runtime.Must(cuexruntime.NewInternalPackage(ProviderName, template, map[string]cuexruntime.ProviderFn{
	"image-registry":  cuexruntime.GenericProviderFn[ImageRegistryParams, ValidationReturns](ImageRegistry),
	"helm-repository": cuexruntime.GenericProviderFn[HelmRepositoryParams, ValidationReturns](HelmRepository),
}))

// redactedURL is u without userinfo, query or fragment (where tokens travel), or a placeholder
// when u does not parse.
func redactedURL(u string) string {
	parsed, err := url.Parse(u)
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
	parsed.User, parsed.RawQuery, parsed.ForceQuery, parsed.Fragment = nil, "", false, ""
	return parsed.String()
}

// urlInText matches a URL in free text, up to the next space or quote.
var urlInText = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s"'<>]+`)

// redactedErr is err's text for a log, with every URL in it redacted: a *url.Error names the URL
// it asked for, and other errors may quote the URL they were given, credentials included.
func redactedErr(err error) string {
	msg := err.Error()
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.URL != "" {
		msg = strings.ReplaceAll(msg, uerr.URL, redactedURL(uerr.URL))
	}
	return urlInText.ReplaceAllStringFunc(msg, redactedURL)
}

// registryForLog is an image registry's host and path for a log: a registry given with
// userinfo, with or without a scheme, is logged without it.
func registryForLog(registry string) string {
	if strings.Contains(registry, "://") {
		if parsed, err := url.Parse(registry); err == nil {
			return parsed.Host + parsed.Path
		}
		return "<unparsable registry>"
	}
	if i := strings.LastIndex(registry, "@"); i >= 0 {
		registry = registry[i+1:]
	}
	// The authenticator adds https:// to a scheme-less registry, so a query or fragment in
	// it is one too, and can carry a token.
	if i := strings.IndexAny(registry, "?#"); i >= 0 {
		registry = registry[:i]
	}
	return registry
}
