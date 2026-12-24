package notify

import (
	"reflect"
	"slices"
	"testing"
)

// TestServiceExposesFourMethods checks that Service has exactly the four
// methods shared by other modules.
func TestServiceExposesFourMethods(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeOf((*Service)(nil)).Elem()
	names := make([]string, typ.NumMethod())
	for i := range typ.NumMethod() {
		names[i] = typ.Method(i).Name
	}
	slices.Sort(names)
	want := []string{"Publish", "ReadStates", "SetAnomalyStates", "Shelved"}
	if !slices.Equal(names, want) {
		t.Errorf("Service methods = %v, want %v", names, want)
	}
}
