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

package signature

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"reflect"
	"strings"

	"github.com/pkg/errors"
	utiljson "k8s.io/apimachinery/pkg/util/json"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

var marshalerType = reflect.TypeOf((*json.Marshaler)(nil)).Elem()

// SpecDigest is the digest of what an Application spec makes the controller run. It is taken
// over the spec as the controller decodes it, so that what the API server does to the stored
// JSON (field order, number spelling, pruned unknown fields, nulls dropped) leaves it as it is:
//
//   - A field of the Go types that holds its zero value counts as absent. The controller cannot
//     tell the two apart, and a field a later version adds is then absent from the digest of a
//     spec signed before it.
//   - An empty list or map counts as absent, for the same reason.
//   - A pointer that is set counts as present, even to a zero value: the controller can tell
//     that from a nil one. One to a value that encodes as null does not.
//   - What a type encodes itself, such as the properties of a component (a RawExtension), is
//     decoded as the API server decodes it and encoded again with its keys sorted. Nothing in
//     it is dropped: there a false or an empty list may well mean something else than absent.
func SpecDigest(spec *v1beta1.ApplicationSpec) (string, error) {
	value, _, err := canonical(reflect.ValueOf(spec).Elem())
	if err != nil {
		return "", err
	}
	bs, err := json.Marshal(value)
	if err != nil {
		return "", errors.Wrap(err, "failed to encode the Application spec")
	}
	sum := sha256.Sum256(bs)
	return base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

// canonical is v as plain JSON values (maps, lists, strings, numbers, booleans), and whether v
// counts as absent.
func canonical(v reflect.Value) (any, bool, error) {
	if !v.IsValid() {
		return nil, true, nil
	}
	if v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return nil, true, nil
		}
		// Set, it is present, unless what it points to encodes as null: the API server stores
		// no such field, so the controller reads it back as unset.
		value, _, err := canonical(v.Elem())
		return value, value == nil, err
	}
	if v.Type().Implements(marshalerType) {
		return marshaled(v.Interface())
	}
	if reflect.PointerTo(v.Type()).Implements(marshalerType) {
		copied := reflect.New(v.Type())
		copied.Elem().Set(v)
		return marshaled(copied.Interface())
	}
	switch v.Kind() {
	case reflect.Struct:
		out := map[string]any{}
		if err := fields(v, out); err != nil {
			return nil, false, err
		}
		return out, len(out) == 0, nil
	case reflect.Map:
		if v.Len() == 0 {
			return nil, true, nil
		}
		if v.Type().Key().Kind() != reflect.String {
			return nil, false, errors.Errorf("cannot digest a map keyed by %s", v.Type().Key())
		}
		out := make(map[string]any, v.Len())
		for iter := v.MapRange(); iter.Next(); {
			value, _, err := canonical(iter.Value())
			if err != nil {
				return nil, false, err
			}
			out[iter.Key().String()] = value
		}
		return out, false, nil
	case reflect.Slice, reflect.Array:
		if v.Len() == 0 {
			return nil, true, nil
		}
		out := make([]any, v.Len())
		for i := range out {
			value, _, err := canonical(v.Index(i))
			if err != nil {
				return nil, false, err
			}
			out[i] = value
		}
		return out, false, nil
	case reflect.String:
		return v.String(), v.Len() == 0, nil
	case reflect.Bool:
		return v.Bool(), !v.Bool(), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int(), v.Int() == 0, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return v.Uint(), v.Uint() == 0, nil
	case reflect.Float32, reflect.Float64:
		return v.Float(), v.Float() == 0, nil
	default:
		return nil, false, errors.Errorf("cannot digest a value of %s", v.Type())
	}
}

// fields adds to out each field of the struct v under its JSON name, the fields of an embedded
// struct without a name of its own among them, as encoding/json does.
func fields(v reflect.Value, out map[string]any) error {
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		tag := field.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		value := v.Field(i)
		if field.Anonymous && name == "" {
			if value.Kind() == reflect.Pointer {
				if value.IsNil() {
					continue
				}
				value = value.Elem()
			}
			if value.Kind() == reflect.Struct && !value.Type().Implements(marshalerType) {
				if err := fields(value, out); err != nil {
					return err
				}
				continue
			}
		}
		if !field.IsExported() {
			continue
		}
		if name == "" {
			name = field.Name
		}
		got, absent, err := canonical(value)
		if err != nil {
			return errors.WithMessage(err, name)
		}
		if !absent {
			out[name] = got
		}
	}
	return nil
}

// marshaled is what v encodes itself as, decoded the way the API server decodes the JSON of a
// custom resource: integers as int64, other numbers as float64. An integer past int64 is a
// float64 here as it is in what the API server stores, so integers it stores alike digest alike;
// keeping the number as written would make the webhook's digest differ from the controller's.
func marshaled(v any) (any, bool, error) {
	bs, err := json.Marshal(v)
	if err != nil {
		return nil, false, err
	}
	var out any
	if err := utiljson.Unmarshal(bs, &out); err != nil {
		return nil, false, err
	}
	return out, out == nil, nil
}
