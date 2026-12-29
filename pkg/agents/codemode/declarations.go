package codemode

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Tool is what a script's author is told of a tool.
type Tool struct {
	Name        string
	Description string
	// Input and Output are JSON schemas. A nil Output is one that is not known.
	Input  map[string]any
	Output map[string]any
}

// Declarations declares tools in TypeScript, as the object scripts call them
// on. It is the same text for the same tools.
func Declarations(tools []Tool) string {
	var b strings.Builder
	b.WriteString("declare const tools: {\n")
	for _, tool := range tools {
		writeComment(&b, tool.Description, "  ")
		input := newTypeWriter(tool.Input).root("  ")
		output := "any"
		if tool.Output != nil {
			output = newTypeWriter(tool.Output).root("  ")
		}
		fmt.Fprintf(&b, "  %s(args: %s): Promise<%s>;\n", propertyName(tool.Name), input, output)
	}
	b.WriteString("};")
	return b.String()
}

var identifier = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

func propertyName(name string) string {
	if identifier.MatchString(name) {
		return name
	}
	return literal(name)
}

func literal(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "unknown"
	}
	return string(encoded)
}

func writeComment(b *strings.Builder, text, indent string) {
	text = strings.ReplaceAll(strings.TrimSpace(text), "*/", "*\\/")
	if text == "" {
		return
	}
	lines := strings.Split(text, "\n")
	if len(lines) == 1 {
		fmt.Fprintf(b, "%s/** %s */\n", indent, text)
		return
	}
	fmt.Fprintf(b, "%s/**\n", indent)
	for _, line := range lines {
		b.WriteString(strings.TrimRight(indent+" * "+strings.TrimSpace(line), " ") + "\n")
	}
	fmt.Fprintf(b, "%s */\n", indent)
}

// maxTypeDepth bounds how deep a type is written out.
const maxTypeDepth = 10

// typeWriter writes a JSON schema as a TypeScript type.
type typeWriter struct {
	schema map[string]any
	// refs are the references being written out, to stop at a recursive one.
	refs []string
}

func newTypeWriter(schema map[string]any) *typeWriter {
	// Schemas built in Go hold typed maps and slices; as decoded JSON they
	// all look the same.
	var plain map[string]any
	if data, err := json.Marshal(schema); err == nil {
		_ = json.Unmarshal(data, &plain)
	}
	return &typeWriter{schema: plain}
}

func (w *typeWriter) root(indent string) string {
	if len(w.schema) == 0 {
		return "{}"
	}
	return w.write(w.schema, indent, 0)
}

func (w *typeWriter) write(node any, indent string, depth int) string {
	schema, ok := node.(map[string]any)
	if !ok || depth > maxTypeDepth {
		return "unknown"
	}
	if ref, ok := schema["$ref"].(string); ok {
		target := w.resolve(ref)
		if target == nil || slices.Contains(w.refs, ref) {
			return "unknown"
		}
		w.refs = append(w.refs, ref)
		defer func() { w.refs = w.refs[:len(w.refs)-1] }()
		return w.write(target, indent, depth+1)
	}
	if value, ok := schema["const"]; ok {
		return literal(value)
	}
	if values, ok := schema["enum"].([]any); ok && len(values) > 0 {
		types := make([]string, len(values))
		for i, value := range values {
			types[i] = literal(value)
		}
		return strings.Join(types, " | ")
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		if options, ok := schema[key].([]any); ok && len(options) > 0 {
			return w.join(options, " | ", indent, depth)
		}
	}
	if parts, ok := schema["allOf"].([]any); ok && len(parts) > 0 {
		return w.join(parts, " & ", indent, depth)
	}

	switch kind := schema["type"].(type) {
	case []any:
		var types []string
		for _, k := range kind {
			if name, ok := k.(string); ok {
				types = append(types, w.typeOf(name, schema, indent, depth))
			}
		}
		if len(types) > 0 {
			return strings.Join(types, " | ")
		}
	case string:
		return w.typeOf(kind, schema, indent, depth)
	}
	if _, ok := schema["properties"]; ok {
		return w.object(schema, indent, depth)
	}
	return "unknown"
}

func (w *typeWriter) join(nodes []any, separator, indent string, depth int) string {
	var types []string
	for _, node := range nodes {
		t := w.write(node, indent, depth+1)
		if separator == " & " && strings.Contains(t, " | ") {
			t = "(" + t + ")"
		}
		if !slices.Contains(types, t) {
			types = append(types, t)
		}
	}
	return strings.Join(types, separator)
}

func (w *typeWriter) typeOf(kind string, schema map[string]any, indent string, depth int) string {
	switch kind {
	case "string", "boolean", "null":
		return kind
	case "number", "integer":
		return "number"
	case "array":
		if items, ok := schema["items"]; ok {
			return "Array<" + w.write(items, indent, depth+1) + ">"
		}
		return "Array<unknown>"
	case "object":
		return w.object(schema, indent, depth)
	default:
		return "unknown"
	}
}

func (w *typeWriter) object(schema map[string]any, indent string, depth int) string {
	properties, _ := schema["properties"].(map[string]any)
	if len(properties) == 0 {
		if values, ok := schema["additionalProperties"].(map[string]any); ok {
			return "Record<string, " + w.write(values, indent, depth+1) + ">"
		}
		if depth == 0 || schema["additionalProperties"] == false {
			return "{}"
		}
		return "Record<string, unknown>"
	}

	names := make([]string, 0, len(properties))
	for name := range properties {
		names = append(names, name)
	}
	sort.Strings(names)
	required, _ := schema["required"].([]any)

	var b strings.Builder
	b.WriteString("{\n")
	inner := indent + "  "
	for _, name := range names {
		if property, ok := properties[name].(map[string]any); ok {
			description, _ := property["description"].(string)
			writeComment(&b, description, inner)
		}
		optional := "?"
		if slices.Contains(required, any(name)) {
			optional = ""
		}
		fmt.Fprintf(&b, "%s%s%s: %s;\n", inner, propertyName(name), optional, w.write(properties[name], inner, depth+1))
	}
	b.WriteString(indent + "}")
	return b.String()
}

// resolve finds what a "#/$defs/Name" reference names, or nil.
func (w *typeWriter) resolve(ref string) any {
	path, ok := strings.CutPrefix(ref, "#/")
	if !ok {
		return nil
	}
	var node any = w.schema
	for _, key := range strings.Split(path, "/") {
		object, ok := node.(map[string]any)
		if !ok {
			return nil
		}
		node = object[strings.NewReplacer("~1", "/", "~0", "~").Replace(key)]
	}
	return node
}
