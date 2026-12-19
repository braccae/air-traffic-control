package ansibleapi

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestResolveSafePlaybookPathRejectsRootEscape covers the containment check in
// resolveSafePlaybookPath. The filesystem root is the only directory where
// filepath.Join(absDir, name) drops the separator the check looks for, because
// "/" + "/" still cleans to "/".
func TestResolveSafePlaybookPathRejectsRootEscape(t *testing.T) {
	_, err := ReadPlaybook(string(filepath.Separator), "site.yml")
	if err == nil || !strings.Contains(err.Error(), "path traversal") {
		t.Fatalf("ReadPlaybook from the filesystem root error = %v, want a path traversal rejection", err)
	}
}
