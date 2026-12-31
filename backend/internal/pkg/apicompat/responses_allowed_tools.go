package apicompat

import (
	"encoding/json"
	"strings"
)

type responsesToolRef struct {
	kind      string
	namespace string
	name      string
}

func responsesToolReference(kind, namespace, name string) responsesToolRef {
	if kind == "google_search" || strings.HasPrefix(kind, "web_search") {
		kind = "web_search"
	}
	if kind != "function" && kind != "custom" {
		name = ""
	}
	return responsesToolRef{kind, namespace, name}
}

func (p namespacePlan) reference(tool ResponsesTool) responsesToolRef {
	if ns, ok := p.names[tool.Name]; ok && (tool.Type == "custom" || tool.Type == "function") {
		return responsesToolReference(tool.Type, ns.Namespace, ns.Name)
	}
	return responsesToolReference(tool.Type, "", tool.Name)
}

// Resolve the subset against original identities before custom and function
// declarations become indistinguishable on a function-only upstream.
func (p namespacePlan) allowedTools(tools []ResponsesTool, raw json.RawMessage) ([]ResponsesTool, string) {
	obj, ok := rawJSONObject(raw)
	if !ok || rawString(obj["type"]) != "allowed_tools" {
		return tools, ""
	}
	if nested, ok := rawJSONObject(obj["allowed_tools"]); ok {
		obj = nested
	}
	mode := "auto"
	if rawString(obj["mode"]) == "required" {
		mode = "required"
	}
	var entries []map[string]json.RawMessage
	if json.Unmarshal(obj["tools"], &entries) != nil {
		return nil, mode
	}
	allowed := make(map[responsesToolRef]bool, len(entries))
	for _, entry := range entries {
		kind := rawString(entry["type"])
		switch kind {
		case "function", "custom", "web_search", "web_search_preview", "google_search", "x_search", "tool_search":
		default:
			if !strings.HasPrefix(kind, "web_search_") {
				continue
			}
		}
		name := rawString(entry["name"])
		ns := rawString(entry["namespace"])
		if name == "" {
			name = rawNestedString(entry[kind], "name")
		}
		if ns == "" {
			ns = rawNestedString(entry[kind], "namespace")
		}
		allowed[responsesToolReference(kind, ns, name)] = true
	}
	var filtered []ResponsesTool
	for _, tool := range tools {
		if allowed[p.reference(tool)] {
			filtered = append(filtered, tool)
		}
	}
	return filtered, mode
}

func chatAllowedToolsChoice(tools []ChatTool, mode string) json.RawMessage {
	var entries []any
	for _, tool := range tools {
		entry := map[string]any{"type": tool.Type}
		if tool.Function != nil {
			entry["function"] = map[string]string{"name": tool.Function.Name}
		}
		entries = append(entries, entry)
	}
	raw, _ := json.Marshal(map[string]any{"type": "allowed_tools", "allowed_tools": map[string]any{"mode": mode, "tools": entries}})
	return raw
}

func rewriteLoweredAllowedTools(choice map[string]any, adapter *ResponsesClientToolMapping) bool {
	if nested, ok := choice["allowed_tools"].(map[string]any); ok {
		choice = nested
	}
	entries, ok := choice["tools"].([]any)
	if !ok {
		return false
	}
	var kept []any
	for _, raw := range entries {
		entry, _ := raw.(map[string]any)
		kind := stringValue(entry["type"])
		if kind == "tool_search" && adapter.ToolSearch {
			kept = append(kept, map[string]any{"type": "function", "name": toolSearchProxyName})
			continue
		}
		if kind != "function" && kind != "custom" {
			kept = append(kept, raw)
			continue
		}
		nested, _ := entry[kind].(map[string]any)
		name := stringValue(entry["name"])
		if name == "" {
			name = stringValue(nested["name"])
		}
		ns := stringValue(entry["namespace"])
		if ns == "" {
			ns = stringValue(nested["namespace"])
		}
		flat := qualifiedToolName(ns, name)
		owner := adapter.NamespaceTools[flat]
		if owner.Namespace != ns || (ns != "" && owner.Name != name) || adapter.CustomTools[flat] != (kind == "custom") || (adapter.ToolSearch && flat == toolSearchProxyName) {
			continue
		}
		kept = append(kept, map[string]any{"type": "function", "name": flat})
	}
	if len(kept) == 0 {
		kept = []any{}
	}
	choice["tools"] = kept
	return true
}
