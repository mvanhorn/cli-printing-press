// Zero-dependency embeddable Printing Press Cartridge v1/v2 runtime for
// Node, Bun, Deno, browser extensions (Ardia, Chrome), and JS/TS agent frameworks.

export const SCHEMA_V1 = "pp-cartridge/v1";
export const SCHEMA_V2 = "pp-cartridge/v2";

export class ExecError extends Error {
  constructor({ code, httpStatus = 0, errorClass, message }) {
    super(message);
    this.name = "ExecError";
    this.code = code;
    this.httpStatus = httpStatus;
    this.errorClass = errorClass;
  }
}

export function isHostAllowed(hostname, allowedHosts) {
  const h = String(hostname || "").toLowerCase().trim();
  if (!h || !Array.isArray(allowedHosts) || allowedHosts.length === 0) {
    return false;
  }
  for (const raw of allowedHosts) {
    const a = String(raw || "").toLowerCase().trim();
    if (!a) continue;
    if (a.startsWith(".")) {
      const apex = a.slice(1);
      if (apex && (h === apex || h.endsWith(a))) return true;
      continue;
    }
    if (a.startsWith("*.")) {
      const apex = a.slice(2);
      if (apex && (h === apex || h.endsWith("." + apex))) return true;
      continue;
    }
    if (h === a) return true;
  }
  return false;
}

export function isMutatingCommand(cartridge, cmdName) {
  const cmd = cartridge?.commands?.[cmdName];
  if (cmd?.mutates) return true;
  return Array.isArray(cartridge?.trust?.mutates) && cartridge.trust.mutates.includes(cmdName);
}

export function validateCartridge(c) {
  if (!c || typeof c !== "object") {
    throw new ExecError({ code: 2, errorClass: "usage", message: "cartridge is required" });
  }
  if (c.schema !== SCHEMA_V1 && c.schema !== SCHEMA_V2) {
    throw new ExecError({
      code: 2,
      errorClass: "usage",
      message: `unsupported cartridge schema ${JSON.stringify(c.schema)}`,
    });
  }
  if (!c.name || !String(c.name).trim()) {
    throw new ExecError({ code: 2, errorClass: "usage", message: "cartridge name is required" });
  }
  const allowed = c.trust?.allowed_hosts || [];
  for (const host of allowed) {
    const h = String(host || "").trim();
    if (!h || h === "*" || h === "*.*") {
      throw new ExecError({
        code: 2,
        errorClass: "blocked",
        message: `unsafe wildcard host ${JSON.stringify(host)} in trust.allowed_hosts`,
      });
    }
  }
  if (!c.commands || Object.keys(c.commands).length === 0) {
    throw new ExecError({ code: 2, errorClass: "usage", message: "cartridge must define at least one command" });
  }
  for (const [cmdName, cmd] of Object.entries(c.commands)) {
    for (const [paramName, pSpec] of Object.entries(cmd.params || {})) {
      if (pSpec?.strip_regex) {
        try {
          compileSharedRegex(pSpec.strip_regex, "g");
        } catch (err) {
          throw new ExecError({
            code: 2,
            errorClass: "usage",
            message: `command ${cmdName} param ${paramName} invalid strip_regex: ${err.message}`,
          });
        }
      }
    }
    if (Array.isArray(cmd.steps) && cmd.steps.length > 0) {
      for (let i = 0; i < cmd.steps.length; i++) {
        validateURLHost(c, `${cmdName}.${cmd.steps[i].name || `step[${i}]`}`, cmd.steps[i].url);
      }
      continue;
    }
    const driver = effectiveDriver(cmd);
    if (driver === "http" || driver === "graphql") {
      validateURLHost(c, cmdName, cmd.url);
    }
  }
}

function validateURLHost(c, label, rawURL) {
  if (!rawURL || !String(rawURL).trim()) {
    throw new ExecError({ code: 2, errorClass: "usage", message: `command ${label} requires url` });
  }
  let parsed;
  try {
    parsed = new URL(rawURL.replace(/\{[^}]+\}/g, "placeholder"));
  } catch {
    throw new ExecError({ code: 2, errorClass: "usage", message: `command ${label} has invalid url ${rawURL}` });
  }
  if (!isHostAllowed(parsed.hostname, c.trust?.allowed_hosts || [])) {
    throw new ExecError({
      code: 2,
      errorClass: "blocked",
      message: `command ${label} target host ${parsed.hostname} is not in trust.allowed_hosts`,
    });
  }
}

function effectiveDriver(cmd) {
  if (cmd?.driver && String(cmd.driver).trim()) {
    return String(cmd.driver).trim().toLowerCase();
  }
  if (Array.isArray(cmd?.steps) && cmd.steps.length > 0) {
    return effectiveStepDriver(cmd.steps[cmd.steps.length - 1]);
  }
  if (cmd?.graphql_query || cmd?.persisted_query) return "graphql";
  return "http";
}

function effectiveStepDriver(step) {
  if (step?.driver && String(step.driver).trim()) {
    return String(step.driver).trim().toLowerCase();
  }
  if (step?.graphql_query || step?.persisted_query) return "graphql";
  return "http";
}

