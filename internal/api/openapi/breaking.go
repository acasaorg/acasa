package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
)

type openAPIDoc struct {
	Paths      map[string]map[string]any `json:"paths"`
	Components struct {
		Schemas map[string]map[string]any `json:"schemas"`
	} `json:"components"`
}

var httpMethods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

func runBreaking(oldPath, newPath string) error {
	oldBytes, err := os.ReadFile(oldPath) //nolint:gosec // CLI argument paths
	if err != nil {
		return fmt.Errorf("read %s: %w", oldPath, err)
	}
	newBytes, err := os.ReadFile(newPath) //nolint:gosec // CLI argument paths
	if err != nil {
		return fmt.Errorf("read %s: %w", newPath, err)
	}
	issues, err := checkOpenAPIBreaking(oldBytes, newBytes)
	if err != nil {
		return err
	}
	if len(issues) > 0 {
		return fmt.Errorf("breaking OpenAPI changes detected:\n- %s", strings.Join(issues, "\n- "))
	}
	return nil
}

func checkOpenAPIBreaking(oldJSON, newJSON []byte) ([]string, error) {
	var oldDoc, newDoc openAPIDoc
	if err := json.Unmarshal(oldJSON, &oldDoc); err != nil {
		return nil, fmt.Errorf("parse old OpenAPI JSON: %w", err)
	}
	if err := json.Unmarshal(newJSON, &newDoc); err != nil {
		return nil, fmt.Errorf("parse new OpenAPI JSON: %w", err)
	}

	c := &contractChecker{oldDoc: &oldDoc, newDoc: &newDoc}
	c.checkPaths()
	slices.Sort(c.issues)
	return slices.Compact(c.issues), nil
}

type contractChecker struct {
	oldDoc *openAPIDoc
	newDoc *openAPIDoc
	issues []string
}

func (c *contractChecker) add(format string, args ...any) {
	c.issues = append(c.issues, fmt.Sprintf(format, args...))
}

func (c *contractChecker) checkPaths() {
	for _, path := range sortedKeys(c.oldDoc.Paths) {
		oldItem := c.oldDoc.Paths[path]
		newItem, ok := c.newDoc.Paths[path]
		if !ok {
			c.add("path %s was removed", path)
			continue
		}
		oldPathParams := extractParameters(oldItem["parameters"])
		newPathParams := extractParameters(newItem["parameters"])
		for _, method := range httpMethods {
			oldOp, hasOld := asMap(oldItem[method])
			if !hasOld {
				continue
			}
			newOp, hasNew := asMap(newItem[method])
			if !hasNew {
				c.add("%s %s was removed", strings.ToUpper(method), path)
				continue
			}
			loc := fmt.Sprintf("%s %s", strings.ToUpper(method), path)
			c.checkOperation(loc, oldPathParams, newPathParams, oldOp, newOp)
		}
	}
}

func (c *contractChecker) checkOperation(loc string, oldPathParams, newPathParams map[paramKey]map[string]any, oldOp, newOp map[string]any) {
	oldID := asString(oldOp["operationId"])
	newID := asString(newOp["operationId"])
	if oldID != "" && oldID != newID {
		c.add("%s: operationId changed from %q to %q", loc, oldID, newID)
	}

	oldParams := mergeParams(oldPathParams, extractParameters(oldOp["parameters"]))
	newParams := mergeParams(newPathParams, extractParameters(newOp["parameters"]))
	for key, oldParam := range oldParams {
		newParam, ok := newParams[key]
		if !ok {
			c.add("%s: %s parameter %q was removed", loc, key.in, key.name)
			continue
		}
		oldSchema, _ := asMap(oldParam["schema"])
		newSchema, _ := asMap(newParam["schema"])
		c.checkSchema(fmt.Sprintf("%s parameter %s:%s", loc, key.in, key.name), oldSchema, newSchema, true, nil)
	}
	for key, newParam := range newParams {
		if !asBool(newParam["required"]) {
			continue
		}
		oldParam, ok := oldParams[key]
		if !ok {
			c.add("%s: new required %s parameter %q added", loc, key.in, key.name)
		} else if !asBool(oldParam["required"]) {
			c.add("%s: %s parameter %q became required", loc, key.in, key.name)
		}
	}

	c.checkRequestBody(loc, oldOp["requestBody"], newOp["requestBody"])
	c.checkResponses(loc, oldOp["responses"], newOp["responses"])
}

