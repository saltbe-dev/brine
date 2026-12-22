package chipvault

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Brine carries Chip's vault side only: nothing of Chip itself, and no
// way to read what it keeps.
func TestOnlyTheVaultSide(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}
	list := func(pkgs ...string) []string {
		t.Helper()
		out, err := exec.Command("go", append([]string{"list", "-deps"}, pkgs...)...).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(out))
	}
	for _, p := range list("github.com/LucasUltremare/brine/...") {
		if strings.HasPrefix(p, "github.com/saltbe-dev/chip-private") {
			t.Errorf("Brine imports Chip: %s", p)
		}
	}
	// What the vault itself imports (crypto/tls brings AES in for https:
	// that is the connection, not the notes).
	out, err := exec.Command("go", "list", "-f", `{{join .Imports "\n"}}`, ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range strings.Fields(string(out)) {
		switch {
		case p == "database/sql", p == "crypto/aes", p == "crypto/cipher", strings.HasPrefix(p, "modernc.org/sqlite"):
			t.Errorf("the vault imports %s: it must only store and return sealed blobs", p)
		}
	}
	gomod, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(gomod), "chip-private") {
		t.Error("go.mod requires Chip")
	}
}
