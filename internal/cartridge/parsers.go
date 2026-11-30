package cartridge

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/net/html"
)

// ParseResponse decodes raw HTTP or browser response bytes according to parser
// and optional extract rules. Returned values use standard JSON-compatible Go
// types ([]any, map[string]any, string, float64, bool) so ExtractPath and
// ProjectFields work uniformly across every parser mode.
func ParseResponse(raw []byte, parser ParserType, rules *ExtractRules) (any, error) {
	mode := ParserType(strings.ToLower(strings.TrimSpace(string(parser))))
	switch mode {
	case ParserAuto:
		var decoded any
		if err := json.Unmarshal(raw, &decoded); err == nil {
			return decoded, nil
		}
		if rules != nil && (rules.Regex != "" || len(rules.Fields) > 0) {
			return parseTextResponse(string(raw), rules)
		}
		return map[string]any{"text": string(raw)}, nil
	case ParserJSON:
		var decoded any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return nil, fmt.Errorf("parsing json response: %w", err)
		}
		return decoded, nil
	case ParserText:
		return parseTextResponse(string(raw), rules)
	case ParserRSS:
		return parseRSSResponse(raw)
	case ParserHTML:
		return parseHTMLResponse(raw, rules)
	case ParserRSC:
		return parseRSCResponse(raw, rules)
	default:
		return nil, fmt.Errorf("unsupported parser %q", parser)
	}
}

func parseTextResponse(text string, rules *ExtractRules) (any, error) {
	if rules == nil {
		return map[string]any{"text": text}, nil
	}
	if rules.Regex != "" {
		re, err := regexp.Compile(rules.Regex)
		if err != nil {
			return nil, fmt.Errorf("compiling extract_rules.regex: %w", err)
		}
		matches := re.FindAllStringSubmatch(text, -1)
		names := re.SubexpNames()
		rows := make([]any, 0, len(matches))
		for _, m := range matches {
			row := make(map[string]any)
			hasNamed := false
			for i, name := range names {
				if i == 0 || name == "" || i >= len(m) {
					continue
				}
				row[name] = strings.TrimSpace(m[i])
				hasNamed = true
			}
			if !hasNamed {
				if len(m) > 1 {
					row["match"] = strings.TrimSpace(m[1])
				} else if len(m) == 1 {
					row["match"] = strings.TrimSpace(m[0])
				}
			}
			rows = append(rows, row)
		}
		return rows, nil
	}
	if len(rules.Fields) > 0 {
		obj := make(map[string]any, len(rules.Fields))
		for name, rule := range rules.Fields {
			if val := applyFieldRegex(text, rule); val != "" {
				obj[name] = val
			}
		}
		return obj, nil
	}
	return map[string]any{"text": text}, nil
}

type rssDocument struct {
	Channel struct {
		Title string    `xml:"title"`
		Items []rssItem `xml:"item"`
	} `xml:"channel"`
	// Atom fallback fields.
	FeedTitle string      `xml:"title"`
	Entries   []atomEntry `xml:"entry"`
}

type rssItem struct {
	Title       string   `xml:"title"`
	Link        string   `xml:"link"`
	Description string   `xml:"description"`
	PubDate     string   `xml:"pubDate"`
	Author      string   `xml:"author"`
	Creator     string   `xml:"creator"`
	GUID        string   `xml:"guid"`
	Categories  []string `xml:"category"`
}

type atomEntry struct {
	Title     string     `xml:"title"`
	Links     []atomLink `xml:"link"`
	Summary   string     `xml:"summary"`
	Content   string     `xml:"content"`
	Published string     `xml:"published"`
	Updated   string     `xml:"updated"`
	ID        string     `xml:"id"`
	Author    struct {
		Name string `xml:"name"`
	} `xml:"author"`
}

type atomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr"`
}

