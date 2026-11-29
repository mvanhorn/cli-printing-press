import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import {
  ExecError,
  executeCartridge,
  isHostAllowed,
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

  // Multi-step chain + compact projection.
  const res = await executeCartridge(cart, "search", {
    params: { q: "milk" },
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