export function extractPath(root, expr) {
  const path = String(expr || "").trim();
  if (!path || path === "$") return root;
  const cleaned = path.startsWith("$.") ? path.slice(2) : path.startsWith("$") ? path.slice(1) : path;
  const segments = splitPath(cleaned);
  return evalSegments(root, segments);
}

function splitPath(path) {
  const out = [];
  let cur = "";
  for (let i = 0; i < path.length; i++) {
    const ch = path[i];
    if (ch === ".") {
      if (cur) {
        out.push(cur);
        cur = "";
      }
    } else if (ch === "[") {
      if (cur) {
        out.push(cur);
        cur = "";
      }
      cur += ch;
    } else if (ch === "]") {
      cur += ch;
      out.push(cur);
      cur = "";
    } else {
      cur += ch;
    }
  }
  if (cur) out.push(cur);
  return out;
}

function evalSegments(cur, segments) {
  if (cur === null || cur === undefined || segments.length === 0) return cur;
  const [seg, ...rest] = segments;

  if (seg === "[*]") {
    if (!Array.isArray(cur)) return null;
    if (rest.length === 0) return cur;
    const collected = [];
    for (const item of cur) {
      const val = evalSegments(item, rest);
      if (val === null || val === undefined) continue;
      if (Array.isArray(val)) collected.push(...val);
      else collected.push(val);
    }
    return collected;
  }

  if (seg.startsWith("[") && seg.endsWith("]")) {
    const idx = Number.parseInt(seg.slice(1, -1), 10);
    if (!Array.isArray(cur) || Number.isNaN(idx) || idx < 0 || idx >= cur.length) return null;
    return evalSegments(cur[idx], rest);
  }

  if (Array.isArray(cur)) {
    const collected = [];
    for (const item of cur) {
      const val = evalSegments(item, segments);
      if (val !== null && val !== undefined) collected.push(val);
    }
    return collected;
  }

  if (typeof cur === "object") {
    if (!(seg in cur)) return null;
    return evalSegments(cur[seg], rest);
  }
  return null;
}

export function projectFields(data, fields) {
  if (!Array.isArray(fields) || fields.length === 0 || data === null || data === undefined) {
    return data;
  }
  if (Array.isArray(data)) {
    return data.map((item) => projectObject(item, fields));
  }
  if (typeof data === "object") {
    return projectObject(data, fields);
  }
  return data;
}

function projectObject(item, fields) {
  if (!item || typeof item !== "object" || Array.isArray(item)) return item;
  const out = {};
  for (const raw of fields) {
    const f = String(raw || "").trim();
    if (!f) continue;
    const eq = f.indexOf("=");
    const key = eq >= 0 ? f.slice(0, eq).trim() : f;
    const expr = eq >= 0 ? f.slice(eq + 1).trim() : f;
    const val = extractPath(item, expr);
    if (val !== null && val !== undefined) {
      out[key] = val;
    }
  }
  return out;
}

function stringifyField(item, expr) {
  const val = extractPath(item, expr);
  if (val === null || val === undefined) return "";
  if (typeof val === "string") return val;
  if (typeof val === "number" || typeof val === "boolean") return String(val);
  return JSON.stringify(val);
}

export function parseResponse(rawText, parser = "", rules = null) {
  const text = String(rawText ?? "");
  const mode = String(parser || "").toLowerCase().trim();
  switch (mode) {
    case "":
      try {
        return JSON.parse(text);
      } catch {
        if (rules && (rules.regex || (rules.fields && Object.keys(rules.fields).length > 0))) {
          return parseTextResponse(text, rules);
        }
        return { text };
      }
    case "json":
      return JSON.parse(text);
    case "text":
      return parseTextResponse(text, rules);
    case "rss":
      return parseRSSResponse(text);
    case "html":
      return parseHTMLResponse(text, rules);
    case "rsc":
      return parseRSCResponse(text, rules);
    default:
      throw new Error(`unsupported parser ${JSON.stringify(parser)}`);
  }
}