func parseRSSResponse(raw []byte) (any, error) {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	dec.Strict = false
	var doc rssDocument
	if err := dec.Decode(&doc); err != nil && err != io.EOF {
		return nil, fmt.Errorf("parsing rss/atom feed: %w", err)
	}
	if len(doc.Channel.Items) > 0 {
		rows := make([]any, 0, len(doc.Channel.Items))
		for _, item := range doc.Channel.Items {
			author := strings.TrimSpace(item.Author)
			if author == "" {
				author = strings.TrimSpace(item.Creator)
			}
			row := map[string]any{
				"title":     cleanFeedText(item.Title),
				"link":      strings.TrimSpace(item.Link),
				"published": strings.TrimSpace(item.PubDate),
				"summary":   cleanFeedText(item.Description),
				"guid":      strings.TrimSpace(item.GUID),
			}
			if author != "" {
				row["author"] = author
			}
			if len(item.Categories) > 0 {
				cats := make([]any, 0, len(item.Categories))
				for _, c := range item.Categories {
					if trimmed := strings.TrimSpace(c); trimmed != "" {
						cats = append(cats, trimmed)
					}
				}
				if len(cats) > 0 {
					row["categories"] = cats
				}
			}
			rows = append(rows, row)
		}
		return rows, nil
	}
	if len(doc.Entries) > 0 {
		rows := make([]any, 0, len(doc.Entries))
		for _, entry := range doc.Entries {
			link := ""
			for _, l := range entry.Links {
				if l.Href == "" {
					continue
				}
				if l.Rel == "" || l.Rel == "alternate" {
					link = l.Href
					break
				}
				if link == "" {
					link = l.Href
				}
			}
			pub := strings.TrimSpace(entry.Published)
			if pub == "" {
				pub = strings.TrimSpace(entry.Updated)
			}
			summary := cleanFeedText(entry.Summary)
			if summary == "" {
				summary = cleanFeedText(entry.Content)
			}
			row := map[string]any{
				"title":     cleanFeedText(entry.Title),
				"link":      strings.TrimSpace(link),
				"published": pub,
				"summary":   summary,
				"guid":      strings.TrimSpace(entry.ID),
			}
			if name := strings.TrimSpace(entry.Author.Name); name != "" {
				row["author"] = name
			}
			rows = append(rows, row)
		}
		return rows, nil
	}
	return []any{}, nil
}

func cleanFeedText(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.Contains(trimmed, "<") && strings.Contains(trimmed, ">") {
		if root, err := html.Parse(strings.NewReader(trimmed)); err == nil {
			trimmed = collapseWhitespace(nodeTextContent(root))
		}
	}
	return collapseWhitespace(html.UnescapeString(trimmed))
}

func parseHTMLResponse(raw []byte, rules *ExtractRules) (any, error) {
	doc, err := html.Parse(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("parsing html response: %w", err)
	}
	if rules == nil {
		return defaultHTMLDocument(doc), nil
	}
	if rules.ItemSelector != "" {
		nodes := querySelectorAll(doc, rules.ItemSelector)
		rows := make([]any, 0, len(nodes))
		for _, n := range nodes {
			if len(rules.Fields) == 0 {
				text := collapseWhitespace(nodeTextContent(n))
				if text != "" {
					rows = append(rows, map[string]any{"text": text})
				}
				continue
			}
			row := extractHTMLFields(n, rules.Fields)
			if len(row) > 0 {
				rows = append(rows, row)
			}
		}
		return rows, nil
	}
	if rules.Regex != "" {
		return parseTextResponse(string(raw), rules)
	}
	if len(rules.Fields) > 0 {
		return extractHTMLFields(doc, rules.Fields), nil
	}
	return defaultHTMLDocument(doc), nil
}

