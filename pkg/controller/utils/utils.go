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
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/mitchellh/hashstructure/v2"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

// GetAppNextRevision will generate the next revision name and revision number for application.
//
// Deprecated: latest+1 can name a revision that already exists when the app
// points back at an older revision. Use NextAppRevision, which also takes the
// names of the app's existing revisions (for example from
// application.GetAppRevisions) to number the next one after all of them.
func GetAppNextRevision(app *v1beta1.Application) (string, int64) {
	if app == nil {
		// should never happen
		return "", 0
	}
	var nextRevision int64 = 1
	if app.Status.LatestRevision != nil {
		// revision will always bump and increment no matter what the way user is running.
		nextRevision = app.Status.LatestRevision.Revision + 1
	}
	return ConstructRevisionName(app.Name, nextRevision), nextRevision
}

// NextAppRevision returns the name and number for the app's next revision,
// given the names of its existing revisions. The number is one more than the
// highest of the latest revision and every existing one.
//
// The latest revision alone is not enough: an app edited back to an older spec
// reuses that older revision, so its latest revision can be lower than ones
// that still exist, and latest+1 would name a revision that is already taken.
func NextAppRevision(app *v1beta1.Application, existing []string) (string, int64) {
	if app == nil {
		return "", 0
	}
	var highest int64
	if app.Status.LatestRevision != nil {
		highest = app.Status.LatestRevision.Revision
	}
	prefix := app.Name + "-v"
	for _, name := range existing {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		num, err := strconv.ParseInt(strings.TrimPrefix(name, prefix), 10, 64)
		if err == nil && num > highest {
			highest = num
		}
	}
	return ConstructRevisionName(app.Name, highest+1), highest + 1
}

// ConstructRevisionName will generate a revisionName given the componentName and revision
// will be <componentName>-v<RevisionNumber>, for example: comp-v1
func ConstructRevisionName(componentName string, revision int64) string {
	return strings.Join([]string{componentName, fmt.Sprintf("v%d", revision)}, "-")
}

// ExtractComponentName will extract the componentName from a revisionName
var ExtractComponentName = util.ExtractComponentName

// ExtractRevision will extract the revision from a revisionName
func ExtractRevision(revisionName string) (int, error) {
	splits := strings.Split(revisionName, "-")
	// check some bad revision name, eg: 5
	if len(splits) == 1 {
		return 0, errors.New(util.ErrBadRevision)
	}
	// check some bad revision name, eg: myapp-a1
	if !strings.HasPrefix(splits[len(splits)-1], "v") {
		return 0, errors.New(util.ErrBadRevision)
	}
	// the revision is the last string without the prefix "v"
	return strconv.Atoi(strings.TrimPrefix(splits[len(splits)-1], "v"))
}

// ComputeSpecHash computes the hash value of a k8s resource spec
func ComputeSpecHash(spec interface{}) (string, error) {
	// compute a hash value of any resource spec
	specHash, err := hashstructure.Hash(spec, hashstructure.FormatV2, nil)
	if err != nil {
		return "", err
	}
	specHashLabel := strconv.FormatUint(specHash, 16)
	return specHashLabel, nil
}
