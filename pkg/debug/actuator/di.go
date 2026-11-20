package actuator

import (
	"fmt"
	"strings"

	"github.com/Vilsol/lakta/pkg/lakta"
)

type diEdge struct {
	from, to int
	typ      string
	optional bool
}

// renderDIGraph renders module wiring as Mermaid or DOT: one node per module
// and an edge from each module to the module providing a type it consumes.
// Nodes are keyed by InitOrder because type+name labels need not be unique.
func renderDIGraph(modules []lakta.ModuleInfo, format string) string {
	edges := diEdges(modules)

	var b strings.Builder
	if format == "dot" {
		b.WriteString("digraph di {\n")
		for _, mi := range modules {
			fmt.Fprintf(&b, "  m%d [label=%q];\n", mi.InitOrder, moduleLabel(mi))
		}
		for _, e := range edges {
			style := ""
			if e.optional {
				style = ", style=dashed"
			}
			fmt.Fprintf(&b, "  m%d -> m%d [label=%q%s];\n", e.from, e.to, e.typ, style)
		}
		b.WriteString("}\n")
		return b.String()
	}

	b.WriteString("graph LR\n")
	for _, mi := range modules {
		fmt.Fprintf(&b, "  m%d[\"%s\"]\n", mi.InitOrder, mermaidText(moduleLabel(mi)))
	}
	for _, e := range edges {
		arrow := "-->"
		if e.optional {
			arrow = "-.->"
		}
		fmt.Fprintf(&b, "  m%d %s|\"%s\"| m%d\n", e.from, arrow, mermaidText(e.typ), e.to)
	}
	return b.String()
}

// diEdges resolves each consumed type to its providers. ModuleInfo carries
// types as strings only, so when several modules declare the same type the
// consumer gets an edge to each of them.
func diEdges(modules []lakta.ModuleInfo) []diEdge {
	providers := make(map[string][]int)
	for _, mi := range modules {
		for _, t := range mi.Provides {
			providers[t] = append(providers[t], mi.InitOrder)
		}
	}

	var edges []diEdge
	for _, mi := range modules {
		add := func(types []string, optional bool) {
			for _, t := range types {
				for _, p := range providers[t] {
					if p != mi.InitOrder {
						edges = append(edges, diEdge{from: mi.InitOrder, to: p, typ: t, optional: optional})
					}
				}
			}
		}
		add(mi.Requires, false)
		add(mi.Optional, true)
	}
	return edges
}

func moduleLabel(mi lakta.ModuleInfo) string {
	if mi.Name == "" {
		return mi.Type
	}
	return mi.Type + " (" + mi.Name + ")"
}

// mermaidText escapes quotes the Mermaid way; it has no backslash escapes.
func mermaidText(s string) string {
	return strings.ReplaceAll(s, `"`, "#quot;")
}
