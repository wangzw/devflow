package notify

import (
	"reflect"
	"testing"
)

// TestServiceExposesOnlyPublish checks that Service's method set is Publish alone.
func TestServiceExposesOnlyPublish(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeOf((*Service)(nil)).Elem()
	if typ.NumMethod() != 1 || typ.Method(0).Name != "Publish" {
		names := make([]string, typ.NumMethod())
		for i := range typ.NumMethod() {
			names[i] = typ.Method(i).Name
		}
		t.Errorf("Service methods = %v, want only Publish", names)
	}
}
