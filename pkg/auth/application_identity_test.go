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

package auth

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

func TestApplicationIdentityRoundTrip(t *testing.T) {
	if _, ok := ApplicationIdentityFrom(context.Background()); ok {
		t.Fatal("a context nothing recorded on must carry no Application identity")
	}
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
		Name: "shop", Namespace: "team-a",
		Annotations: map[string]string{oam.AnnotationApplicationUsername: "alice", oam.AnnotationApplicationGroup: "devs"},
	}}
	id, ok := ApplicationIdentityFrom(WithApplicationIdentity(context.Background(), app))
	if !ok {
		t.Fatal("want the recorded identity")
	}
	if id.Name != "shop" || id.Namespace != "team-a" {
		t.Fatalf("got %s/%s, want team-a/shop", id.Namespace, id.Name)
	}
	if id.User == nil || id.User.GetName() != "alice" || len(id.User.GetGroups()) != 1 || id.User.GetGroups()[0] != "devs" {
		t.Fatalf("got user %+v, want alice in devs", id.User)
	}
}

// The identity is taken when it is recorded, so a later change to the Application object does
// not change who the reconcile acts as.
func TestApplicationIdentityIsACopy(t *testing.T) {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
		Name: "shop", Namespace: "team-a",
		Annotations: map[string]string{oam.AnnotationApplicationUsername: "alice"},
	}}
	ctx := WithApplicationIdentity(context.Background(), app)
	app.Name = "other"
	app.Annotations[oam.AnnotationApplicationUsername] = "root"
	id, _ := ApplicationIdentityFrom(ctx)
	if id.Name != "shop" || id.User.GetName() != "alice" {
		t.Fatalf("got %s as %s, want shop as alice", id.Name, id.User.GetName())
	}
}

func TestApplicationIdentityIgnoresNil(t *testing.T) {
	if _, ok := ApplicationIdentityFrom(WithApplicationIdentity(context.Background(), nil)); ok {
		t.Fatal("a nil Application records nothing")
	}
}
