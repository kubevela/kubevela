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

package resourcekeeper

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

func TestNamespaceAdmissionHandler_Validate(t *testing.T) {
	AllowCrossNamespaceResource = false
	defer func() {
		AllowCrossNamespaceResource = true
	}()
	handler := &NamespaceAdmissionHandler{
		app: &v1beta1.Application{ObjectMeta: v1.ObjectMeta{Namespace: "test"}},
	}
	objs := []*unstructured.Unstructured{{
		Object: map[string]interface{}{
			"metadata": map[string]interface{}{
				"name":      "demo",
				"namespace": "demo",
			},
		},
	}}
	err := handler.Validate(context.Background(), objs)
	r := require.New(t)
	r.NotNil(err)
	r.Contains(err.Error(), "forbidden resource")
	AllowCrossNamespaceResource = true
	r.NoError(handler.Validate(context.Background(), objs))
}

func TestResourceTypeAdmissionHandler_Validate(t *testing.T) {
	defer func() {
		AllowResourceTypes = ""
	}()
	r := require.New(t)
	objs := []*unstructured.Unstructured{{
		Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "Secret",
			"metadata": map[string]interface{}{
				"name":      "demo",
				"namespace": "demo",
			},
		},
	}}
	AllowResourceTypes = "blacklist:Service.v1,Secret.v1"
	err := (&ResourceTypeAdmissionHandler{}).Validate(context.Background(), objs)
	r.NotNil(err)
	r.Contains(err.Error(), "forbidden resource")
	AllowResourceTypes = "blacklist:ConfigMap.v1,Deployment.v1.apps"
	r.NoError((&ResourceTypeAdmissionHandler{}).Validate(context.Background(), objs))
	AllowResourceTypes = "whitelist:ConfigMap.v1,Deployment.v1.apps"
	err = (&ResourceTypeAdmissionHandler{}).Validate(context.Background(), objs)
	r.NotNil(err)
	r.Contains(err.Error(), "forbidden resource")
	AllowResourceTypes = "whitelist:Service.v1,Secret.v1"
	r.NoError((&ResourceTypeAdmissionHandler{}).Validate(context.Background(), objs))
}

func TestResourceTypeAdmissionHandler_ValidateGroupKind(t *testing.T) {
	defer func() {
		AllowResourceTypes = ""
	}()
	newObj := func(apiVersion, kind string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": apiVersion,
			"kind":       kind,
			"metadata": map[string]interface{}{
				"name":      "demo",
				"namespace": "demo",
			},
		}}
	}
	testCases := map[string]struct {
		allowResourceTypes string
		obj                *unstructured.Unstructured
		allowed            bool
	}{
		"blacklist refuses the listed version": {
			allowResourceTypes: "blacklist:HorizontalPodAutoscaler.v2.autoscaling",
			obj:                newObj("autoscaling/v2", "HorizontalPodAutoscaler"),
		},
		"blacklist refuses another version of the same group and kind": {
			allowResourceTypes: "blacklist:HorizontalPodAutoscaler.v2.autoscaling",
			obj:                newObj("autoscaling/v1", "HorizontalPodAutoscaler"),
		},
		"blacklist refuses a core kind": {
			allowResourceTypes: "blacklist:Secret.v1",
			obj:                newObj("v1", "Secret"),
		},
		"blacklist matches a kind written in another case": {
			allowResourceTypes: "blacklist:secret.v1",
			obj:                newObj("v1", "Secret"),
		},
		"blacklist reads the core group by name in any case": {
			allowResourceTypes: "blacklist:Secret.v1.CORE",
			obj:                newObj("v1", "Secret"),
		},
		"blacklist reads the core group by name": {
			allowResourceTypes: "blacklist:Secret.v1.core",
			obj:                newObj("v1", "Secret"),
		},
		"blacklist allows the same kind in another group": {
			allowResourceTypes: "blacklist:Secret.v1",
			obj:                newObj("foo.io/v1", "Secret"),
			allowed:            true,
		},
		"blacklist refuses another version of a dotted group": {
			allowResourceTypes: "blacklist:Ingress.v1.networking.k8s.io",
			obj:                newObj("networking.k8s.io/v1beta1", "Ingress"),
		},
		"blacklist allows the same kind in another dotted group": {
			allowResourceTypes: "blacklist:Ingress.v1.networking.k8s.io",
			obj:                newObj("extensions/v1beta1", "Ingress"),
			allowed:            true,
		},
		"blacklist allows another kind in the same group": {
			allowResourceTypes: "blacklist:Ingress.v1.networking.k8s.io",
			obj:                newObj("networking.k8s.io/v1", "NetworkPolicy"),
			allowed:            true,
		},
		"whitelist allows the listed version": {
			allowResourceTypes: "whitelist:HorizontalPodAutoscaler.v2.autoscaling",
			obj:                newObj("autoscaling/v2", "HorizontalPodAutoscaler"),
			allowed:            true,
		},
		"whitelist refuses another version": {
			allowResourceTypes: "whitelist:HorizontalPodAutoscaler.v2.autoscaling",
			obj:                newObj("autoscaling/v1", "HorizontalPodAutoscaler"),
		},
		"spaces and empty entries are ignored": {
			allowResourceTypes: " blacklist: Secret.v1 , ",
			obj:                newObj("v1", "Secret"),
		},
		"spaces and empty entries do not refuse other kinds": {
			allowResourceTypes: " blacklist: Secret.v1 , ",
			obj:                newObj("v1", "ConfigMap"),
			allowed:            true,
		},
		"a value without a known prefix refuses everything": {
			allowResourceTypes: "Deployment.v1.apps",
			obj:                newObj("v1", "ConfigMap"),
		},
		"empty value allows everything": {
			allowResourceTypes: "",
			obj:                newObj("v1", "Secret"),
			allowed:            true,
		},
		"blank value allows everything": {
			allowResourceTypes: "  ",
			obj:                newObj("v1", "Secret"),
			allowed:            true,
		},
	}
	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			AllowResourceTypes = tc.allowResourceTypes
			err := (&ResourceTypeAdmissionHandler{}).Validate(context.Background(), []*unstructured.Unstructured{tc.obj})
			if tc.allowed {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), "forbidden resource")
		})
	}
}

