package settingsframework_test

import (
	"testing"

	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

func TestFieldOptions_DefaultMinAndMax(t *testing.T) {
	field := settingsframework.StringField("name", "Name", "constructed",
		settingsframework.WithDefault("overridden"),
		settingsframework.WithRequired(true),
	)
	if got := field.Default; got != "overridden" {
		t.Fatalf("WithDefault = %#v, want overridden", got)
	}
	if !field.Required {
		t.Fatal("WithRequired(true) did not mark the field required")
	}

	bounded := settingsframework.IntField("count", "Count", 5,
		settingsframework.WithMin(2),
		settingsframework.WithMax(9),
	)
	if bounded.Min == nil || *bounded.Min != 2 {
		t.Fatalf("WithMin = %v, want 2", bounded.Min)
	}
	if bounded.Max == nil || *bounded.Max != 9 {
		t.Fatalf("WithMax = %v, want 9", bounded.Max)
	}

	// Nil options are ignored rather than dereferenced.
	withNil := settingsframework.StringField("plain", "Plain", "", nil)
	if withNil.Name != "plain" {
		t.Fatalf("nil option changed the field: %+v", withNil)
	}
}
