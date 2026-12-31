package apicompat

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
)

// ResponsesNamespaceName identifies an executable child in a Responses namespace.
// It aliases the chat bridge mapping so both native and bridged paths share one
// namespace identity contract.
type ResponsesNamespaceName = NamespacedToolName

// A custom child used to be ignored. It must never displace a previously
// usable declaration, even when the custom declaration comes first.
type namespacePlan struct {
	names   map[string]NamespacedToolName
	skipped map[NamespacedToolName]string
}

func resolveNamespaceTools(top map[string]bool, children []NamespacedToolName) (namespacePlan, error) {
	var plan namespacePlan
	if len(children) == 0 {
		return plan, nil
	}
	plan.names = make(map[string]NamespacedToolName)
	ambiguous := make(map[string]bool)
	for _, child := range children {
		flat := flattenNamespaceToolName(child.Namespace, child.Name)
		if top[flat] {
			if child.Custom {
				continue
			}
			return plan, fmt.Errorf("namespace tool %q/%q flattens to %q which conflicts with a top-level tool of the same name; this upstream cannot disambiguate them, rename one of the tools", child.Namespace, child.Name, flat)
		}
		prev, exists := plan.names[flat]
		if exists && prev != child {
			switch {
			case prev.Custom && child.Custom:
				ambiguous[flat] = true
				continue
			case child.Custom:
				continue
			case !prev.Custom:
				return plan, fmt.Errorf("namespace tools %q/%q and %q/%q both flatten to %q; this upstream cannot disambiguate them, rename one of the tools", prev.Namespace, prev.Name, child.Namespace, child.Name, flat)
			}
		}
		plan.names[flat] = child
	}
	for _, child := range children {
		if !child.Custom {
			continue
		}
		flat := flattenNamespaceToolName(child.Namespace, child.Name)
		if ambiguous[flat] && plan.names[flat].Custom {
			delete(plan.names, flat)
		}
		if plan.names[flat] == child {
			continue
		}
		if plan.skipped == nil {
			plan.skipped = make(map[NamespacedToolName]string)
		}
		// History still needs a tool call paired with its original result. Use a
		// name outside the executable declarations, including the winning function.
		for n := 0; ; n++ {
			sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d", child.Namespace, child.Name, n)))
			alias := fmt.Sprintf("custom_history_%x", sum[:12])
			if _, exists := plan.names[alias]; !exists && !top[alias] {
				plan.skipped[child] = alias
				break
			}
		}
	}
	return plan, nil
}

func (p namespacePlan) historyName(namespace, name string, custom bool) string {
	if namespace == "" {
		return name
	}
	if alias := p.skipped[NamespacedToolName{Namespace: namespace, Name: name, Custom: custom}]; alias != "" {
		return alias
	}
	return flattenNamespaceToolName(namespace, name)
}

func namespaceChild(namespace, kind, name string) (NamespacedToolName, bool) {
	return NamespacedToolName{Namespace: namespace, Name: name, Custom: kind == "custom"}, namespace != "" && name != "" && (kind == "function" || kind == "custom")
}

func typedNamespacePlan(tools []ResponsesTool) (namespacePlan, error) {
	top := make(map[string]bool)
	var entries []NamespacedToolName
	for _, tool := range tools {
		switch tool.Type {
		case "function", "custom":
			top[tool.Name] = true
		case "namespace":
			children := tool.Tools
			if len(children) == 0 {
				children = tool.Children
			}
			for _, child := range children {
				if entry, ok := namespaceChild(tool.Name, child.Type, child.Name); ok {
					entries = append(entries, entry)
				}
			}
		}
	}
	return resolveNamespaceTools(top, entries)
}

func (p namespacePlan) flatten(tools []ResponsesTool) []ResponsesTool {
	var flatTools []ResponsesTool
	seen := make(map[string]bool)
	for _, tool := range tools {
		if tool.Type != "namespace" {
			flatTools = append(flatTools, tool)
			continue
		}
		children := tool.Tools
		if len(children) == 0 {
			children = tool.Children
		}
		for _, child := range children {
			entry, ok := namespaceChild(tool.Name, child.Type, child.Name)
			flat := flattenNamespaceToolName(tool.Name, child.Name)
			if !ok || seen[flat] || p.names[flat] != entry {
				continue
			}
			seen[flat] = true
			child.Name = flat
			if entry.Custom {
				child.Parameters = nil
			}
			flatTools = append(flatTools, child)
		}
	}
	return flatTools
}

// FlattenResponsesNamespaces converts Codex private namespace declarations into
// public Responses tools and rewrites namespace-qualified request calls.
func FlattenResponsesNamespaces(req map[string]any) (map[string]ResponsesNamespaceName, bool, error) {
	return FlattenResponsesNamespacesExcept(req, nil)
}