func TestValidateAllowResourceTypes(t *testing.T) {
	defer func() {
		AllowResourceTypes = ""
	}()
	testCases := map[string]struct {
		value   string
		wantErr bool
	}{
		"empty":                    {value: ""},
		"whitelist":                {value: "whitelist:Service.v1,Deployment.v1.apps"},
		"blacklist":                {value: "blacklist:Secret.v1,Ingress.v1.networking.k8s.io"},
		"spaces and empty entries": {value: " blacklist: Secret.v1 , "},
		"no prefix":                {value: "Deployment.v1.apps", wantErr: true},
		"capitalised prefix":       {value: "Whitelist:Secret.v1", wantErr: true},
		"wrong separator":          {value: "blacklist;Secret.v1", wantErr: true},
		"entry without version":    {value: "blacklist:Deployment", wantErr: true},
		"whitelist entry without version, which allows nothing": {value: "whitelist:Deployment"},
		"blacklist entry without version before a dotted group": {value: "blacklist:Ingress.networking.k8s.io", wantErr: true},
		"blacklist entry with a slash in the version":           {value: "blacklist:Deployment.v1/apps", wantErr: true},
		"blacklist entry with a slash in the group":             {value: "blacklist:Deployment.v1.apps/v1", wantErr: true},
		"blacklist entry holding a second prefix":               {value: "blacklist:Secret.v1, whitelist:Foo.v1", wantErr: true},
		"blacklist entry with a trailing dot":                   {value: "blacklist:Secret.v1.", wantErr: true},
		"blacklist entry with a trailing dot after the group":   {value: "blacklist:Deployment.v1.apps.", wantErr: true},
		"blacklist entry with a slash in the kind":              {value: "blacklist:apps/Deployment.v1", wantErr: true},
		"blacklist entry with a colon in the group":             {value: "blacklist:Deployment.v1.apps:x", wantErr: true},
		"blacklist entry with an upper case version":            {value: "blacklist:Secret.V1", wantErr: true},
		"blacklist entry with a version without a number":       {value: "blacklist:Secret.vbeta1", wantErr: true},
		"blacklist entry with a dash in the version":            {value: "blacklist:Secret.v1beta-1", wantErr: true},
		"blacklist entry with a dash in the kind and group":     {value: "blacklist:My-Kind.v1.cert-manager.io"},
		"blacklist entry with an upper case group":              {value: "blacklist:Deployment.v1.Apps"},
	}
	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			AllowResourceTypes = tc.value
			err := ValidateAllowResourceTypes()
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}
