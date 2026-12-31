/*
Copyright 2026.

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

package v1alpha1

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// The program reads these kinds with the Go types of Kuratio for the cluster.
// So every field here must be there too, with the same name and form.
func TestSharedTypesHoldEverything(t *testing.T) {
	for name, c := range map[string]struct{ narrow, shared any }{
		"Check":       {&KuratioAppCheck{}, &kur8iov1alpha1.KuratioCheck{}},
		"Runbook":     {&KuratioAppRunbook{}, &kur8iov1alpha1.KuratioRunbook{}},
		"Incident":    {&KuratioAppIncident{}, &kur8iov1alpha1.KuratioIncident{}},
		"Remediation": {&KuratioAppRemediation{}, &kur8iov1alpha1.KuratioRemediation{}},
		"Policy":      {&KuratioAppPolicy{}, &kur8iov1alpha1.KuratioPolicy{}},
	} {
		t.Run(name, func(t *testing.T) {
			fill(t, reflect.ValueOf(c.narrow).Elem(), name)
			in, err := json.Marshal(c.narrow)
			if err != nil {
				t.Fatal(err)
			}
			dec := json.NewDecoder(strings.NewReader(string(in)))
			dec.DisallowUnknownFields()
			if err := dec.Decode(c.shared); err != nil {
				t.Fatalf("the shared type does not take it: %v\n%s", err, in)
			}
			out, err := json.Marshal(c.shared)
			if err != nil {
				t.Fatal(err)
			}
			var a, b any
			if json.Unmarshal(in, &a) != nil || json.Unmarshal(out, &b) != nil {
				t.Fatal("not JSON")
			}
			if !reflect.DeepEqual(a, b) {
				t.Errorf("lost or changed on the way:\n%s\n%s", in, out)
			}
		})
	}
}

// fill sets every field to something that is not its zero value.
func fill(t *testing.T, v reflect.Value, path string) {
	t.Helper()
	switch x := v.Addr().Interface().(type) {
	case *metav1.ObjectMeta:
		x.Name, x.Namespace = "n", "ns"
		return
	case *metav1.TypeMeta:
		x.Kind, x.APIVersion = "K", GroupVersion.String()
		return
	case *metav1.Time:
		*x = metav1.Unix(1_790_000_000, 0)
		return
	case *metav1.Duration:
		x.Duration = 90_000_000_000
		return
	case *runtime.RawExtension:
		x.Raw = []byte(`{"a":"b"}`)
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int32, reflect.Int64:
		v.SetInt(7)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(t, v.Elem(), path)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(t, v.Index(0), path+"[]")
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
		e := reflect.New(v.Type().Elem()).Elem()
		fill(t, e, path+"{}")
		v.SetMapIndex(reflect.ValueOf("k").Convert(v.Type().Key()), e)
	case reflect.Struct:
		for i := range v.NumField() {
			if f := v.Type().Field(i); f.IsExported() {
				fill(t, v.Field(i), path+"."+f.Name)
			}
		}
	default:
		t.Fatalf("%s: cannot fill a %s", path, v.Kind())
	}
}