func defaultHTMLDocument(doc *html.Node) map[string]any {
	title := ""
	if titleNodes := querySelectorAll(doc, "title"); len(titleNodes) > 0 {
		title = collapseWhitespace(nodeTextContent(titleNodes[0]))
	}
	linkNodes := querySelectorAll(doc, "a[href]")
	links := make([]any, 0, min(len(linkNodes), 50))
	for _, a := range linkNodes {
		if len(links) >= 50 {
			break
		}
		href := strings.TrimSpace(nodeAttr(a, "href"))
		text := collapseWhitespace(nodeTextContent(a))
		if href == "" || text == "" {
			continue
		}
		links = append(links, map[string]any{"text": text, "href": href})
	}
	return map[string]any{
		"title": title,
		"links": links,
		"text":  truncate(collapseWhitespace(nodeTextContent(doc)), 4000),
	}
}

func extractHTMLFields(scope *html.Node, fields map[string]FieldRule) map[string]any {
	row := make(map[string]any, len(fields))
	for name, rule := range fields {
		candidates := []*html.Node{scope}
		if strings.TrimSpace(rule.Selector) != "" {
			matches := querySelectorAll(scope, rule.Selector)
			if len(matches) == 0 {
				continue
			}
			candidates = matches
		}
		shouldTrim := true
		if rule.Trim != nil {
			shouldTrim = *rule.Trim
		}
		var val string
		for _, target := range candidates {
			var cand string
			if rule.Attr != "" {
				cand = nodeAttr(target, rule.Attr)
			} else {
				cand = nodeTextContent(target)
			}
			if shouldTrim {
				cand = collapseWhitespace(cand)
			}
			if rule.Regex != "" {
				cand = applyFieldRegex(cand, rule)
			}
			if cand != "" {
				val = cand
				break
			}
		}
		if val == "" {
			continue
		}
		if rule.Prefix != "" && !strings.HasPrefix(val, "http://") && !strings.HasPrefix(val, "https://") {
			val = rule.Prefix + val
		}
		row[name] = val
	}
	return row
}

func applyFieldRegex(input string, rule FieldRule) string {
	if rule.Regex == "" {
		return strings.TrimSpace(input)
	}
	re, err := regexp.Compile(rule.Regex)
	if err != nil {
		return ""
	}
	m := re.FindStringSubmatch(input)
	if len(m) == 0 {
		return ""
	}
	group := rule.Group
	if group <= 0 && len(m) > 1 {
		group = 1
	}
	if group >= len(m) {
		group = 0
	}
	return strings.TrimSpace(m[group])
}

// nextFPushRe locates Next.js App Router RSC flight chunks pushed via
// `self.__next_f.push([1,"..."])` in SSR HTML responses.
var nextFPushRe = regexp.MustCompile(`__next_f\.push\(\s*\[\s*\d+\s*,\s*("(?:\\.|[^"\\])*")\s*\]\s*\)`)

func parseRSCResponse(raw []byte, rules *ExtractRules) (any, error) {
	body := string(raw)
	matches := nextFPushRe.FindAllStringSubmatch(body, -1)

	var stream strings.Builder
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		var unescaped string
		if err := json.Unmarshal([]byte(m[1]), &unescaped); err == nil {
			stream.WriteString(unescaped)
		}
	}
	// If the caller already passed a raw flight stream (no HTML wrapper), parse it directly.
	flight := stream.String()
	if flight == "" {
		flight = body
	}

	// Collect top-level JSON objects/arrays from line-delimited RSC chunks
	// (`<hexId>:<json>`) as well as direct JSON payloads.
	var chunks []any
	for line := range strings.SplitSeq(flight, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		payload := trimmed
		if idx := strings.IndexByte(trimmed, ':'); idx > 0 && idx <= 8 {
			candidate := strings.TrimSpace(trimmed[idx+1:])
			if strings.HasPrefix(candidate, "{") || strings.HasPrefix(candidate, "[") {
				payload = candidate
			}
		}
		if !strings.HasPrefix(payload, "{") && !strings.HasPrefix(payload, "[") {
			continue
		}
		var parsed any
		if err := json.Unmarshal([]byte(payload), &parsed); err == nil {
			chunks = append(chunks, parsed)
		}
	}

	var result any = chunks
	if rules != nil && strings.TrimSpace(rules.RSCKey) != "" {
		key := strings.TrimSpace(rules.RSCKey)
		var found []any
		sawSlice := false
		for _, ch := range chunks {
			collectRSCKey(ch, key, &found, &sawSlice)
		}
		if len(found) == 1 && !sawSlice {
			result = found[0]
		} else {
			result = found
		}
	}

	if rules != nil && len(rules.Fields) > 0 {
		result = applyRSCFieldRules(result, rules.Fields)
	}
	return result, nil
}

