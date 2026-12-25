package chat

import (
	"fmt"
	"slices"
	"strings"

	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
)

// The chat's Tools menu: what the person can ask Brine to do with a message,
// beside talking. Web search and effort change how the CLI runs
// (brine-launch chat --web --effort); every tool also adds a line to what
// the CLI reads, so it knows what was asked.
const (
	ToolWeb      = "web"      // search the web, with sources
	ToolThink    = "think"    // think longer
	ToolResearch = "research" // deep research: many searches, then a report
	ToolSession  = "session"  // do it as coding work, in a Brine session
	ToolDesign   = "design"   // design it in Vicent
)

// toolOrder is the menu's order, and how tools are listed in a prompt.
var toolOrder = []string{ToolWeb, ToolThink, ToolResearch, ToolSession, ToolDesign}

var toolAsks = map[string]string{
	ToolWeb:   "Search the web: look this up on the web before you answer, and give the link of each source.",
	ToolThink: "Think longer: take your time and reason it through carefully before you answer.",
	ToolResearch: "Deep research: research this thoroughly. Search the web several times from different angles, " +
		"read the best sources, compare them, then answer with a structured report: a short summary first, " +
		"then the findings, each with its links.",
	ToolSession: "Start a session: this is coding work. Start a Brine session for it in the right project " +
		"(ask which project if it is not clear), give it the task, and tell me what it is doing.",
	ToolDesign: "Design in Vicent: make this in Vicent, Brine's designer. Use a session of the right project " +
		"(start one if there is none; ask which project if it is not clear), open its screens in Vicent " +
		"(vicent_open), ask Vicent for the design (vicent_ask), follow it (vicent_status, vicent_look), " +
		"then tell me what it made.",
}

// checkTools is the tools of a message: known ones, each once, in menu order.
func checkTools(tools []string) ([]string, error) {
	out := []string{}
	for _, t := range tools {
		if _, ok := toolAsks[t]; !ok {
			return nil, fmt.Errorf("%w: unknown tool %q", session.ErrBadRequest, t)
		}
	}
	for _, t := range toolOrder {
		if slices.Contains(tools, t) {
			out = append(out, t)
		}
	}
	return out, nil
}

// toolFlags are the options of `brine-launch chat` for tools.
func toolFlags(tools []string) []string {
	var out []string
	research := slices.Contains(tools, ToolResearch)
	if research || slices.Contains(tools, ToolWeb) {
		out = append(out, "--web")
	}
	switch {
	case research:
		out = append(out, "--effort", "xhigh")
	case slices.Contains(tools, ToolThink):
		out = append(out, "--effort", "high")
	}
	return out
}

// withTools is what the CLI reads for a message sent with tools.
func withTools(text string, tools []string) string {
	if len(tools) == 0 {
		return text
	}
	var b strings.Builder
	b.WriteString("[With this message the person picked, in Brine's Tools menu:\n")
	for _, t := range tools {
		b.WriteString("- " + toolAsks[t] + "\n")
	}
	b.WriteString("]\n\n")
	b.WriteString(text)
	return b.String()
}

// toolParts are a message's tools, as its parts (shown on the message).
func toolParts(tools []string) []store.ChatPart {
	out := []store.ChatPart{}
	for _, t := range tools {
		out = append(out, store.ChatPart{Type: "mode", Name: t})
	}
	return out
}
