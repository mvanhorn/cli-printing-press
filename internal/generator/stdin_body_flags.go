package generator

import (
	"fmt"
	"strings"

	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
)

// writeBodyAssign emits a body-map write. changedOnly reports a usage error
// when --stdin already holds a different value for the key, and otherwise
// matches the direct index assignment byte for byte.
func writeBodyAssign(b *strings.Builder, indent, mapVar, wireKey, keyPath, flag, valueExpr string, changedOnly bool) {
	if !changedOnly {
		fmt.Fprintf(b, "%s%s[%q] = %s\n", indent, mapVar, wireKey, valueExpr)
		return
	}
	path := wireKey
	if keyPath != "" {
		path = keyPath + "." + wireKey
	}
	fmt.Fprintf(b, "%sif err := stdinBodySet(%s, %q, %q, %q, %s); err != nil {\n", indent, mapVar, wireKey, path, flag, valueExpr)
	fmt.Fprintf(b, "%s\treturn err\n", indent)
	fmt.Fprintf(b, "%s}\n", indent)
}

func bodyFieldsChangedOnlyExpr(body []spec.Param, depth int, flagPrefix, identPrefix string) string {
	var parts []string
	for _, p := range body {
		flag := joinFlag(flagPrefix, publicFlagName(p))
		ident := identPrefix + toCamel(paramIdent(p))
		if p.Type == "object" && len(p.Fields) > 0 && depth+1 < maxBodyFlagDepth {
			if nested := bodyFieldsChangedOnlyExpr(p.Fields, depth+1, flag, ident); nested != "" {
				parts = append(parts, nested)
			}
			continue
		}
		parts = append(parts, bodyFlagChangedExpr(p, flag))
	}
	return strings.Join(parts, " || ")
}

func endpointEmitsJSONStdin(endpoint spec.Endpoint) bool {
	if endpointUsesMultipart(endpoint) || endpointUsesForm(endpoint) || endpointUsesRawRequest(endpoint) {
		return false
	}
	switch strings.ToUpper(strings.TrimSpace(endpoint.Method)) {
	case "POST", "PUT", "PATCH":
		return true
	case "DELETE":
		return endpointHasJSONBody(endpoint)
	default:
		return false
	}
}

func endpointEmitsRawStdin(endpoint spec.Endpoint) bool {
	if !endpointUsesRawRequest(endpoint) {
		return false
	}
	switch strings.ToUpper(strings.TrimSpace(endpoint.Method)) {
	case "POST", "PUT", "PATCH", "DELETE":
		return true
	default:
		return false
	}
}

func endpointHasMergeableBodyFlags(endpoint spec.Endpoint) bool {
	if endpoint.BodyJSONFallback {
		return true
	}
	if bodyUsesFlatEmission(endpoint) {
		return len(endpoint.Body) > 0
	}
	return len(flattenCollidingBodyFields(endpoint.Body)) > 0
}

func endpointMergesStdinObjectFlags(endpoint spec.Endpoint) bool {
	return endpointEmitsJSONStdin(endpoint) && !endpoint.BodyIsArray && endpointHasMergeableBodyFlags(endpoint)
}

func endpointRefusesStdinBodyFlags(endpoint spec.Endpoint) bool {
	if !endpointHasMergeableBodyFlags(endpoint) {
		return false
	}
	if endpoint.BodyIsArray && endpointEmitsJSONStdin(endpoint) {
		return true
	}
	return endpointEmitsRawStdin(endpoint)
}

func endpointNeedsStdinBodyChild(endpoint spec.Endpoint) bool {
	if !endpointMergesStdinObjectFlags(endpoint) || endpoint.BodyJSONFallback {
		return false
	}
	if _, ok := bodyResourceWrap(endpoint); ok {
		return true
	}
	return bodyHasExpandedObject(flattenCollidingBodyFields(endpoint.Body), 0)
}

func bodyHasExpandedObject(body []spec.Param, depth int) bool {
	for _, p := range body {
		if p.Type == "object" && len(p.Fields) > 0 && depth+1 < maxBodyFlagDepth {
			return true
		}
	}
	return false
}

func specMergesStdinObjectFlags(apiSpec *spec.APISpec) bool {
	return anyEndpointMatches(apiSpec, endpointMergesStdinObjectFlags)
}