// FlattenResponsesNamespacesExcept is FlattenResponsesNamespaces with a set of
// service-owned namespace names that must remain native in the request.
func FlattenResponsesNamespacesExcept(req map[string]any, preserved map[string]bool) (map[string]ResponsesNamespaceName, bool, error) {
	if req == nil {
		return nil, false, nil
	}
	tools, ok := req["tools"].([]any)
	if !ok || len(tools) == 0 {
		return nil, false, nil
	}

	topLevel := make(map[string]bool)
	for _, raw := range tools {
		tool, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		typ := strings.TrimSpace(stringValue(tool["type"]))
		name := strings.TrimSpace(stringValue(tool["name"]))
		if (typ == "function" || typ == "custom") && name != "" {
			topLevel[name] = true
		}
	}

	var entries []NamespacedToolName
	for _, raw := range tools {
		tool, _ := raw.(map[string]any)
		namespace := strings.TrimSpace(stringValue(tool["name"]))
		if stringValue(tool["type"]) != "namespace" || preserved[namespace] {
			continue
		}
		for _, rawChild := range namespaceChildren(tool) {
			child, _ := rawChild.(map[string]any)
			if entry, ok := namespaceChild(namespace, strings.TrimSpace(stringValue(child["type"])), strings.TrimSpace(stringValue(child["name"]))); ok {
				entries = append(entries, entry)
			}
		}
	}
	plan, err := resolveNamespaceTools(topLevel, entries)
	if err != nil {
		return nil, false, err
	}
	names := plan.names
	if len(names) == 0 && len(plan.skipped) == 0 {
		return nil, false, nil
	}

	flattened := make([]any, 0, len(tools)+len(names))
	seen := make(map[string]bool)
	for _, raw := range tools {
		tool, ok := raw.(map[string]any)
		if !ok || strings.TrimSpace(stringValue(tool["type"])) != "namespace" {
			flattened = append(flattened, raw)
			continue
		}
		namespace := strings.TrimSpace(stringValue(tool["name"]))
		if preserved[namespace] {
			flattened = append(flattened, raw)
			continue
		}
		for _, rawChild := range namespaceChildren(tool) {
			child, _ := rawChild.(map[string]any)
			name := strings.TrimSpace(stringValue(child["name"]))
			entry, ok := namespaceChild(namespace, strings.TrimSpace(stringValue(child["type"])), name)
			flat := flattenNamespaceToolName(namespace, name)
			if !ok || names[flat] != entry || seen[flat] {
				continue
			}
			seen[flat] = true
			flatChild := make(map[string]any, len(child))
			for key, value := range child {
				flatChild[key] = value
			}
			flatChild["name"] = flat
			flattened = append(flattened, flatChild)
		}
	}
	req["tools"] = flattened
	plan.rewriteHistory(req["input"])
	if choice, ok := req["tool_choice"].(map[string]any); ok {
		choiceNamespace := strings.TrimSpace(stringValue(choice["name"]))
		if strings.TrimSpace(stringValue(choice["type"])) == "namespace" && !preserved[choiceNamespace] {
			req["tool_choice"] = "auto"
		} else {
			rewriteNamespaceQualifiedCall(choice, names)
		}
	}
	return names, true, nil
}

// RestoreResponsesNamespaceCalls restores flattened function calls in a JSON
// Responses payload to the namespace/name identity expected by Codex.
func RestoreResponsesNamespaceCalls(payload []byte, names map[string]ResponsesNamespaceName) ([]byte, bool, error) {
	if len(payload) == 0 || len(names) == 0 {
		return payload, false, nil
	}
	var value any
	if err := json.Unmarshal(payload, &value); err != nil {
		return payload, false, err
	}
	changed := restoreResponsesNamespaceValue(value, names)
	if !changed {
		return payload, false, nil
	}
	var rebuilt bytes.Buffer
	encoder := json.NewEncoder(&rebuilt)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return payload, false, err
	}
	return bytes.TrimSuffix(rebuilt.Bytes(), []byte("\n")), true, nil
}

func namespaceChildren(tool map[string]any) []any {
	if children, ok := tool["tools"].([]any); ok && len(children) > 0 {
		return children
	}
	children, _ := tool["children"].([]any)
	return children
}

func (p namespacePlan) rewriteHistory(value any) {
	switch typed := value.(type) {
	case []any:
		for _, item := range typed {
			p.rewriteHistory(item)
		}
	case map[string]any:
		kind := stringValue(typed["type"])
		if kind == "function_call" || kind == "custom_tool_call" {
			entry := NamespacedToolName{Namespace: stringValue(typed["namespace"]), Name: stringValue(typed["name"]), Custom: kind == "custom_tool_call"}
			if alias := p.skipped[entry]; alias != "" {
				typed["name"] = alias
				typed["type"] = "function_call"
				typed["arguments"] = customToolCallArguments(stringValue(typed["input"]))
				delete(typed, "input")
				delete(typed, "namespace")
				normalizeLoweredFunctionItemID(typed)
			} else {
				rewriteNamespaceQualifiedCall(typed, p.names)
			}
		}
		for _, child := range typed {
			p.rewriteHistory(child)
		}
	}
}

func rewriteNamespaceQualifiedCall(item map[string]any, names map[string]ResponsesNamespaceName) bool {
	namespace := strings.TrimSpace(stringValue(item["namespace"]))
	name := strings.TrimSpace(stringValue(item["name"]))
	if namespace == "" || name == "" {
		return false
	}
	flat := flattenNamespaceToolName(namespace, name)
	entry, ok := names[flat]
	kind := stringValue(item["type"])
	if !ok || entry.Namespace != namespace || entry.Name != name || entry.Custom != (kind == "custom" || kind == "custom_tool_call") {
		return false
	}
	item["name"] = flat
	delete(item, "namespace")
	return true
}

func restoreResponsesNamespaceValue(value any, names map[string]ResponsesNamespaceName) bool {
	changed := false
	switch typed := value.(type) {
	case []any:
		for _, item := range typed {
			changed = restoreResponsesNamespaceValue(item, names) || changed
		}
	case map[string]any:
		if kind := stringValue(typed["type"]); kind == "function_call" || kind == "custom_tool_call" {
			if entry, ok := names[strings.TrimSpace(stringValue(typed["name"]))]; ok {
				typed["name"] = entry.Name
				typed["namespace"] = entry.Namespace
				changed = true
			}
		}
		for _, child := range typed {
			changed = restoreResponsesNamespaceValue(child, names) || changed
		}
	}
	return changed
}

func stringValue(value any) string {
	text, _ := value.(string)
	return text
}
