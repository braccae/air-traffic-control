package contextmenu_test

import (
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/contextmenu"
)

func TestValidateTarget_EmptyAndUnknown(t *testing.T) {
	err := contextmenu.ValidateTarget("")
	if err == nil || err.Error() != "context menu target cannot be empty" {
		t.Fatalf("expected empty-target error, got: %v", err)
	}

	err = contextmenu.ValidateTarget("bogus")
	if err == nil || !strings.Contains(err.Error(), `"bogus"`) {
		t.Fatalf("expected unsupported-target error naming the target, got: %v", err)
	}
}