func collectRSCKey(node any, key string, out *[]any, sawSlice *bool) {
	switch v := node.(type) {
	case map[string]any:
		if val, ok := v[key]; ok {
			if sl, isSlice := val.([]any); isSlice {
				*sawSlice = true
				*out = append(*out, sl...)
			} else if val != nil {
				*out = append(*out, val)
			}
		}
		for _, child := range v {
			collectRSCKey(child, key, out, sawSlice)
		}
	case []any:
		for _, item := range v {
			collectRSCKey(item, key, out, sawSlice)
		}
	}
}

func applyRSCFieldRules(data any, fields map[string]FieldRule) any {
	projectItem := func(item any) map[string]any {
		row := make(map[string]any, len(fields))
		for name, rule := range fields {
			path := rule.Path
			if path == "" {
				path = name
			}
			val := ExtractPath(item, path)
			if val == nil {
				continue
			}
			if str, ok := val.(string); ok {
				if rule.Regex != "" {
					str = applyFieldRegex(str, rule)
				}
				if str == "" {
					continue
				}
				if rule.Prefix != "" && !strings.HasPrefix(str, "http://") && !strings.HasPrefix(str, "https://") {
					str = rule.Prefix + str
				}
				row[name] = str
			} else {
				row[name] = val
			}
		}
		return row
	}

	switch typed := data.(type) {
	case []any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			row := projectItem(item)
			if len(row) > 0 {
				out = append(out, row)
			}
		}
		return out
	case map[string]any:
		return projectItem(typed)
	default:
		return data
	}
}

// --- Lightweight CSS selector matcher over golang.org/x/net/html ---

type simpleSelector struct {
	tag     string
	id      string
	classes []string
	attrs   []attrSelector
}

type attrSelector struct {
	name string
	op   string // "", "=", "*=", "^=", "$="
	val  string
}

type selectorStep struct {
	sel         simpleSelector
	directChild bool
}

func querySelectorAll(root *html.Node, selector string) []*html.Node {
	if root == nil || strings.TrimSpace(selector) == "" {
		return nil
	}
	var results []*html.Node
	seen := make(map[*html.Node]bool)
	for rawGroup := range strings.SplitSeq(selector, ",") {
		steps := parseSelectorChain(strings.TrimSpace(rawGroup))
		if len(steps) == 0 {
			continue
		}
		walkHTML(root, func(n *html.Node) {
			if n.Type != html.ElementNode || seen[n] {
				return
			}
			if matchesChain(n, root, steps) {
				seen[n] = true
				results = append(results, n)
			}
		})
	}
	return results
}

func walkHTML(n *html.Node, visit func(*html.Node)) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		visit(c)
		walkHTML(c, visit)
	}
}

func parseSelectorChain(chain string) []selectorStep {
	if chain == "" {
		return nil
	}
	// Normalize `>` combinators so we can tokenize cleanly.
	normalized := strings.ReplaceAll(chain, ">", " > ")
	tokens := strings.Fields(normalized)
	var steps []selectorStep
	nextDirect := false
	for _, tok := range tokens {
		if tok == ">" {
			nextDirect = true
			continue
		}
		steps = append(steps, selectorStep{
			sel:         parseSimpleSelector(tok),
			directChild: nextDirect,
		})
		nextDirect = false
	}
	return steps
}