func specNeedsStdinBodyChild(apiSpec *spec.APISpec) bool {
	return anyEndpointMatches(apiSpec, endpointNeedsStdinBodyChild)
}

func specMergesStdinJSONFlag(apiSpec *spec.APISpec) bool {
	return anyEndpointMatches(apiSpec, func(endpoint spec.Endpoint) bool {
		return endpointMergesStdinObjectFlags(endpoint) && endpoint.BodyJSONFallback
	})
}

func specRefusesStdinBodyFlags(apiSpec *spec.APISpec) bool {
	return anyEndpointMatches(apiSpec, endpointRefusesStdinBodyFlags)
}

func specDecodesStdinJSON(apiSpec *spec.APISpec) bool {
	return anyEndpointMatches(apiSpec, endpointEmitsJSONStdin)
}

// applyStdinBodyFlags runs after jsonBody is parsed. Object bodies gain
// Changed flags in place. Array bodies refuse them: there is no object
// to merge into. The assignment stays `body = jsonBody`.
func applyStdinBodyFlags(endpoint spec.Endpoint, indent string) string {
	var b strings.Builder
	if endpoint.BodyIsArray {
		if endpointHasMergeableBodyFlags(endpoint) {
			writeStdinFlagRefusal(&b, endpoint, indent, "JSON array")
		}
		fmt.Fprintf(&b, "%sbody = jsonBody\n", indent)
		return strings.TrimRight(b.String(), "\n")
	}
	if !endpointHasMergeableBodyFlags(endpoint) {
		fmt.Fprintf(&b, "%sbody = jsonBody\n", indent)
		return strings.TrimRight(b.String(), "\n")
	}
	if endpoint.BodyJSONFallback {
		writeStdinJSONFallbackMerge(&b, indent)
		fmt.Fprintf(&b, "%sbody = jsonBody\n", indent)
		return strings.TrimRight(b.String(), "\n")
	}

	fields := flattenCollidingBodyFields(endpoint.Body)
	depth := 0
	flagPrefix := ""
	identPrefix := ""
	mapVar := "jsonBody"
	keyPath := ""
	var prologue string
	if wrapper, ok := bodyResourceWrap(endpoint); ok {
		fields = wrapper.Fields
		depth = 1
		flagPrefix = publicFlagName(wrapper)
		identPrefix = toCamel(paramIdent(wrapper))
		mapVar = "stdinWrapped"
		keyPath = wrapper.BodyWireName()
		prologue = fmt.Sprintf("%s\t%s, stdinErr := stdinBodyChild(jsonBody, %q, %q)\n%s\tif stdinErr != nil {\n%s\t\treturn stdinErr\n%s\t}\n",
			indent, mapVar, wrapper.BodyWireName(), keyPath, indent, indent, indent)
	}
	activation := bodyFieldsChangedOnlyExpr(fields, depth, flagPrefix, identPrefix)
	if activation == "" {
		fmt.Fprintf(&b, "%sbody = jsonBody\n", indent)
		return strings.TrimRight(b.String(), "\n")
	}
	fmt.Fprintf(&b, "%sif jsonBody == nil {\n", indent)
	fmt.Fprintf(&b, "%s\tif %s {\n", indent, activation)
	fmt.Fprintf(&b, "%s\t\treturn usageErr(fmt.Errorf(\"--stdin JSON is null and cannot merge body flags\"))\n", indent)
	fmt.Fprintf(&b, "%s\t}\n", indent)
	fmt.Fprintf(&b, "%s} else if %s {\n", indent, activation)
	b.WriteString(prologue)
	renderBodyMapModeChanged(&b, fields, depth, indent+"\t", mapVar, identPrefix, flagPrefix, keyPath, false, true)
	fmt.Fprintf(&b, "%s}\n", indent)
	fmt.Fprintf(&b, "%sbody = jsonBody\n", indent)
	return strings.TrimRight(b.String(), "\n")
}

