package env

import "testing"

func TestAppNames(t *testing.T) {
	for name, want := range map[string]bool{
		"brine-a-0123456789ab": true,
		"brine-s-0123456789ab": false,
		"brine-l-0123456789ab": false,
		"brine-a-0123456789":   false,
		"brine-x-0123456789ab": false,
	} {
		if IsAppName(name) != want {
			t.Errorf("IsAppName(%q) = %v", name, !want)
		}
	}
	if !ValidName("brine-a-0123456789ab") {
		t.Fatal("an app's container is a name Brine makes")
	}
}
