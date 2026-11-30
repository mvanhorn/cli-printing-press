import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { fileURLToPath } from "node:url";

import {
  ExecError,
  SCHEMA_V1,
  SCHEMA_V2,
  executeCartridge,
  isHostAllowed,
  isMutatingCommand,
  parseResponse,
} from "../src/index.mjs";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const fixturePath = path.resolve(__dirname, "../../../testdata/cartridge-conformance/fixtures.json");
const fixtures = JSON.parse(fs.readFileSync(fixturePath, "utf8"));

test("conformance: host allowlist parity with Go", () => {
  for (const tc of fixtures.host_allowlist) {
    assert.equal(
      isHostAllowed(tc.host, tc.allowed),
      tc.want,
      `host=${tc.host} allowed=${JSON.stringify(tc.allowed)}`,
    );
  }
});

test("conformance: RSS parser matches Go", () => {
  const rows = parseResponse(fixtures.rss_fixture.raw, "rss");
  assert.equal(rows.length, fixtures.rss_fixture.expected_count);
  for (const [k, v] of Object.entries(fixtures.rss_fixture.expected_first)) {
    assert.equal(rows[0][k], v);
  }
});

test("conformance: HTML selector/attr/prefix parser matches Go", () => {
  const rows = parseResponse(fixtures.html_fixture.raw, "html", fixtures.html_fixture.rules);
  assert.equal(rows.length, fixtures.html_fixture.expected_count);
  for (const [k, v] of Object.entries(fixtures.html_fixture.expected_first)) {
    assert.equal(rows[0][k], v);
  }
});

test("conformance: Next.js RSC parser matches Go", () => {
  const rows = parseResponse(fixtures.rsc_fixture.raw, "rsc", fixtures.rsc_fixture.rules);
  assert.equal(rows.length, fixtures.rsc_fixture.expected_count);
  for (const [k, v] of Object.entries(fixtures.rsc_fixture.expected_first)) {
    assert.equal(rows[0][k], v);
  }
});

test("conformance: Go named-capture + inline-flag regex matches Go", () => {
  const rows = parseResponse(fixtures.named_regex_fixture.raw, "text", fixtures.named_regex_fixture.rules);
  assert.equal(rows.length, fixtures.named_regex_fixture.expected_count);
  for (const [k, v] of Object.entries(fixtures.named_regex_fixture.expected_first)) {
    assert.equal(rows[0][k], v);
  }
});