func writeStdinJSONFallbackMerge(b *strings.Builder, indent string) {
	fmt.Fprintf(b, "%sif cmd.Flags().Changed(\"body-json\") {\n", indent)
	fmt.Fprintf(b, "%s\tif jsonBody == nil {\n", indent)
	fmt.Fprintf(b, "%s\t\treturn usageErr(fmt.Errorf(\"--stdin JSON is null and cannot merge body flags\"))\n", indent)
	fmt.Fprintf(b, "%s\t}\n", indent)
	fmt.Fprintf(b, "%s\tvar parsedStdinFlag any\n", indent)
	fmt.Fprintf(b, "%s\tif err := decodeStdinJSON([]byte(flagBodyJSON), &parsedStdinFlag); err != nil {\n", indent)
	fmt.Fprintf(b, "%s\t\treturn fmt.Errorf(\"parsing --body-json: %%w\", err)\n", indent)
	fmt.Fprintf(b, "%s\t}\n", indent)
	fmt.Fprintf(b, "%s\tstdinFlagObject, ok := parsedStdinFlag.(map[string]any)\n", indent)
	fmt.Fprintf(b, "%s\tif !ok {\n", indent)
	fmt.Fprintf(b, "%s\t\treturn fmt.Errorf(\"--body-json must be a JSON object, got JSON %%T\", parsedStdinFlag)\n", indent)
	fmt.Fprintf(b, "%s\t}\n", indent)
	fmt.Fprintf(b, "%s\tif err := mergeStdinJSONObjectFlag(jsonBody, stdinFlagObject, \"body-json\"); err != nil {\n", indent)
	fmt.Fprintf(b, "%s\t\treturn err\n", indent)
	fmt.Fprintf(b, "%s\t}\n", indent)
	fmt.Fprintf(b, "%s}\n", indent)
}

func rawStdinBodyFlagGuard(endpoint spec.Endpoint, indent string) string {
	if !endpointEmitsRawStdin(endpoint) || !endpointHasMergeableBodyFlags(endpoint) {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%sif stdinBody || rawBodyFile == \"-\" {\n", indent)
	writeStdinFlagRefusal(&b, endpoint, indent+"\t", "raw request body")
	fmt.Fprintf(&b, "%s}\n", indent)
	return b.String()
}

func writeStdinFlagRefusal(b *strings.Builder, endpoint spec.Endpoint, indent, kind string) {
	fmt.Fprintf(b, "%svar stdinChangedBodyFlags []string\n", indent)
	writeStdinChangedFlags(b, endpoint, indent)
	fmt.Fprintf(b, "%sif err := refuseChangedStdinBodyFlags(%q, stdinChangedBodyFlags); err != nil {\n", indent, kind)
	fmt.Fprintf(b, "%s\treturn err\n", indent)
	fmt.Fprintf(b, "%s}\n", indent)
}

func writeStdinChangedFlags(b *strings.Builder, endpoint spec.Endpoint, indent string) {
	if endpoint.BodyJSONFallback {
		fmt.Fprintf(b, "%sif cmd.Flags().Changed(\"body-json\") {\n", indent)
		fmt.Fprintf(b, "%s\tstdinChangedBodyFlags = append(stdinChangedBodyFlags, \"--body-json\")\n", indent)
		fmt.Fprintf(b, "%s}\n", indent)
		return
	}
	params := endpoint.Body
	if !bodyUsesFlatEmission(endpoint) {
		params = flattenCollidingBodyFields(endpoint.Body)
	}
	writeStdinChangedFlagsRec(b, params, 0, indent, "", "", true)
}

func writeStdinChangedFlagsRec(b *strings.Builder, body []spec.Param, depth int, indent, identPrefix, flagPrefix string, topLevel bool) {
	for _, p := range body {
		if p.Type == "object" && len(p.Fields) > 0 && depth+1 < maxBodyFlagDepth {
			ident := identPrefix + toCamel(paramIdent(p))
			flag := joinFlag(flagPrefix, publicFlagName(p))
			writeStdinChangedFlagsRec(b, p.Fields, depth+1, indent, ident, flag, false)
			continue
		}
		flag := joinFlag(flagPrefix, publicFlagName(p))
		names := []string{flag}
		if topLevel {
			names = append(names, publicFlagAliases(p)...)
		}
		for _, name := range names {
			fmt.Fprintf(b, "%sif cmd.Flags().Changed(%q) {\n", indent, name)
			fmt.Fprintf(b, "%s\tstdinChangedBodyFlags = append(stdinChangedBodyFlags, %q)\n", indent, "--"+name)
			fmt.Fprintf(b, "%s}\n", indent)
		}
	}
}
