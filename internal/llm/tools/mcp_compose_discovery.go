package tools

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// CompositionToolDescription is metadata from the authorized MCP snapshot.
type CompositionToolDescription struct {
	Name        string
	Description string
	Input       map[string]any
	Output      map[string]any
}

const (
	composeShapeNodes = 32
	composeShapeDepth = 3
)

type composeShape struct {
	Type       string                  `json:"type,omitempty"`
	Properties map[string]composeShape `json:"properties,omitempty"`
	Items      *composeShape           `json:"items,omitempty"`
	Required   bool                    `json:"required,omitempty"`
	Limited    bool                    `json:"limited,omitempty"`
}

type shapeBudget struct {
	remaining int
	limited   bool
}

func (b *shapeBudget) properties(properties map[string]any, visit func(any) composeShape) map[string]composeShape {
	out := make(map[string]composeShape)
	for _, key := range slices.Sorted(maps.Keys(properties)) {
		if b.remaining == 0 {
			b.limited = true
			break
		}
		if len(key) > 64 {
			b.limited = true
			continue
		}
		out[key] = visit(properties[key])
	}
	return out
}

func (b *shapeBudget) observed(value any, depth int) composeShape {
	b.remaining--
	var out composeShape
	switch v := value.(type) {
	case map[string]any:
		out.Type = "object"
		if depth < composeShapeDepth {
			out.Properties = b.properties(v, func(child any) composeShape { return b.observed(child, depth+1) })
		} else if len(v) > 0 {
			b.limited = true
		}
	case []any:
		out.Type = "array"
		if len(v) > 0 {
			if depth < composeShapeDepth && b.remaining > 0 {
				item := b.observed(v[0], depth+1)
				out.Items = &item
			} else {
				b.limited = true
			}
		}
	case string:
		out.Type = "string"
	case json.Number:
		out.Type = "number"
	case bool:
		out.Type = "boolean"
	case nil:
		out.Type = "null"
	}
	out.Limited = depth == 0 && b.limited
	return out
}

func (b *shapeBudget) declared(schema map[string]any, depth int) composeShape {
	b.remaining--
	var out composeShape
	kind, _ := schema["type"].(string)
	switch kind {
	case "object", "array", "string", "integer", "number", "boolean", "null":
		out.Type = kind
	}
	properties, _ := schema["properties"].(map[string]any)
	items, _ := schema["items"].(map[string]any)
	if depth >= composeShapeDepth {
		b.limited = b.limited || len(properties) > 0 || items != nil
	} else {
		out.Properties = b.properties(properties, func(child any) composeShape {
			field, _ := child.(map[string]any)
			return b.declared(field, depth+1)
		})
		if items != nil {
			if b.remaining > 0 {
				item := b.declared(items, depth+1)
				out.Items = &item
			} else {
				b.limited = true
			}
		}
	}
	// The catalog uses the authenticated MCP declaration without dereferencing
	// external schemas. A reference or combinator implies further detail.
	for _, key := range []string{"$ref", "allOf", "anyOf", "oneOf"} {
		if _, ok := schema[key]; ok {
			b.limited = true
		}
	}
	switch required := schema["required"].(type) {
	case []string:
		for _, name := range required {
			markShapeRequired(out.Properties, name)
		}
	case []any:
		for _, value := range required {
			if name, ok := value.(string); ok {
				markShapeRequired(out.Properties, name)
			}
		}
	}
	out.Limited = depth == 0 && b.limited
	return out
}

func markShapeRequired(properties map[string]composeShape, name string) {
	if field, ok := properties[name]; ok {
		field.Required = true
		properties[name] = field
	}
}

func composeDescribeCatalog(catalog []CompositionToolDescription, request composeDescribe) ToolResponse {
	type entry struct {
		Name        string        `json:"tool"`
		Description string        `json:"description,omitempty"`
		Input       composeShape  `json:"input"`
		Output      *composeShape `json:"declaredOutput"`
	}
	result := struct {
		Tools   []entry `json:"tools"`
		Matches int     `json:"matches"`
		Limited bool    `json:"limited"`
	}{Tools: []entry{}}
	terms := strings.Fields(strings.ToLower(request.Query))
	slices.SortFunc(catalog, func(a, b CompositionToolDescription) int { return strings.Compare(a.Name, b.Name) })
	usedBytes := 0
	for _, tool := range catalog {
		if len(request.Tools) > 0 && !slices.Contains(request.Tools, tool.Name) {
			continue
		}
		search := strings.ToLower(tool.Name + " " + tool.Description)
		if slices.ContainsFunc(terms, func(term string) bool { return !strings.Contains(search, term) }) {
			continue
		}
		result.Matches++
		if len(result.Tools) >= 8 {
			result.Limited = true
			continue
		}
		description := tool.Description
		if runes := []rune(description); len(runes) > 160 {
			description = string(runes[:160])
		}
		inputBudget := shapeBudget{remaining: composeShapeNodes}
		view := entry{Name: tool.Name, Description: description, Input: inputBudget.declared(tool.Input, 0)}
		if tool.Output != nil {
			outputBudget := shapeBudget{remaining: composeShapeNodes}
			output := outputBudget.declared(tool.Output, 0)
			view.Output = &output
		}
		encoded, _ := json.Marshal(view)
		if usedBytes+len(encoded) > 8*1024-256 {
			// A wide schema must not make its own tool undiscoverable.
			view.Input = composeShape{Type: view.Input.Type, Limited: true}
			if view.Output != nil {
				view.Output = &composeShape{Type: view.Output.Type, Limited: true}
			}
			encoded, _ = json.Marshal(view)
			if usedBytes+len(encoded) > 8*1024-256 {
				result.Limited = true
				continue
			}
		}
		usedBytes += len(encoded)
		result.Tools = append(result.Tools, view)
	}
	encoded, _ := json.Marshal(result)
	return ToolResponse{Type: ToolResponseTypeText, Content: string(encoded), Composition: &CompositionOutcome{}}
}
