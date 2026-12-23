package brand

import "testing"

func TestNameAndVersionAreSet(t *testing.T) {
	if Name == "" {
		t.Error("Name is empty")
	}
	if Version() == "" {
		t.Error("Version is empty")
	}
}