func parseSimpleSelector(tok string) simpleSelector {
	var s simpleSelector
	i := 0
	n := len(tok)
	for i < n {
		switch tok[i] {
		case '#':
			i++
			start := i
			for i < n && tok[i] != '.' && tok[i] != '#' && tok[i] != '[' {
				i++
			}
			s.id = tok[start:i]
		case '.':
			i++
			start := i
			for i < n && tok[i] != '.' && tok[i] != '#' && tok[i] != '[' {
				i++
			}
			if cls := tok[start:i]; cls != "" {
				s.classes = append(s.classes, cls)
			}
		case '[':
			i++
			end := strings.IndexByte(tok[i:], ']')
			if end < 0 {
				i = n
				break
			}
			inner := tok[i : i+end]
			i += end + 1
			s.attrs = append(s.attrs, parseAttrSelector(inner))
		default:
			start := i
			for i < n && tok[i] != '.' && tok[i] != '#' && tok[i] != '[' {
				i++
			}
			tag := strings.ToLower(tok[start:i])
			if tag != "*" {
				s.tag = tag
			}
		}
	}
	return s
}

func parseAttrSelector(inner string) attrSelector {
	for _, op := range []string{"*=", "^=", "$=", "="} {
		if k, v, ok := strings.Cut(inner, op); ok {
			v = strings.TrimSpace(v)
			v = strings.Trim(v, `"'`)
			return attrSelector{name: strings.ToLower(strings.TrimSpace(k)), op: op, val: v}
		}
	}
	return attrSelector{name: strings.ToLower(strings.TrimSpace(inner))}
}

func matchesChain(node, root *html.Node, steps []selectorStep) bool {
	return matchStepAt(node, root, steps, len(steps)-1)
}

func matchStepAt(node, root *html.Node, steps []selectorStep, idx int) bool {
	if node == nil || node.Type != html.ElementNode {
		return false
	}
	if !matchesSimple(node, steps[idx].sel) {
		return false
	}
	if idx == 0 {
		return true
	}
	if steps[idx].directChild {
		parent := node.Parent
		if parent == nil || parent == root {
			return false
		}
		return matchStepAt(parent, root, steps, idx-1)
	}
	for anc := node.Parent; anc != nil && anc != root; anc = anc.Parent {
		if matchStepAt(anc, root, steps, idx-1) {
			return true
		}
	}
	return false
}

func matchesSimple(n *html.Node, s simpleSelector) bool {
	if s.tag != "" && !strings.EqualFold(n.Data, s.tag) {
		return false
	}
	if s.id != "" && nodeAttr(n, "id") != s.id {
		return false
	}
	if len(s.classes) > 0 {
		nodeClasses := strings.Fields(nodeAttr(n, "class"))
		for _, want := range s.classes {
			if !slices.Contains(nodeClasses, want) {
				return false
			}
		}
	}
	for _, a := range s.attrs {
		val, ok := nodeAttrLookup(n, a.name)
		if !ok {
			return false
		}
		switch a.op {
		case "":
		case "=":
			if val != a.val {
				return false
			}
		case "*=":
			if !strings.Contains(val, a.val) {
				return false
			}
		case "^=":
			if !strings.HasPrefix(val, a.val) {
				return false
			}
		case "$=":
			if !strings.HasSuffix(val, a.val) {
				return false
			}
		}
	}
	return true
}

func nodeAttr(n *html.Node, name string) string {
	val, _ := nodeAttrLookup(n, name)
	return val
}

func nodeAttrLookup(n *html.Node, name string) (string, bool) {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, name) {
			return a.Val, true
		}
	}
	return "", false
}

func nodeTextContent(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if cur.Type == html.ElementNode && (strings.EqualFold(cur.Data, "script") || strings.EqualFold(cur.Data, "style")) {
			return
		}
		if cur.Type == html.TextNode {
			b.WriteString(cur.Data)
			b.WriteByte(' ')
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