func (c *contractChecker) checkRequestBody(loc string, oldRaw, newRaw any) {
	oldBody, hasOld := asMap(oldRaw)
	newBody, hasNew := asMap(newRaw)
	if !hasOld {
		if hasNew && asBool(newBody["required"]) {
			c.add("%s: new required request body added", loc)
		}
		return
	}
	if !hasNew {
		c.add("%s: request body was removed", loc)
		return
	}
	if !asBool(oldBody["required"]) && asBool(newBody["required"]) {
		c.add("%s: request body became required", loc)
	}
	oldContent, _ := asMap(oldBody["content"])
	newContent, _ := asMap(newBody["content"])
	for _, media := range sortedKeys(oldContent) {
		oldMedia, _ := asMap(oldContent[media])
		newMedia, ok := asMap(newContent[media])
		if !ok {
			c.add("%s: request media type %q was removed", loc, media)
			continue
		}
		oldSchema, _ := asMap(oldMedia["schema"])
		newSchema, _ := asMap(newMedia["schema"])
		c.checkSchema(fmt.Sprintf("%s request %s", loc, media), oldSchema, newSchema, true, nil)
	}
}

func (c *contractChecker) checkResponses(loc string, oldRaw, newRaw any) {
	oldResps, _ := asMap(oldRaw)
	newResps, _ := asMap(newRaw)
	for _, status := range sortedKeys(oldResps) {
		oldResp, _ := asMap(oldResps[status])
		newResp, ok := asMap(newResps[status])
		// Every 2xx and default (Problem) response must stay present; any other
		// documented response present in both specs is also checked for schema compatibility.
		if !ok {
			if strings.HasPrefix(status, "2") || status == "default" {
				c.add("%s: response status %s was removed", loc, status)
			}
			continue
		}
		oldContent, _ := asMap(oldResp["content"])
		newContent, _ := asMap(newResp["content"])
		for _, media := range sortedKeys(oldContent) {
			oldMedia, _ := asMap(oldContent[media])
			newMedia, ok := asMap(newContent[media])
			if !ok {
				c.add("%s: response %s media type %q was removed", loc, status, media)
				continue
			}
			oldSchema, _ := asMap(oldMedia["schema"])
			newSchema, _ := asMap(newMedia["schema"])
			c.checkSchema(fmt.Sprintf("%s response %s %s", loc, status, media), oldSchema, newSchema, false, nil)
		}
	}
}

type refPair struct{ oldRef, newRef string }

func (c *contractChecker) checkSchema(loc string, oldSchema, newSchema map[string]any, isRequest bool, seen map[refPair]bool) {
	if oldSchema == nil && newSchema == nil {
		return
	}
	if oldSchema == nil || newSchema == nil {
		c.add("%s: schema presence changed", loc)
		return
	}

	var resolved bool
	oldSchema, newSchema, seen, resolved = c.resolveSchemaPair(loc, oldSchema, newSchema, seen)
	if !resolved {
		return
	}

	c.checkCombinators(loc, oldSchema, newSchema, isRequest, seen)
	c.checkTypes(loc, oldSchema, newSchema, isRequest)
	c.checkFormat(loc, oldSchema, newSchema)
	c.checkEnum(loc, oldSchema, newSchema, isRequest)
	c.checkProperties(loc, oldSchema, newSchema, isRequest, seen)
	c.checkItems(loc, oldSchema, newSchema, isRequest, seen)
}

func (c *contractChecker) resolveSchemaPair(loc string, oldSchema, newSchema map[string]any, seen map[refPair]bool) (map[string]any, map[string]any, map[refPair]bool, bool) {
	for {
		oldRef := asString(oldSchema["$ref"])
		newRef := asString(newSchema["$ref"])
		if oldRef == "" && newRef == "" {
			return oldSchema, newSchema, seen, true
		}
		pair := refPair{oldRef: oldRef, newRef: newRef}
		if seen[pair] {
			return nil, nil, seen, false
		}
		nextSeen := make(map[refPair]bool, len(seen)+1)
		maps.Copy(nextSeen, seen)
		nextSeen[pair] = true
		seen = nextSeen

		if oldRef != "" {
			resolved, ok := resolveSchemaRef(c.oldDoc, oldRef)
			if !ok {
				c.add("%s: unresolved old $ref %q", loc, oldRef)
				return nil, nil, seen, false
			}
			oldSchema = resolved
		}
		if newRef != "" {
			resolved, ok := resolveSchemaRef(c.newDoc, newRef)
			if !ok {
				c.add("%s: unresolved new $ref %q", loc, newRef)
				return nil, nil, seen, false
			}
			newSchema = resolved
		}
	}
}