// compileSharedRegex translates Go/RE2 named capture groups (?P<name>...) and
// leading inline flags (?i), (?m), (?s) into JavaScript RegExp syntax so
// cartridges authored for Go run identically in the JS/TS runtime.
function compileSharedRegex(pattern, extraFlags = "") {
  let src = String(pattern || "");
  let flags = extraFlags;
  const inlineMatch = src.match(/^\(\?([ims]+)\)/);
  if (inlineMatch) {
    for (const f of inlineMatch[1]) {
      if (!flags.includes(f)) flags += f;
    }
    src = src.slice(inlineMatch[0].length);
  }
  src = src.replace(/\(\?P<([a-zA-Z_][a-zA-Z0-9_]*)>/g, "(?<$1>");
  return new RegExp(src, flags);
}

function parseTextResponse(text, rules) {
  if (!rules) return { text };
  if (rules.regex) {
    const re = compileSharedRegex(rules.regex, "g");
    const rows = [];
    for (const m of text.matchAll(re)) {
      if (m.groups && Object.keys(m.groups).length > 0) {
        const row = {};
        for (const [k, v] of Object.entries(m.groups)) {
          row[k] = String(v || "").trim();
        }
        rows.push(row);
      } else {
        rows.push({ match: String(m[1] ?? m[0] ?? "").trim() });
      }
    }
    return rows;
  }
  if (rules.fields && Object.keys(rules.fields).length > 0) {
    const obj = {};
    for (const [name, rule] of Object.entries(rules.fields)) {
      const val = applyFieldRegex(text, rule);
      if (val) obj[name] = val;
    }
    return obj;
  }
  return { text };
}

function collapseWhitespace(s) {
  return String(s || "").replace(/\s+/g, " ").trim();
}

function decodeEntities(s) {
  return String(s || "")
    .replace(/<!\[CDATA\[([\s\S]*?)\]\]>/g, "$1")
    .replace(/&amp;/g, "&")
    .replace(/&lt;/g, "<")
    .replace(/&gt;/g, ">")
    .replace(/&quot;/g, '"')
    .replace(/&#39;|&apos;/g, "'")
    .replace(/&nbsp;/g, " ");
}

function stripTags(s) {
  return collapseWhitespace(decodeEntities(String(s || "").replace(/<script[\s\S]*?<\/script>/gi, " ").replace(/<style[\s\S]*?<\/style>/gi, " ").replace(/<[^>]+>/g, " ")));
}

function xmlTagValue(block, tag) {
  const re = new RegExp(`<${tag}(?:\\s[^>]*)?>([\\s\\S]*?)<\\/${tag}>`, "i");
  const m = block.match(re);
  return m ? decodeEntities(m[1]).trim() : "";
}

function parseRSSResponse(xml) {
  const itemMatches = [...xml.matchAll(/<item(?:\s[^>]*)?>([\s\S]*?)<\/item>/gi)];
  if (itemMatches.length > 0) {
    return itemMatches.map((m) => {
      const block = m[1];
      const row = {
        title: stripTags(xmlTagValue(block, "title")),
        link: xmlTagValue(block, "link"),
        published: xmlTagValue(block, "pubDate"),
        summary: stripTags(xmlTagValue(block, "description")),
        guid: xmlTagValue(block, "guid"),
      };
      const author = xmlTagValue(block, "author") || xmlTagValue(block, "dc:creator");
      if (author) row.author = author;
      return row;
    });
  }
  const entryMatches = [...xml.matchAll(/<entry(?:\s[^>]*)?>([\s\S]*?)<\/entry>/gi)];
  return entryMatches.map((m) => {
    const block = m[1];
    const linkMatch = block.match(/<link[^>]*href=["']([^"']+)["']/i);
    return {
      title: stripTags(xmlTagValue(block, "title")),
      link: linkMatch ? decodeEntities(linkMatch[1]) : "",
      published: xmlTagValue(block, "published") || xmlTagValue(block, "updated"),
      summary: stripTags(xmlTagValue(block, "summary") || xmlTagValue(block, "content")),
      guid: xmlTagValue(block, "id"),
    };
  });
}

// Lightweight zero-dependency HTML DOM parser for CSS selector extraction.
const VOID_TAGS = new Set(["area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "param", "source", "track", "wbr"]);

function parseHTMLTree(raw) {
  const root = { tag: "#document", attrs: {}, children: [], parent: null, text: "" };
  let cur = root;
  const tokenRe = /<!--[\s\S]*?-->|<\/([a-zA-Z0-9-]+)\s*>|<([a-zA-Z0-9-]+)([^>]*?)(\/?)>|([^<]+)/g;
  for (const m of raw.matchAll(tokenRe)) {
    if (m[1]) {
      const closeTag = m[1].toLowerCase();
      let p = cur;
      while (p && p.tag !== "#document") {
        if (p.tag === closeTag) {
          cur = p.parent || root;
          break;
        }
        p = p.parent;
      }
    } else if (m[2]) {
      const tag = m[2].toLowerCase();
      const attrs = parseAttrs(m[3] || "");
      const node = { tag, attrs, children: [], parent: cur, text: "" };
      cur.children.push(node);
      if (!m[4] && !VOID_TAGS.has(tag)) {
        cur = node;
      }
    } else if (m[5]) {
      cur.children.push({ tag: "#text", attrs: {}, children: [], parent: cur, text: decodeEntities(m[5]) });
    }
  }
  return root;
}

function parseAttrs(raw) {
  const attrs = {};
  const re = /([a-zA-Z0-9_:-]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>`]+)))?/g;
  for (const m of raw.matchAll(re)) {
    attrs[m[1].toLowerCase()] = decodeEntities(m[2] ?? m[3] ?? m[4] ?? "");
  }
  return attrs;
}

function nodeText(node) {
  if (!node) return "";
  if (node.tag === "#text") return node.text;
  if (node.tag === "script" || node.tag === "style") return "";
  return node.children.map(nodeText).join(" ");
}

function parseSimpleSelector(tok) {
  const s = { tag: "", id: "", classes: [], attrs: [] };
  let i = 0;
  while (i < tok.length) {
    const ch = tok[i];
    if (ch === "#") {
      i++;
      const start = i;
      while (i < tok.length && !".#[".includes(tok[i])) i++;
      s.id = tok.slice(start, i);
    } else if (ch === ".") {
      i++;
      const start = i;
      while (i < tok.length && !".#[".includes(tok[i])) i++;
      const cls = tok.slice(start, i);
      if (cls) s.classes.push(cls);
    } else if (ch === "[") {
      i++;
      const end = tok.indexOf("]", i);
      const inner = end >= 0 ? tok.slice(i, end) : tok.slice(i);
      i = end >= 0 ? end + 1 : tok.length;
      let matched = false;
      for (const op of ["*=", "^=", "$=", "="]) {
        const idx = inner.indexOf(op);
        if (idx >= 0) {
          s.attrs.push({
            name: inner.slice(0, idx).trim().toLowerCase(),
            op,
            val: inner.slice(idx + op.length).trim().replace(/^["']|["']$/g, ""),
          });
          matched = true;
          break;
        }
      }
      if (!matched) s.attrs.push({ name: inner.trim().toLowerCase(), op: "", val: "" });
    } else {
      const start = i;
      while (i < tok.length && !".#[".includes(tok[i])) i++;
      const tag = tok.slice(start, i).toLowerCase();
      if (tag !== "*") s.tag = tag;
    }
  }
  return s;
}

function matchesSimple(node, s) {
  if (!node || node.tag.startsWith("#")) return false;
  if (s.tag && node.tag !== s.tag) return false;
  if (s.id && node.attrs.id !== s.id) return false;
  if (s.classes.length > 0) {
    const cls = String(node.attrs.class || "").split(/\s+/).filter(Boolean);
    for (const want of s.classes) {
      if (!cls.includes(want)) return false;
    }
  }
  for (const a of s.attrs) {
    if (!(a.name in node.attrs)) return false;
    const val = node.attrs[a.name];
    if (a.op === "=" && val !== a.val) return false;
    if (a.op === "*=" && !val.includes(a.val)) return false;
    if (a.op === "^=" && !val.startsWith(a.val)) return false;
    if (a.op === "$=" && !val.endsWith(a.val)) return false;
  }
  return true;
}

function querySelectorAll(root, selector) {
  const results = [];
  const seen = new Set();
  for (const rawGroup of String(selector || "").split(",")) {
    const tokens = rawGroup.trim().replace(/>/g, " > ").split(/\s+/).filter(Boolean);
    if (tokens.length === 0) continue;
    const steps = [];
    let nextDirect = false;
    for (const tok of tokens) {
      if (tok === ">") {
        nextDirect = true;
        continue;
      }
      steps.push({ sel: parseSimpleSelector(tok), direct: nextDirect });
      nextDirect = false;
    }
    const walk = (n) => {
      for (const ch of n.children) {
        if (!ch.tag.startsWith("#") && !seen.has(ch) && matchStepAt(ch, root, steps, steps.length - 1)) {
          seen.add(ch);
          results.push(ch);
        }
        walk(ch);
      }
    };
    walk(root);
  }
  return results;
}

function matchStepAt(node, root, steps, idx) {
  if (!matchesSimple(node, steps[idx].sel)) return false;
  if (idx === 0) return true;
  if (steps[idx].direct) {
    if (!node.parent || node.parent === root) return false;
    return matchStepAt(node.parent, root, steps, idx - 1);
  }
  for (let anc = node.parent; anc && anc !== root; anc = anc.parent) {
    if (matchStepAt(anc, root, steps, idx - 1)) return true;
  }
  return false;
}

function applyFieldRegex(input, rule) {
  if (!rule?.regex) return String(input || "").trim();
  const m = String(input || "").match(compileSharedRegex(rule.regex));
  if (!m) return "";
  let g = rule.group || 0;
  if (g <= 0 && m.length > 1) g = 1;
  if (g >= m.length) g = 0;
  return String(m[g] || "").trim();
}

function extractHTMLFields(scope, fields) {
  const row = {};
  for (const [name, rule] of Object.entries(fields)) {
    let candidates = [scope];
    if (rule.selector && rule.selector.trim()) {
      const hits = querySelectorAll(scope, rule.selector);
      if (hits.length === 0) continue;
      candidates = hits;
    }
    let val = "";
    for (const target of candidates) {
      let cand = rule.attr ? target.attrs[rule.attr.toLowerCase()] || "" : nodeText(target);
      if (rule.trim !== false) cand = collapseWhitespace(cand);
      if (rule.regex) cand = applyFieldRegex(cand, rule);
      if (cand) {
        val = cand;
        break;
      }
    }
    if (!val) continue;
    if (rule.prefix && !val.startsWith("http://") && !val.startsWith("https://")) {
      val = rule.prefix + val;
    }
    row[name] = val;
  }
  return row;
}

function parseHTMLResponse(raw, rules) {
  const doc = parseHTMLTree(raw);
  if (!rules) {
    const titleNode = querySelectorAll(doc, "title")[0];
    return {
      title: titleNode ? collapseWhitespace(nodeText(titleNode)) : "",
      text: collapseWhitespace(nodeText(doc)).slice(0, 4000),
    };
  }
  if (rules.item_selector) {
    const nodes = querySelectorAll(doc, rules.item_selector);
    const rows = [];
    for (const n of nodes) {
      if (!rules.fields || Object.keys(rules.fields).length === 0) {
        const t = collapseWhitespace(nodeText(n));
        if (t) rows.push({ text: t });
        continue;
      }
      const row = extractHTMLFields(n, rules.fields);
      if (Object.keys(row).length > 0) rows.push(row);
    }
    return rows;
  }
  if (rules.regex) return parseTextResponse(raw, rules);
  if (rules.fields && Object.keys(rules.fields).length > 0) {
    return extractHTMLFields(doc, rules.fields);
  }
  return { text: collapseWhitespace(nodeText(doc)).slice(0, 4000) };
}

function parseRSCResponse(raw, rules) {
  const pushRe = /__next_f\.push\(\s*\[\s*\d+\s*,\s*("(?:\\.|[^"\\])*")\s*\]\s*\)/g;
  let flight = "";
  for (const m of raw.matchAll(pushRe)) {
    try {
      flight += JSON.parse(m[1]);
    } catch {
      // ignore malformed push chunk
    }
  }
  if (!flight) flight = raw;

  const chunks = [];
  for (const rawLine of flight.split("\n")) {
    const trimmed = rawLine.trim();
    if (!trimmed) continue;
    let payload = trimmed;
    const colon = trimmed.indexOf(":");
    if (colon > 0 && colon <= 8) {
      const cand = trimmed.slice(colon + 1).trim();
      if (cand.startsWith("{") || cand.startsWith("[")) payload = cand;
    }
    if (!payload.startsWith("{") && !payload.startsWith("[")) continue;
    try {
      chunks.push(JSON.parse(payload));
    } catch {
      // ignore non-JSON line
    }
  }

  let result = chunks;
  if (rules?.rsc_key) {
    const found = [];
    let sawArray = false;
    const key = rules.rsc_key.trim();
    const walk = (node) => {
      if (Array.isArray(node)) {
        for (const item of node) walk(item);
      } else if (node && typeof node === "object") {
        if (key in node && node[key] !== null && node[key] !== undefined) {
          if (Array.isArray(node[key])) {
            sawArray = true;
            found.push(...node[key]);
          } else {
            found.push(node[key]);
          }
        }
        for (const child of Object.values(node)) walk(child);
      }
    };
    for (const ch of chunks) walk(ch);
    result = found.length === 1 && !sawArray ? found[0] : found;
  }

  if (rules?.fields && Object.keys(rules.fields).length > 0) {
    const mapItem = (item) => {
      const row = {};
      for (const [name, rule] of Object.entries(rules.fields)) {
        const val = extractPath(item, rule.path || name);
        if (val === null || val === undefined) continue;
        if (typeof val === "string") {
          let s = rule.regex ? applyFieldRegex(val, rule) : val;
          if (!s) continue;
          if (rule.prefix && !s.startsWith("http://") && !s.startsWith("https://")) {
            s = rule.prefix + s;
          }
          row[name] = s;
        } else {
          row[name] = val;
        }
      }
      return row;
    };
    if (Array.isArray(result)) {
      result = result.map(mapItem).filter((r) => Object.keys(r).length > 0);
    } else if (result && typeof result === "object") {
      result = mapItem(result);
    }
  }
  return result;
}

function renderTemplate(tmpl, params, urlEscape) {
  let out = String(tmpl || "");
  for (const [k, v] of Object.entries(params)) {
    const rep = urlEscape ? encodeURIComponent(String(v)) : String(v);
    out = out.split(`{${k}}`).join(rep);
  }
  return out;
}

function resolveParams(cmd, provided = {}) {
  const resolved = { ...provided };
  for (const [name, spec] of Object.entries(cmd.params || {})) {
    let val = String(resolved[name] ?? "").trim();
    if (!val && spec.default) val = String(spec.default);
    if (val && spec.strip_regex) {
      const re = compileSharedRegex(spec.strip_regex, "g");
      val = collapseWhitespace(val.replace(re, " "));
    }
    resolved[name] = val;
    if (spec.required && !val) {
      throw new ExecError({
        code: 2,
        errorClass: "usage",
        message: `missing required parameter ${name}`,
      });
    }
  }
  return resolved;
}

async function defaultFetchTransport(req) {
  let curURL = req.url;
  let curMethod = req.method || "GET";
  const curHeaders = { ...(req.headers || {}) };
  let curBody = req.body;

  for (let hop = 0; hop < 5; hop++) {
    const parsed = new URL(curURL);
    if (!isHostAllowed(parsed.hostname, req.allowedHosts)) {
      throw new ExecError({
        code: 2,
        errorClass: "blocked",
        message: `outbound host ${parsed.hostname} blocked by trust.allowed_hosts`,
      });
    }
    const init = {
      method: curMethod,
      headers: curHeaders,
      redirect: "manual",
    };
    if (curBody && curMethod !== "GET" && curMethod !== "HEAD") {
      init.body = curBody;
    }
    const resp = await fetch(curURL, init);
    if (resp.status >= 300 && resp.status < 400) {
      const loc = resp.headers.get("location");
      if (!loc) {
        throw new ExecError({ code: 2, errorClass: "blocked", message: `redirect HTTP ${resp.status} missing Location` });
      }
      const next = new URL(loc, curURL);
      if (!isHostAllowed(next.hostname, req.allowedHosts)) {
        throw new ExecError({
          code: 2,
          errorClass: "blocked",
          message: `redirect to disallowed host ${next.hostname} blocked by trust.allowed_hosts`,
        });
      }
      if (next.hostname.toLowerCase() !== parsed.hostname.toLowerCase()) {
        const configuredAuthHeader = String(req.authHeader || "").toLowerCase();
        for (const hk of Object.keys(curHeaders)) {
          const lower = hk.toLowerCase();
          if (
            lower === "authorization" ||
            lower === "cookie" ||
            lower === "x-api-key" ||
            lower === "api-key" ||
            (configuredAuthHeader && lower === configuredAuthHeader) ||
            lower.includes("token") ||
            lower.includes("secret") ||
            lower.includes("auth") ||
            lower.includes("key")
          ) {
            delete curHeaders[hk];
          }
        }
        if (req.authQueryParam) {
          next.searchParams.delete(req.authQueryParam);
        }
      }
      if (resp.status === 301 || resp.status === 302 || resp.status === 303) {
        curMethod = "GET";
        curBody = "";
      }
      curURL = next.toString();
      continue;
    }
    return { status: resp.status, body: await resp.text() };
  }
  throw new ExecError({ code: 2, errorClass: "blocked", message: "stopped after 5 redirects" });
}

function classifyStatus(status, host, body) {
  if (status === 401 || status === 403) {
    throw new ExecError({ code: 4, httpStatus: status, errorClass: "auth_error", message: `HTTP ${status} from ${host}` });
  }
  if (status === 429) {
    throw new ExecError({ code: 7, httpStatus: status, errorClass: "rate_limited", message: `HTTP 429 from ${host}` });
  }
  if (status === 404 || status === 410) {
    throw new ExecError({ code: 3, httpStatus: status, errorClass: "drift", message: `HTTP ${status} from ${host}` });
  }
  if (status >= 400) {
    throw new ExecError({
      code: 5,
      httpStatus: status,
      errorClass: "drift",
      message: `HTTP ${status} from ${host}: ${String(body || "").slice(0, 200)}`,
    });
  }
}

function detectGraphQLDrift(parsed, status) {
  if (!parsed || typeof parsed !== "object" || !Array.isArray(parsed.errors)) return;
  for (const item of parsed.errors) {
    const msg = String(item?.message || "").toLowerCase();
    const code = String(item?.extensions?.code || "").toLowerCase();
    if (
      msg.includes("persistedquerynotfound") ||
      msg.includes("persisted_query_not_found") ||
      code.includes("persisted_query") ||
      code.includes("persistedquery")
    ) {
      throw new ExecError({
        code: 5,
        httpStatus: status,
        errorClass: "drift",
        message: `GraphQL persisted query drifted: ${item?.message || code}`,
      });
    }
  }
}

function renderJSONTemplate(tmpl, params) {
  const s = String(tmpl || "");
  let out = "";
  let inString = false;
  let escaped = false;
  for (let i = 0; i < s.length; i++) {
    const ch = s[i];
    if (inString) {
      if (escaped) {
        out += ch;
        escaped = false;
        continue;
      }
      if (ch === "\\") {
        out += ch;
        escaped = true;
        continue;
      }
      if (ch === '"') {
        inString = false;
        out += ch;
        continue;
      }
    } else if (ch === '"') {
      inString = true;
      out += ch;
      continue;
    }

    if (ch === "{") {
      const closeIdx = s.indexOf("}", i + 1);
      if (closeIdx > i + 1) {
        const key = s.slice(i + 1, closeIdx);
        if (Object.prototype.hasOwnProperty.call(params, key)) {
          const val = String(params[key] ?? "");
          if (inString) {
            out += JSON.stringify(val).slice(1, -1);
          } else if (isJSONScalarLiteral(val)) {
            out += val.trim();
          } else {
            out += JSON.stringify(val);
          }
          i = closeIdx;
          continue;
        }
      }
    }
    out += ch;
  }
  return out;
}

function isJSONScalarLiteral(raw) {
  const s = String(raw || "").trim();
  if (s === "true" || s === "false" || s === "null") return true;
  if (/^-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?$/.test(s)) return true;
  return false;
}

function buildRequest(c, spec, driver, params, applyDefaultAuth = false) {
  const renderedURL = renderTemplate(spec.url, params, true);
  const u = new URL(renderedURL);
  if (!isHostAllowed(u.hostname, c.trust?.allowed_hosts || [])) {
    throw new ExecError({
      code: 2,
      errorClass: "blocked",
      message: `outbound host ${u.hostname} blocked by trust.allowed_hosts`,
    });
  }
  for (const [k, v] of Object.entries(spec.query || {})) {
    const rendered = renderTemplate(v, params, false);
    if (rendered) u.searchParams.set(k, rendered);
  }
  const method = String(spec.method || (driver === "graphql" ? "POST" : "GET")).toUpperCase();
  const headers = { Accept: "application/json, text/plain;q=0.9, */*;q=0.1" };
  let body;
  if (driver === "graphql") {
    if (spec.body && spec.body.trim()) {
      body = renderJSONTemplate(spec.body, params);
    } else {
      const payload = { variables: params };
      if (spec.graphql_query) payload.query = spec.graphql_query;
      if (spec.persisted_query) payload.operationName = spec.persisted_query;
      body = JSON.stringify(payload);
    }
    headers["Content-Type"] = "application/json";
  } else if (spec.body && spec.body.trim()) {
    const trimmed = spec.body.trim();
    body = trimmed.startsWith("{") || trimmed.startsWith("[")
      ? renderJSONTemplate(spec.body, params)
      : renderTemplate(spec.body, params, false);
    headers["Content-Type"] = "application/json";
  }
  for (const [k, v] of Object.entries(spec.headers || {})) {
    headers[k] = renderTemplate(v, params, false);
  }
  let authMeta = { authHeader: "", authQueryParam: "" };
  if (applyDefaultAuth) {
    authMeta = applyConfiguredAuth(c, headers, u);
  }
  return {
    url: u.toString(),
    host: u.hostname,
    method,
    headers,
    body,
    allowedHosts: c.trust?.allowed_hosts || [],
    authHeader: authMeta.authHeader,
    authQueryParam: authMeta.authQueryParam,
  };
}

function applyConfiguredAuth(c, headers, urlObj) {
  const auth = c?.auth;
  const strat = String(auth?.strategy || "").toLowerCase().trim();
  if (!strat || strat === "none") return { authHeader: "", authQueryParam: "" };

  const envMap = typeof process !== "undefined" && process?.env ? process.env : null;
  if (strat === "env_bearer" || strat === "env_api_key" || strat === "header") {
    const envVar = String(auth?.env_var || "").trim();
    const secret = envVar && envMap ? String(envMap[envVar] || "").trim() : "";
    if (!secret) {
      throw new ExecError({
        code: 4,
        errorClass: "auth_error",
        message: envVar
          ? `missing required credential env var ${envVar} for auth strategy ${strat}`
          : `auth strategy ${strat} requires env_var or a custom transport`,
      });
    }
    if (auth?.query_param) {
      urlObj.searchParams.set(auth.query_param, secret);
      return { authHeader: "", authQueryParam: auth.query_param };
    }
    const headerName = auth?.header || (strat === "env_bearer" ? "Authorization" : "X-API-Key");
    const prefix = auth?.prefix !== undefined ? auth.prefix : strat === "env_bearer" ? "Bearer " : "";
    headers[headerName] = prefix + secret;
    return { authHeader: headerName, authQueryParam: "" };
  }

  throw new ExecError({
    code: 4,
    errorClass: "auth_error",
    message: `auth strategy ${strat} is not supported by default fetch transport (supply options.transport or run via pp serve)`,
  });
}

export async function executeCartridge(cartridge, commandName, options = {}) {
  try {
    return await executeOnce(cartridge, commandName, options);
  } catch (err) {
    if (
      err instanceof ExecError &&
      err.errorClass === "drift" &&
      !options.dryRun &&
      !options.noAutoHeal &&
      typeof options.autoHeal === "function" &&
      !isMutatingCommand(cartridge, commandName)
    ) {
      const healed = await options.autoHeal(cartridge, commandName, err);
      if (healed) {
        const res = await executeOnce(healed, commandName, { ...options, noAutoHeal: true, autoHeal: undefined });
        return { ...res, auto_healed: true };
      }
    }
    throw err;
  }
}

function requiresBrowserSession(c, cmd, step = null) {
  const t = String(step?.transport || cmd?.transport || c?.transport || "").toLowerCase().trim();
  if (t === "browser" || t === "ardia" || t === "browse") {
    return true;
  }
  const strat = String(c?.auth?.strategy || "").toLowerCase().trim();
  return strat === "browser_cookie" || strat === "agentcookie";
}

function parseResponseOrDrift(rawBody, parser, rules, httpStatus) {
  try {
    return parseResponse(rawBody, parser || "", rules || null);
  } catch (err) {
    throw new ExecError({
      code: 5,
      httpStatus,
      errorClass: "drift",
      message: `parsing response failed: ${err?.message || String(err)}`,
    });
  }
}

async function executeOnce(c, cmdName, opts) {
  validateCartridge(c);
  const cmd = c.commands[cmdName];
  if (!cmd) {
    throw new ExecError({ code: 3, errorClass: "usage", message: `unknown command ${cmdName} on cartridge ${c.name}` });
  }
  const params = resolveParams(cmd, opts.params || {});
  if (isMutatingCommand(c, cmdName) && !opts.dryRun && !opts.confirmWrite) {
    throw new ExecError({
      code: 2,
      errorClass: "blocked",
      message: `command ${c.name}.${cmdName} mutates state and requires confirmWrite (or dryRun)`,
    });
  }

  const hasCustomTransport = typeof opts.transport === "function";
  const transport = hasCustomTransport ? opts.transport : defaultFetchTransport;
  const start = Date.now();
  const driver = effectiveDriver(cmd);
  let data;
  let httpStatus = 0;

  if (Array.isArray(cmd.steps) && cmd.steps.length > 0) {
    if (opts.dryRun) {
      const previews = cmd.steps.map((step, i) => {
        const req = buildRequest(c, step, effectiveStepDriver(step), params);
        return { step: step.name || `step[${i}]`, method: req.method, url: req.url, body: req.body };
      });
      return {
        cartridge: c.name,
        command: cmdName,
        driver,
        dry_run: true,
        latency_ms: Date.now() - start,
        row_count: previews.length,
        data: { steps: previews },
      };
    }

    for (const step of cmd.steps) {
      if (!hasCustomTransport && requiresBrowserSession(c, cmd, step)) {
        throw new ExecError({
          code: 4,
          errorClass: "auth_error",
          message: `command ${c.name}.${cmdName} requires a browser-session transport (provide options.transport or run via pp serve / Ardia / Chrome)`,
        });
      }
      try {
        const stepDriver = effectiveStepDriver(step);
        const req = buildRequest(c, step, stepDriver, params, !hasCustomTransport);
        const resp = await transport(req);
        httpStatus = resp.status;
        classifyStatus(resp.status, req.host, resp.body);
        const parsed = parseResponseOrDrift(resp.body, step.parser, step.extract_rules, resp.status);
        if (stepDriver === "graphql") detectGraphQLDrift(parsed, resp.status);

        for (const [k, expr] of Object.entries(step.save || {})) {
          const v = stringifyField(parsed, expr);
          if (v) params[k] = v;
        }
        for (const [k, pattern] of Object.entries(step.save_regex || {})) {
          const m = String(resp.body || "").match(compileSharedRegex(pattern));
          if (m) params[k] = String(m[1] ?? m[0] ?? "").trim();
        }

        let stepOut = parsed;
        if (step.extract) {
          stepOut = extractPath(parsed, step.extract);
          if (stepOut === null && parsed !== null) {
            throw new ExecError({
              code: 5,
              httpStatus,
              errorClass: "drift",
              message: `extract path ${step.extract} matched nothing`,
            });
          }
        }
        data = stepOut;
      } catch (stepErr) {
        if (step.optional) {
          continue;
        }
        throw stepErr;
      }
    }
  } else {
    if (opts.dryRun) {
      const req = buildRequest(c, cmd, driver, params, false);
      return {
        cartridge: c.name,
        command: cmdName,
        driver,
        dry_run: true,
        latency_ms: Date.now() - start,
        row_count: 1,
        data: { method: req.method, url: req.url, body: req.body, allowed_hosts: req.allowedHosts },
      };
    }
    if (!hasCustomTransport && requiresBrowserSession(c, cmd, null)) {
      throw new ExecError({
        code: 4,
        errorClass: "auth_error",
        message: `command ${c.name}.${cmdName} requires a browser-session transport (provide options.transport or run via pp serve / Ardia / Chrome)`,
      });
    }
    const req = buildRequest(c, cmd, driver, params, !hasCustomTransport);
    const resp = await transport(req);
    httpStatus = resp.status;
    classifyStatus(resp.status, req.host, resp.body);
    data = parseResponseOrDrift(resp.body, cmd.parser, cmd.extract_rules, resp.status);
    if (driver === "graphql") detectGraphQLDrift(data, resp.status);
  }

  if (cmd.extract) {
    const extracted = extractPath(data, cmd.extract);
    if (extracted === null && data !== null) {
      throw new ExecError({
        code: 5,
        httpStatus,
        errorClass: "drift",
        message: `extract path ${cmd.extract} matched nothing`,
      });
    }
    data = extracted;
  }
  if (opts.limit > 0 && Array.isArray(data) && data.length > opts.limit) {
    data = data.slice(0, opts.limit);
  }
  const fields = opts.selectFields?.length ? opts.selectFields : opts.compact ? cmd.compact_fields || [] : [];
  if (fields.length > 0) {
    data = projectFields(data, fields);
  }

  const rowCount = Array.isArray(data) ? data.length : data === null || data === undefined ? 0 : 1;
  return {
    cartridge: c.name,
    command: cmdName,
    driver,
    http_status: httpStatus,
    latency_ms: Date.now() - start,
    row_count: rowCount,
    data,
  };
}
