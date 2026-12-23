package notify

import (
	"reflect"
	"slices"
	"testing"
)

// TestServiceExposesFiveMethods checks that Service has exactly the five
// methods shared by other modules.
func TestServiceExposesFiveMethods(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeOf((*Service)(nil)).Elem()
	names := make([]string, typ.NumMethod())
	for i := range typ.NumMethod() {
		names[i] = typ.Method(i).Name
	}
	slices.Sort(names)
	want := []string{"Publish", "Published", "ReadStates", "SetAnomalyStates", "Shelved"}
	if !slices.Equal(names, want) {
		t.Errorf("Service methods = %v, want %v", names, want)
	}
}