test("runtime safety: browser-session rejection, optional steps, parse-drift autoHeal, and redirect credential stripping", async () => {
  assert.equal(SCHEMA_V1, "pp-cartridge/v1");
  assert.equal(SCHEMA_V2, "pp-cartridge/v2");

  // 1. Browser-session cartridge without custom transport fails closed with auth_error.
  const browserCart = {
    schema: SCHEMA_V2,
    name: "browser-only",
    version: "2.0.0",
    transport: "browser",
    trust: { allowed_hosts: ["www.shop.test"], read_only: true },
    auth: { strategy: "browser_cookie", domains: [".shop.test"] },
    commands: { orders: { method: "GET", url: "https://www.shop.test/orders" } },
  };
  await assert.rejects(
    () => executeCartridge(browserCart, "orders"),
    (err) => err instanceof ExecError && err.errorClass === "auth_error",
  );

  // 2. Optional step failure does not abort later steps.
  const optCart = {
    schema: SCHEMA_V2,
    name: "opt-steps",
    version: "2.0.0",
    trust: { allowed_hosts: ["api.shop.test"], read_only: true },
    commands: {
      run: {
        steps: [
          { name: "first", method: "GET", url: "https://api.shop.test/ok" },
          { name: "flaky", method: "GET", url: "https://api.shop.test/fail", optional: true },
        ],
      },
    },
  };
  assert.equal(isMutatingCommand(optCart, "run"), false);
  const optRes = await executeCartridge(optCart, "run", {
    transport: async (req) => {
      if (req.url.endsWith("/fail")) return { status: 500, body: "boom" };
      return { status: 200, body: JSON.stringify({ kept: true }) };
    },
  });
  assert.deepEqual(optRes.data, { kept: true });

  // 3. JSON parse failure wraps as ExecError(drift) and triggers autoHeal.
  let parseHeals = 0;
  const parseDriftCart = {
    schema: SCHEMA_V2,
    name: "parse-drift",
    version: "2.0.0",
    trust: { allowed_hosts: ["api.shop.test"], read_only: true },
    commands: {
      feed: { method: "GET", url: "https://api.shop.test/old", parser: "json" },
    },
  };
  const healed = await executeCartridge(parseDriftCart, "feed", {
    transport: async (req) => {
      if (req.url.endsWith("/old")) return { status: 200, body: "<html>moved</html>" };
      return { status: 200, body: JSON.stringify({ ok: true }) };
    },
    autoHeal: async (c, _cmd, err) => {
      parseHeals++;
      assert.equal(err.errorClass, "drift");
      return { ...c, commands: { feed: { method: "GET", url: "https://api.shop.test/new", parser: "json" } } };
    },
  });
  assert.equal(parseHeals, 1);
  assert.equal(healed.auto_healed, true);
  assert.deepEqual(healed.data, { ok: true });

  // 4. Cross-host redirect strips Authorization, Cookie, and configured API-key headers.
  let seenAuth = null;
  let seenCookie = null;
  let seenCustomKey = null;
  const targetSrv = http.createServer((req, res) => {
    seenAuth = req.headers.authorization || null;
    seenCookie = req.headers.cookie || null;
    seenCustomKey = req.headers["x-custom-cred"] || null;
    res.writeHead(200, { "Content-Type": "application/json" });
    res.end(JSON.stringify({ ok: true }));
  });
  await new Promise((resolve) => targetSrv.listen(0, "127.0.0.1", resolve));
  const targetPort = targetSrv.address().port;

  const redirSrv = http.createServer((_req, res) => {
    res.writeHead(302, { Location: `http://localhost:${targetPort}/dest` });
    res.end();
  });
  await new Promise((resolve) => redirSrv.listen(0, "127.0.0.1", resolve));
  const redirPort = redirSrv.address().port;

  try {
    process.env.PP_TEST_CUSTOM_CRED = "secret_custom_42";
    const redirCart = {
      schema: SCHEMA_V2,
      name: "redir-strip",
      version: "2.0.0",
      trust: { allowed_hosts: ["127.0.0.1", "localhost"], read_only: true },
      auth: { strategy: "header", env_var: "PP_TEST_CUSTOM_CRED", header: "X-Custom-Cred" },
      commands: {
        get: {
          method: "GET",
          url: `http://127.0.0.1:${redirPort}/start`,
          headers: { Authorization: "Bearer secret", Cookie: "sid=secret" },
        },
      },
    };
    const r = await executeCartridge(redirCart, "get");
    assert.deepEqual(r.data, { ok: true });
    assert.equal(seenAuth, null, "Authorization header must be stripped across host redirect");
    assert.equal(seenCookie, null, "Cookie header must be stripped across host redirect");
    assert.equal(seenCustomKey, null, "Configured auth header must be stripped across host redirect");
  } finally {
    delete process.env.PP_TEST_CUSTOM_CRED;
    targetSrv.close();
    redirSrv.close();
  }

  // 5. Quoted inputs in GraphQL/JSON body templates produce valid JSON while keeping numbers numeric.
  let seenBody = "";
  const quotedCart = {
    schema: SCHEMA_V2,
    name: "quoted-gql",
    version: "2.0.0",
    trust: { allowed_hosts: ["api.shop.test"], read_only: true },
    commands: {
      search: {
        driver: "graphql",
        method: "POST",
        url: "https://api.shop.test/graphql",
        params: { q: { required: true }, qty: { default: "2" } },
        body: '{"variables":{"query":"{q}","qty":{qty}}}',
      },
    },
  };
  await executeCartridge(quotedCart, "search", {
    params: { q: '12" skillet\\pan' },
    transport: async (req) => {
      seenBody = req.body;
      return { status: 200, body: JSON.stringify({ ok: true }) };
    },
  });
  const parsedBody = JSON.parse(seenBody);
  assert.equal(parsedBody.variables.query, '12" skillet\\pan');
  assert.equal(parsedBody.variables.qty, 2);

  // 6. Configured env_bearer credentials are resolved or rejected cleanly when missing.
  let seenBearer = null;
  const authSrv = http.createServer((req, res) => {
    seenBearer = req.headers.authorization || null;
    res.writeHead(200, { "Content-Type": "application/json" });
    res.end(JSON.stringify({ authed: true }));
  });
  await new Promise((resolve) => authSrv.listen(0, "127.0.0.1", resolve));
  const authPort = authSrv.address().port;
  try {
    const authCart = {
      schema: SCHEMA_V2,
      name: "bearer-api",
      version: "2.0.0",
      trust: { allowed_hosts: ["127.0.0.1"], read_only: true },
      auth: { strategy: "env_bearer", env_var: "PP_TEST_BEARER_TOKEN" },
      commands: { me: { method: "GET", url: `http://127.0.0.1:${authPort}/me` } },
    };
    delete process.env.PP_TEST_BEARER_TOKEN;
    await assert.rejects(
      () => executeCartridge(authCart, "me"),
      (err) => err instanceof ExecError && err.errorClass === "auth_error",
    );
    process.env.PP_TEST_BEARER_TOKEN = "tok_live_999";
    const authRes = await executeCartridge(authCart, "me");
    assert.deepEqual(authRes.data, { authed: true });
    assert.equal(seenBearer, "Bearer tok_live_999");
  } finally {
    delete process.env.PP_TEST_BEARER_TOKEN;
    authSrv.close();
  }
});