func (c *contractChecker) checkCombinators(loc string, oldSchema, newSchema map[string]any, isRequest bool, seen map[refPair]bool) {
	for _, key := range []string{"oneOf", "anyOf", "allOf"} {
		oldList := asSchemaSlice(oldSchema[key])
		newList := asSchemaSlice(newSchema[key])
		if len(oldList) == 0 && len(newList) == 0 {
			continue
		}
		if len(oldList) == 0 || len(newList) == 0 {
			c.add("%s: %s composition changed", loc, key)
			continue
		}
		if key == "allOf" {
			// Every old constraint stays compatible; new required constraints in requests break callers.
			if len(oldList) != len(newList) {
				c.add("%s: allOf branch count changed from %d to %d", loc, len(oldList), len(newList))
				continue
			}
			for i := range oldList {
				c.checkSchema(fmt.Sprintf("%s.allOf[%d]", loc, i), oldList[i], newList[i], isRequest, seen)
			}
			continue
		}
		// For oneOf/anyOf: in responses, adding branches (e.g. null or new variant) breaks clients;
		// in requests, removing branches breaks clients.
		if !isRequest && len(newList) > len(oldList) {
			c.add("%s: response %s gained branches (%d -> %d)", loc, key, len(oldList), len(newList))
			continue
		}
		if isRequest && len(newList) < len(oldList) {
			c.add("%s: request %s lost branches (%d -> %d)", loc, key, len(oldList), len(newList))
			continue
		}
		for i := range min(len(oldList), len(newList)) {
			c.checkSchema(fmt.Sprintf("%s.%s[%d]", loc, key, i), oldList[i], newList[i], isRequest, seen)
		}
	}
}

func (c *contractChecker) checkTypes(loc string, oldSchema, newSchema map[string]any, isRequest bool) {
	oldTypes := schemaTypes(oldSchema["type"])
	newTypes := schemaTypes(newSchema["type"])
	if len(oldTypes) == 0 && len(newTypes) == 0 {
		return
	}
	if isRequest {
		// Narrowing from untyped (any value) to a specific type is breaking.
		if len(oldTypes) == 0 && len(newTypes) > 0 {
			c.add("%s: request type narrowed from any to %v", loc, newTypes)
			return
		}
		// Every type previously accepted in a request must remain accepted.
		for _, t := range oldTypes {
			if !slices.Contains(newTypes, t) {
				c.add("%s: request type %v no longer accepts %q", loc, newTypes, t)
				return
			}
		}
		return
	}
	// In responses, widening to untyped or adding a new type (including null) breaks typed clients.
	if len(oldTypes) > 0 && len(newTypes) == 0 {
		c.add("%s: response type changed from %v to untyped", loc, oldTypes)
		return
	}
	for _, t := range newTypes {
		if !slices.Contains(oldTypes, t) {
			c.add("%s: response type changed from %v to %v", loc, oldTypes, newTypes)
			return
		}
	}
	for _, t := range oldTypes {
		if t != "null" && !slices.Contains(newTypes, t) {
			c.add("%s: response type changed from %v to %v", loc, oldTypes, newTypes)
			return
		}
	}
}

func (c *contractChecker) checkFormat(loc string, oldSchema, newSchema map[string]any) {
	oldFmt := asString(oldSchema["format"])
	newFmt := asString(newSchema["format"])
	if oldFmt != newFmt {
		c.add("%s: format changed from %q to %q", loc, oldFmt, newFmt)
	}
}

