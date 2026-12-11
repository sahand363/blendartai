package tlsx

import (
	"path/filepath"
	"testing"
)

func TestSelfSignedFollowsHost(t *testing.T) {
	dir := t.TempDir()
	crt, _, err := ensureSelfSigned(dir, "1.2.3.4")
	if err != nil {
		t.Fatal(err)
	}
	if !certCovers(crt, "1.2.3.4") || certCovers(crt, "example.com") {
		t.Fatal("certCovers wrong")
	}
	if _, _, err := ensureSelfSigned(dir, "example.com"); err != nil {
		t.Fatal(err)
	}
	if !certCovers(filepath.Join(dir, "self.crt"), "example.com") {
		t.Fatal("certificate not made again for the new host")
	}
}