test("conformance: multi-step execution, compaction, mutation gate, and auto-heal", async () => {
  const cart = fixtures.multistep_cartridge;
  const mockTransport = async (req) => {
    if (req.url === "https://api.shop.test/stores/costco") {
      return { status: 200, body: JSON.stringify({ shop: { id: "shop_99" }, meta: "loc=408" }) };
    }
    if (req.url === "https://api.shop.test/shops/shop_99/items?loc=408&q=milk") {
      return {
        status: 200,
        body: JSON.stringify({
          data: {
            items: [
              { id: "i1", name: "Organic Milk", pricing: { display: "$5.49" }, noise: "skip" },
            ],
          },
        }),
      };
    }
    return { status: 404, body: "not found" };
  };

  // Multi-step chain + strip_regex param sanitization + compact projection.
  const res = await executeCartridge(cart, "search", {
    params: { q: "2% milk" },
    compact: true,
    transport: mockTransport,
  });
  assert.equal(res.row_count, 1);
  assert.deepEqual(res.data, [{ id: "i1", name: "Organic Milk", price: "$5.49" }]);

  // Mutation blocked without confirmWrite, previewed cleanly with dryRun.
  await assert.rejects(
    () => executeCartridge(cart, "add", { transport: mockTransport }),
    (err) => err instanceof ExecError && err.errorClass === "blocked",
  );
  const dry = await executeCartridge(cart, "add", { dryRun: true, transport: mockTransport });
  assert.equal(dry.dry_run, true);

  // Drift triggers single-shot autoHeal on read-only command.
  let healCalls = 0;
  const driftedCart = {
    schema: "pp-cartridge/v2",
    name: "drift-test",
    version: "2.0.0",
    trust: { allowed_hosts: ["api.shop.test"], read_only: true },
    commands: {
      list: { method: "GET", url: "https://api.shop.test/old", extract: "$.items[*]" },
    },
  };
  const healedRes = await executeCartridge(driftedCart, "list", {
    transport: async (req) => {
      if (req.url.endsWith("/old")) return { status: 404, body: "gone" };
      return { status: 200, body: JSON.stringify({ items: [{ id: "ok1" }] }) };
    },
    autoHeal: async (c) => {
      healCalls++;
      return {
        ...c,
        commands: {
          list: { method: "GET", url: "https://api.shop.test/new", extract: "$.items[*]" },
        },
      };
    },
  });
  assert.equal(healCalls, 1);
  assert.equal(healedRes.auto_healed, true);
  assert.equal(healedRes.row_count, 1);
});