func (c *contractChecker) checkEnum(loc string, oldSchema, newSchema map[string]any, isRequest bool) {
	oldEnum, hasOld := canonicalEnum(oldSchema["enum"])
	newEnum, hasNew := canonicalEnum(newSchema["enum"])
	if !hasOld && !hasNew {
		return
	}
	if isRequest {
		if !hasOld && hasNew {
			c.add("%s: request field gained enum restriction %v", loc, newEnum)
			return
		}
		if hasOld && hasNew {
			for _, v := range oldEnum {
				if !slices.Contains(newEnum, v) {
					c.add("%s: request enum value %s was removed", loc, v)
				}
			}
		}
		return
	}
	// In responses, removing an enum (widening to arbitrary values) or adding
	// enum values breaks generated Swift/Kotlin enum decoders.
	if hasOld && !hasNew {
		c.add("%s: response enum restriction was removed", loc)
		return
	}
	if hasOld && hasNew {
		for _, v := range newEnum {
			if !slices.Contains(oldEnum, v) {
				c.add("%s: response enum gained value %s", loc, v)
			}
		}
	}
}

func (c *contractChecker) checkProperties(loc string, oldSchema, newSchema map[string]any, isRequest bool, seen map[refPair]bool) {
	oldProps, _ := asMap(oldSchema["properties"])
	newProps, _ := asMap(newSchema["properties"])
	for _, prop := range sortedKeys(oldProps) {
		oldPropSchema, _ := asMap(oldProps[prop])
		newPropSchema, ok := asMap(newProps[prop])
		if !ok {
			c.add("%s.%s: property was removed", loc, prop)
			continue
		}
		c.checkSchema(loc+"."+prop, oldPropSchema, newPropSchema, isRequest, seen)
	}

	oldReq := toSet(asStringSlice(oldSchema["required"]))
	newReq := toSet(asStringSlice(newSchema["required"]))
	if isRequest {
		for _, prop := range sortedKeys(newReq) {
			if !oldReq[prop] {
				c.add("%s.%s: request property became required", loc, prop)
			}
		}
	} else {
		for _, prop := range sortedKeys(oldReq) {
			if !newReq[prop] {
				c.add("%s.%s: required response property became optional", loc, prop)
			}
		}
	}

	oldAdd, oldAddIsMap := asMap(oldSchema["additionalProperties"])
	newAdd, newAddIsMap := asMap(newSchema["additionalProperties"])
	switch {
	case oldAddIsMap && newAddIsMap:
		c.checkSchema(loc+"[*]", oldAdd, newAdd, isRequest, seen)
	case oldAddIsMap != newAddIsMap:
		c.add("%s: additionalProperties schema changed", loc)
	}
}

func (c *contractChecker) checkItems(loc string, oldSchema, newSchema map[string]any, isRequest bool, seen map[refPair]bool) {
	oldItems, hasOld := asMap(oldSchema["items"])
	newItems, hasNew := asMap(newSchema["items"])
	if !hasOld && !hasNew {
		return
	}
	if !hasOld || !hasNew {
		c.add("%s: array items schema presence changed", loc)
		return
	}
	c.checkSchema(loc+"[]", oldItems, newItems, isRequest, seen)
}

func resolveSchemaRef(doc *openAPIDoc, ref string) (map[string]any, bool) {
	const prefix = "#/components/schemas/"
	name, ok := strings.CutPrefix(ref, prefix)
	if !ok {
		return nil, false
	}
	schema, exists := doc.Components.Schemas[name]
	return schema, exists
}

type paramKey struct{ in, name string }

func extractParameters(raw any) map[paramKey]map[string]any {
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make(map[paramKey]map[string]any, len(list))
	for _, item := range list {
		m, ok := asMap(item)
		if !ok {
			continue
		}
		out[paramKey{in: asString(m["in"]), name: asString(m["name"])}] = m
	}
	return out
}

func mergeParams(base, override map[paramKey]map[string]any) map[paramKey]map[string]any {
	out := make(map[paramKey]map[string]any, len(base)+len(override))
	maps.Copy(out, base)
	maps.Copy(out, override)
	return out
}

func schemaTypes(raw any) []string {
	switch v := raw.(type) {
	case string:
		if v == "" {
			return nil
		}
		return []string{v}
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		slices.Sort(out)
		return out
	default:
		return nil
	}
}

func canonicalEnum(raw any) ([]string, bool) {
	list, ok := raw.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		b, err := json.Marshal(item)
		if err != nil {
			out = append(out, fmt.Sprint(item))
			continue
		}
		out = append(out, string(b))
	}
	return out, true
}

func asSchemaSlice(raw any) []map[string]any {
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		if m, ok := asMap(item); ok {
			out = append(out, m)
		}
	}
	return out
}

func asMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func asStringSlice(v any) []string {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func toSet(items []string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, item := range items {
		out[item] = true
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
