package orch

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/LucasUltremare/brine/internal/vicent"
)

func TestVicentTools(t *testing.T) {
	r := setup(t)
	names := func() []string {
		var out []string
		for _, tl := range r.o.Tools() {
			out = append(out, tl.Name)
		}
		return out
	}
	if slices.ContainsFunc(names(), func(n string) bool { return strings.HasPrefix(n, "vicent_") }) {
		t.Fatal("Vicent's tools without Vicent")
	}
	r.o.Vicent = &vicent.Bridge{}
	for _, want := range []string{"vicent_open", "vicent_add_screen", "vicent_ask", "vicent_status", "vicent_look", "vicent_cancel", "vicent_propose", "vicent_add_reference"} {
		if !slices.Contains(names(), want) {
			t.Errorf("no %s", want)
		}
	}
	for _, tl := range r.o.Tools() {
		if strings.HasPrefix(tl.Name, "vicent_") && (tl.run == nil) == (tl.image == nil) {
			t.Errorf("%s: one runner", tl.Name)
		}
		if tl.Name == "vicent_propose" && !strings.Contains(tl.Description, "Nothing enters the session's code unless the user accepts") {
			t.Error("propose must say it only opens the review")
		}
	}
	// An agent session cannot be the target (as for every tool).
	if _, err := r.o.Call(context.Background(), Caller{Actor: "mcp"}, "vicent_status", json.RawMessage(`{"session":"nope"}`)); err == nil {
		t.Fatal("no such session")
	}
}

// An image tool's answer is a text block and an image block.
func TestMCPImageContent(t *testing.T) {
	r := setup(t)
	b := image([]byte("\x89PNG\r\n\x1a\nxx"))
	if b["type"] != "image" || b["mimeType"] != "image/png" || b["data"] != "iVBORw0KGgp4eA==" {
		t.Fatalf("%v", b)
	}
	_ = r
}
